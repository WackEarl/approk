package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/config"
)

func init() { Register("docker", newDocker) }

// DockerLanguage is the language of parts that run on a docker executor.
// Its code is a list of operations, one per line, on allowlisted containers
// and configured commands; nothing in it is a script.
const DockerLanguage = "docker"

// Container operations an alias can allow per container. "status" also
// covers the checks "running" and "healthy". "logs" and "inspect" only read.
var dockerContainerOps = []string{"inspect", "logs", "restart", "start", "status", "stop"}

const (
	// defaultDockerLogLines and maxDockerLogLines bound "logs <container> [lines]".
	defaultDockerLogLines = 100
	maxDockerLogLines     = 1000
	// maxDockerLogBytes caps the output of one logs operation.
	maxDockerLogBytes = 256 << 10
)

// readOnlyVerb reports whether a docker operation changes nothing, so a dry
// run and a probe can run it for real.
func readOnlyVerb(verb string) bool {
	switch verb {
	case "status", "running", "healthy", "logs", "inspect":
		return true
	}
	return false
}

var (
	containerNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	commandNameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	dockerUserRE    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}(:[A-Za-z0-9_.-]{1,64})?$`)
	execIDRE        = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// Docker controls containers through the Docker Engine API of a socket
// proxy. It only runs what the alias configuration allows: operations on
// allowlisted containers and exec of named commands. Nothing from a run
// request (parameters, environment) reaches the API.
type Docker struct {
	alias       string
	endpoint    string
	api         *dockerAPI
	containers  map[string][]string
	commands    map[string]config.DockerCommand
	stopTimeout time.Duration
	isolation   string
}

func newDocker(alias string, c config.Executor, _ Options) (Executor, error) {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if len(c.Containers) == 0 && len(c.Commands) == 0 {
		bad("needs at least one entry in containers or commands")
	}
	for name, ops := range c.Containers {
		if !containerNameRE.MatchString(name) {
			bad("containers: invalid container name %q", name)
		}
		if len(ops) == 0 {
			bad("containers.%s: list the allowed operations (%s)", name, strings.Join(dockerContainerOps, ", "))
		}
		for _, op := range ops {
			if !slices.Contains(dockerContainerOps, op) {
				bad("containers.%s: unknown operation %q (allowed: %s)", name, op, strings.Join(dockerContainerOps, ", "))
			}
		}
	}
	for name, cmd := range c.Commands {
		if !commandNameRE.MatchString(name) {
			bad("commands: invalid command name %q", name)
		}
		if !containerNameRE.MatchString(cmd.Container) {
			bad("commands.%s: invalid container %q", name, cmd.Container)
		}
		if len(cmd.Command) == 0 || cmd.Command[0] == "" {
			bad("commands.%s: command must be a non-empty list (argv)", name)
		}
		for _, a := range cmd.Command {
			if strings.ContainsRune(a, 0) {
				bad("commands.%s: command must not contain NUL bytes", name)
			}
		}
		if cmd.User != "" && !dockerUserRE.MatchString(cmd.User) {
			bad("commands.%s: user must be a name or ID, optionally user:group", name)
		}
		if cmd.WorkDir != "" && !strings.HasPrefix(cmd.WorkDir, "/") {
			bad("commands.%s: work_dir must be absolute", name)
		}
	}
	if c.APIVersion != "" {
		if n, ok := parseAPIVersion(c.APIVersion); !ok || n < dockerMinAPI {
			bad("api_version must look like 1.%d or later", dockerMinAPI)
		}
	}
	if c.StopTimeout < 0 {
		bad("stop_timeout must not be negative")
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, fmt.Errorf("executor %s: %s", alias, strings.Join(problems, "; "))
	}
	timeout := c.ConnectTimeout.D()
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	api, err := newDockerAPI(alias, c, timeout)
	if err != nil {
		return nil, err
	}
	stop := c.StopTimeout.D()
	if stop == 0 {
		stop = 10 * time.Second
	}
	d := &Docker{alias: alias, endpoint: c.Endpoint, api: api, containers: c.Containers, commands: c.Commands, stopTimeout: stop}
	d.isolation = d.describeConfig(c)
	for _, name := range slices.Sorted(maps.Keys(c.Probes)) {
		if err := d.CheckReadOnly(c.Probes[name].Code); err != nil {
			problems = append(problems, fmt.Sprintf("probes.%s: %v", name, err))
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("executor %s: %s", alias, strings.Join(problems, "; "))
	}
	return d, nil
}

// CheckReadOnly implements ReadOnlyChecker: only the checks status, running
// and healthy change nothing and are shown to everyone who sees the action,
// so a probe does not get logs and inspect, which can show more.
func (d *Docker) CheckReadOnly(code string) error {
	steps, err := d.parse(code)
	if err != nil {
		return err
	}
	for _, st := range steps {
		switch {
		case st.verb == "logs" || st.verb == "inspect":
			return fmt.Errorf("%q is not allowed in a probe, because a probe is shown to everyone who sees the action; a probe only allows status, running and healthy", st.verb)
		case st.verb != "status" && st.verb != "running" && st.verb != "healthy":
			return fmt.Errorf("%q changes things; a probe only allows status, running and healthy", st.verb)
		}
	}
	return nil
}

// describeConfig summarizes everything in the alias configuration that
// changes what an operation does. It is the executor's Isolation and part
// of the binding hash, so a change closes open approvals as stale.
// Credentials (TLS files) are not part of it; switching TLS on or off is.
func (d *Docker) describeConfig(c config.Executor) string {
	b, _ := json.Marshal(struct {
		Endpoint    string                          `json:"endpoint"`
		APIVersion  string                          `json:"api_version"`
		TLS         bool                            `json:"tls"`
		StopTimeout time.Duration                   `json:"stop_timeout"`
		Containers  map[string][]string             `json:"containers"`
		Commands    map[string]config.DockerCommand `json:"commands"`
	}{c.Endpoint, c.APIVersion, c.TLS.Enabled(), d.stopTimeout, sortedOps(c.Containers), c.Commands})
	h := sha256.Sum256(b)
	return fmt.Sprintf("docker API at %s, allowlist %s", c.Endpoint, hex.EncodeToString(h[:6]))
}

// sortedOps returns the allowlist with sorted, de-duplicated operations, so
// reordering a list in the config does not count as a change.
func sortedOps(m map[string][]string) map[string][]string {
	out := make(map[string][]string, len(m))
	for k, ops := range m {
		ops = slices.Clone(ops)
		slices.Sort(ops)
		out[k] = slices.Compact(ops)
	}
	return out
}

// Isolation implements Isolator.
func (d *Docker) Isolation() string { return d.isolation }

// Language implements Declarative.
func (d *Docker) Language() string { return DockerLanguage }

// dockerStep is one line of docker code.
type dockerStep struct {
	verb  string // start, stop, restart, status, running, healthy, logs, inspect, exec
	name  string // container, or command for exec
	lines int    // logs: how many of the last lines
}

// parse checks docker code against the allowlist.
func (d *Docker) parse(code string) ([]dockerStep, error) {
	var steps []dockerStep
	var problems []string
	for i, line := range strings.Split(code, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		st := dockerStep{}
		switch {
		case len(f) == 2 || (len(f) == 3 && f[0] == "logs"):
			st = dockerStep{verb: f[0], name: f[1]}
		case len(f) > 0 && f[0] == "logs":
			problems = append(problems, fmt.Sprintf("line %d: expected \"logs <container> [lines]\"", i+1))
			continue
		default:
			problems = append(problems, fmt.Sprintf("line %d: expected \"<operation> <name>\"", i+1))
			continue
		}
		if st.verb == "logs" {
			st.lines = defaultDockerLogLines
			if len(f) == 3 {
				n, err := strconv.Atoi(f[2])
				if err != nil || n < 1 || n > maxDockerLogLines {
					problems = append(problems, fmt.Sprintf("line %d: lines must be a number from 1 to %d", i+1, maxDockerLogLines))
					continue
				}
				st.lines = n
			}
		}
		if err := d.allowed(st); err != nil {
			problems = append(problems, fmt.Sprintf("line %d: %v", i+1, err))
			continue
		}
		steps = append(steps, st)
	}
	if len(problems) == 0 && len(steps) == 0 {
		problems = append(problems, "no operation")
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return steps, nil
}

func (d *Docker) allowed(st dockerStep) error {
	switch st.verb {
	case "exec":
		if _, ok := d.commands[st.name]; !ok {
			return fmt.Errorf("command %q is not configured for executor %s (configured: %s)", st.name, d.alias, listOrNone(slices.Sorted(maps.Keys(d.commands))))
		}
		return nil
	case "start", "stop", "restart", "status", "running", "healthy", "logs", "inspect":
	default:
		return fmt.Errorf("unknown operation %q (start, stop, restart, status, running, healthy, logs, inspect, exec)", st.verb)
	}
	need := st.verb
	if st.verb == "running" || st.verb == "healthy" {
		need = "status"
	}
	ops, ok := d.containers[st.name]
	if !ok {
		return fmt.Errorf("container %q is not allowlisted for executor %s", st.name, d.alias)
	}
	if !slices.Contains(ops, need) {
		return fmt.Errorf("container %q does not allow %s on executor %s (allowed: %s)", st.name, need, d.alias, strings.Join(ops, ", "))
	}
	return nil
}

func listOrNone(s []string) string {
	if len(s) == 0 {
		return "none"
	}
	return strings.Join(s, ", ")
}

// Plan implements Declarative: it checks code and describes each operation
// with the configured details, for the approval view.
func (d *Docker) Plan(code string) ([]string, error) {
	steps, err := d.parse(code)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(steps))
	for i, st := range steps {
		out[i] = d.describe(st)
	}
	return out, nil
}

func (d *Docker) describe(st dockerStep) string {
	switch st.verb {
	case "start":
		return "start container " + st.name
	case "stop":
		return fmt.Sprintf("stop container %s (killed after %s)", st.name, d.stopTimeout)
	case "restart":
		return fmt.Sprintf("restart container %s (killed after %s if it does not stop)", st.name, d.stopTimeout)
	case "status":
		return "show the state of container " + st.name
	case "running":
		return "check that container " + st.name + " is running"
	case "healthy":
		return "check that container " + st.name + " is healthy"
	case "logs":
		return fmt.Sprintf("show the last %d log lines of container %s (at most %d KiB)", st.lines, st.name, maxDockerLogBytes>>10)
	case "inspect":
		return "show the details of container " + st.name + " (state, health, restarts, ports, mounts; never its environment, command or labels)"
	}
	cmd := d.commands[st.name]
	s := fmt.Sprintf("run command %s in container %s", st.name, cmd.Container)
	if cmd.User != "" {
		s += " as user " + cmd.User
	}
	if cmd.WorkDir != "" {
		s += " in " + quoteArgv([]string{cmd.WorkDir})
	}
	return s + ": " + quoteArgv(cmd.Command)
}

// quoteArgv shows an argv unambiguously: arguments with spaces, quotes or
// control characters are quoted.
func quoteArgv(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t\n\"'\\$`") || strconv.Quote(a) != `"`+a+`"` {
			a = strconv.Quote(a)
		}
		out[i] = a
	}
	return strings.Join(out, " ")
}

// Prepare implements Executor. The docker executor has no work directory.
func (d *Docker) Prepare(_ context.Context, runID string) (Session, error) {
	if !ValidName(runID) {
		return nil, errors.New("invalid run id")
	}
	return &dockerSession{d: d}, nil
}

// CanRestartApprok implements SelfRestarter: the Docker daemon carries out the
// operations, whether or not approk is still there.
func (*Docker) CanRestartApprok() bool { return true }

// Status implements Executor.
func (d *Docker) Status(context.Context, string) (bool, string, error) {
	return false, "the docker executor keeps no processes of its own on the target", nil
}

type dockerSession struct{ d *Docker }

func (*dockerSession) Workdir() string { return "" }

// Put accepts the action's files (they belong to other executors) and
// drops them; docker parts cannot have inputs.
func (*dockerSession) Put(_ context.Context, name string, _ []byte) error {
	if _, _, err := SplitPath(name, "files"); err != nil {
		return errors.New("the docker executor does not take inputs")
	}
	return nil
}

func (*dockerSession) Get(context.Context, string, int) ([]byte, error) {
	return nil, errors.New("the docker executor has no outputs")
}

func (*dockerSession) Close(context.Context, bool) error { return nil }

// Exec runs the operations of code one after another and stops at the
// first one that fails. The request environment is ignored on purpose:
// containers and commands come only from code and the alias configuration.
func (s *dockerSession) Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error) {
	res := ExecResult{Sandbox: s.d.isolation}
	if err := checkRequest(req); err != nil {
		return res, err
	}
	if req.Language != DockerLanguage {
		return res, fmt.Errorf("executor %s runs language %s, not %q", s.d.alias, DockerLanguage, req.Language)
	}
	steps, err := s.d.parse(req.Code)
	if err != nil {
		return res, err
	}
	// Code that restarts approk must not be cut off by the shutdown that the
	// restart itself causes: the API call keeps going until the Docker daemon
	// has done its part (or approk is gone). Any other cancellation applies.
	base := ctx
	if req.Restarts {
		bctx, bcancel := context.WithCancelCause(context.WithoutCancel(ctx))
		defer bcancel(nil)
		stop := context.AfterFunc(ctx, func() {
			if cause := context.Cause(ctx); !errors.Is(cause, ErrShutdown) {
				bcancel(cause)
			}
		})
		defer stop()
		base = bctx
	}
	tctx, cancel := base, context.CancelFunc(func() {})
	if req.Timeout > 0 {
		tctx, cancel = context.WithTimeout(base, req.Timeout)
	}
	defer cancel()
	for _, st := range steps {
		code, err := s.step(tctx, st, req.Mode == ModeDryRun, log)
		if req.Restarts && errors.Is(context.Cause(ctx), ErrShutdown) && tctx.Err() == nil {
			// approk is being shut down, which is the restart: the step ended
			// (or its connection broke because approk goes away); the code
			// after it cannot run.
			res.Canceled, res.Detached, res.ExitCode = true, true, -1
			return res, nil
		}
		if _, unknown := errors.AsType[*execEndUnknownError](err); unknown {
			res.ExecMayRunIn = s.d.commands[st.name].Container
			fmt.Fprintln(log, "approk stopped waiting; the Docker API cannot stop an exec, so the command may still run in the container")
		}
		switch {
		case ctx.Err() != nil:
			res.Canceled, res.ExitCode = true, -1
		case tctx.Err() != nil:
			res.TimedOut, res.ExitCode = true, -1
		case err != nil:
			return res, err
		default:
			res.ExitCode = code
		}
		if res.Canceled || res.TimedOut || code != 0 {
			return res, nil
		}
	}
	return res, nil
}

// execEndUnknownError is the error of an exec whose start was sent to the
// Docker API and whose end is not known: the command may still run.
type execEndUnknownError struct{ err error }

func (e *execEndUnknownError) Error() string { return e.err.Error() }
func (e *execEndUnknownError) Unwrap() error { return e.err }

// execCommand runs a configured command in the container with the full ID id
// and returns its exit code. Once the start was sent, every failure but an
// error answer to it is an execEndUnknownError.
func (s *dockerSession) execCommand(ctx context.Context, id string, cmd config.DockerCommand, log io.Writer) (int, error) {
	api := s.d.api
	execID, err := api.execCreate(ctx, id, cmd)
	if err != nil {
		return -1, err
	}
	if err := ctx.Err(); err != nil {
		return -1, err // not started
	}
	if err := api.execStart(ctx, execID, log); err != nil {
		if _, refused := errors.AsType[*apiError](err); refused {
			return -1, err
		}
		return -1, &execEndUnknownError{err}
	}
	code, err := api.execResult(ctx, execID)
	if err != nil {
		return -1, &execEndUnknownError{err}
	}
	return code, nil
}

// step runs one operation and returns its exit code (0 or 1 for checks,
// the command's exit code for exec). In a dry run nothing changes: it only
// looks the container up and prints what would happen.
func (s *dockerSession) step(ctx context.Context, st dockerStep, dry bool, log io.Writer) (int, error) {
	api := s.d.api
	container := st.name
	if st.verb == "exec" {
		container = s.d.commands[st.name].Container
	}
	desc := s.d.describe(st)
	c, err := api.inspect(ctx, container)
	if err != nil {
		return -1, err
	}
	state := fmt.Sprintf("%s (image %s, health %s)", c.State.Status, c.Config.Image, c.health())
	if st.verb == "exec" && !c.State.Running {
		fmt.Fprintf(log, "cannot %s: container %s is %s\n", desc, container, state)
		return 1, nil
	}
	if dry && !readOnlyVerb(st.verb) {
		fmt.Fprintf(log, "would %s; container %s is %s\n", desc, container, state)
		return 0, nil
	}
	switch st.verb {
	case "status":
		fmt.Fprintf(log, "container %s: %s\n", container, state)
		return 0, nil
	case "running", "healthy":
		ok := c.State.Running
		if st.verb == "healthy" {
			ok = ok && c.health() == "healthy"
		}
		if ok {
			fmt.Fprintf(log, "ok: container %s is %s\n", container, state)
			return 0, nil
		}
		fmt.Fprintf(log, "not %s: container %s is %s\n", st.verb, container, state)
		return 1, nil
	case "logs":
		fmt.Fprintf(log, "container %s: last %d log lines\n", container, st.lines)
		if err := api.containerLogs(ctx, c.ID, container, st.lines, log); err != nil {
			return -1, err
		}
		return 0, nil
	case "inspect":
		out, err := json.MarshalIndent(c.view(), "", "  ")
		if err != nil {
			return -1, err
		}
		fmt.Fprintf(log, "container %s:\n%s\n", container, out)
		return 0, nil
	case "exec":
		fmt.Fprintln(log, desc)
		return s.execCommand(ctx, c.ID, s.d.commands[st.name], log)
	}
	fmt.Fprintln(log, desc)
	changed, err := api.containerAction(ctx, st.verb, c.ID, container, s.d.stopTimeout)
	if err != nil {
		return -1, err
	}
	if !changed {
		fmt.Fprintf(log, "nothing to do: container %s was already %s\n", container, map[string]string{"start": "running", "stop": "stopped"}[st.verb])
		return 0, nil
	}
	// The action already succeeded; a failed lookup afterwards only means
	// the resulting state is unknown, so it is reported as a warning.
	if after, err := api.inspectID(ctx, c.ID, container); err == nil {
		fmt.Fprintf(log, "done: container %s is %s (image %s, health %s)\n", container, after.State.Status, after.Config.Image, after.health())
	} else {
		fmt.Fprintf(log, "warning: %s was sent, but the state of container %s afterwards could not be read: %v\n", st.verb, container, err)
	}
	return 0, nil
}
