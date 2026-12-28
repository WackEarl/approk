// Package executor defines the executor plugin interface and the built-in
// executors. The engine only knows the interface and the registry.
package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sandbox"
)

// Mode says which script of a part runs.
type Mode string

// Modes.
const (
	ModeRun      Mode = "run"
	ModeTest     Mode = "test"
	ModeRevert   Mode = "revert"
	ModeBackup   Mode = "backup"
	ModePrecheck Mode = "precheck"
	ModeDryRun   Mode = "dryrun"
)

// Valid reports whether m is a known mode.
func (m Mode) Valid() bool {
	switch m {
	case ModeRun, ModeTest, ModeRevert, ModeBackup, ModePrecheck, ModeDryRun:
		return true
	}
	return false
}

// ExecRequest is one script execution.
type ExecRequest struct {
	Mode     Mode
	Part     string // part ID; combined with Mode it names code, log and PID files
	Step     string // optional suffix, e.g. "revert-test"
	Language string
	Code     string
	Env      map[string]string
	Timeout  time.Duration
	// Mask hides the secrets of the run in a text; nil means that there are
	// none. The log is masked anyway: an executor needs Mask only for a text
	// that it cuts, because a secret that is cut is not recognised any more.
	Mask func(string) string
	// Restarts is set for the code of a part with restarts_approk: the code
	// may restart approk itself. When approk is shut down (ErrShutdown) while
	// it runs, the executor leaves it running on the target instead of
	// stopping it, and reports ExecResult.Detached.
	Restarts bool
}

// Key returns the file stem for code, log and PID files.
func (r ExecRequest) Key() string {
	if r.Step != "" {
		return r.Part + "." + r.Step
	}
	return r.Part + "." + string(r.Mode)
}

// ExecResult is the outcome of an execution.
type ExecResult struct {
	ExitCode int
	TimedOut bool
	Canceled bool
	// Sandbox summarizes the confinement that was actually enforced (script
	// executor only; empty for executors that do not confine).
	Sandbox string
	// Detached is set when approk was shut down while code with
	// ExecRequest.Restarts ran, and the code was left running on the target.
	// Canceled is set too; ExitCode is -1: the outcome is not known.
	Detached bool
	// EndUnconfirmed is set when the script was to be stopped (timeout or
	// cancel) but the target did not confirm that it ended: it may still run.
	EndUnconfirmed bool
	// ExecMayRunIn names the container in which a command may still run: its
	// start was sent to the Docker API, and how it ended is not known (timeout,
	// cancel, broken connection). Docker cannot stop an exec. Empty when
	// nothing was started or its end is known, and with Detached. It can be
	// set when Exec returns an error.
	ExecMayRunIn string
	// Err is set when the executor could not run the script or the result
	// cannot be trusted, for example when the sandbox supervisor ended
	// unexpectedly. ExitCode is -1 then.
	Err error
}

// OK reports whether the script exited with 0 in time.
func (r ExecResult) OK() bool { return r.ExitCode == 0 && !r.TimedOut && !r.Canceled }

// Executor runs code on a target.
type Executor interface {
	// Prepare creates (or reopens) the work directory of a run.
	Prepare(ctx context.Context, runID string) (Session, error)
	// Status reports whether processes of the run are still alive on the
	// target, based on the PID files in the work directory.
	Status(ctx context.Context, runID string) (running bool, detail string, err error)
}

// Session is an open work directory of one run on one target.
type Session interface {
	// Workdir is the absolute path of the work directory on the target.
	Workdir() string
	// Exec runs a script; output goes to log. Cancelling ctx or hitting the
	// timeout terminates the whole process group (SIGTERM, then SIGKILL).
	Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error)
	// Put writes a value or file below the work directory ("in/<name>" or
	// "files/<name>").
	Put(ctx context.Context, name string, data []byte) error
	// Get reads a declared output ("out/<name>"), at most limit bytes. See
	// ErrOutputUnavailable for its errors.
	Get(ctx context.Context, name string, limit int) ([]byte, error)
	// Close releases the session; remove deletes the work directory.
	Close(ctx context.Context, remove bool) error
}

// Disconnecter is implemented by sessions over a connection that can end
// before the session is closed (ssh). Such a session fails every request; its
// work directory is still on the target, and Executor.Prepare reopens it.
type Disconnecter interface {
	Disconnected() bool
}

// Disconnected reports whether the connection of s is known to be closed.
func Disconnected(s Session) bool {
	d, ok := s.(Disconnecter)
	return ok && d.Disconnected()
}

// Isolator is implemented by executors that confine scripts. Isolation
// describes the configured confinement; it is part of the binding hash, so
// weakening it after an approval stops the run.
type Isolator interface {
	Isolation() string
}

// SelfRestarter is implemented by executors whose code keeps running on the
// target when approk stops, so a part of such an executor may restart approk
// itself (restarts_approk): ssh and docker.
type SelfRestarter interface {
	CanRestartApprok() bool
}

// EnforcementPreview is implemented by executors that can tell in advance
// what they will enforce on this host (the script executor: its Landlock
// status depends on the kernel). The text has the form of the sandbox line
// a run records.
type EnforcementPreview interface {
	EnforcedIsolation() string
}

// EnforcedIsolation returns what ex will enforce on this host, or "" if ex
// cannot tell in advance.
func EnforcedIsolation(ex Executor) string {
	if p, ok := ex.(EnforcementPreview); ok {
		return p.EnforcedIsolation()
	}
	return ""
}

// Isolation returns the configured confinement of ex, or "" if ex does not
// confine scripts and names no target.
func Isolation(ex Executor) string {
	if i, ok := ex.(Isolator); ok {
		return i.Isolation()
	}
	return ""
}

// Declarative is implemented by executors that do not run scripts but code
// in a small language of their own (for example docker). Plan checks code
// and describes in plain words what each line will do on the target; the
// approval view shows these lines.
type Declarative interface {
	Language() string
	Plan(code string) ([]string, error)
}

// ReadOnlyChecker is implemented by declarative executors that can limit
// code to read-only checks. Status probes (config executors.*.probes) only
// accept code that passes: it never changes anything on the target.
type ReadOnlyChecker interface {
	CheckReadOnly(code string) error
}

// ParamUser is implemented by declarative executors whose code can use
// action parameters (placeholders). Params lists the names the code uses,
// so validation can refuse a name the action does not define.
type ParamUser interface {
	Params(code string) []string
}

// Factory creates an executor for an alias.
type Factory func(alias string, cfg config.Executor, opts Options) (Executor, error)

// ErrShutdown is the cancellation cause (context.WithCancelCause) of work that
// is stopped because approk shuts down. Executors then stop what they started
// within a few seconds instead of the kill grace period: the process must
// not leave anything behind that outlives it.
var ErrShutdown = errors.New("approk is shutting down")

// Options are shared settings for all executors.
type Options struct {
	DataDir   string
	KillGrace time.Duration
	Sandbox   SandboxOptions
	// Version is approk's own version, reported to MCP servers in the
	// client info ("dev" when empty).
	Version string
}

// SandboxOptions are the server-wide sandbox settings (config sandbox.*).
type SandboxOptions struct {
	Required bool
	// AllowUnconfined: run scripts although no Landlock and no separate user
	// confine them (config sandbox.allow_unconfined).
	AllowUnconfined bool
	RunAs           sandbox.RunAs
	ReadPaths       []string
	WritePaths      []string
	// Limits are the effective resource limits of every script.
	Limits sandbox.Limits
	// Helper is the binary started as "<helper> sandbox-exec"; empty means
	// the running executable.
	Helper string
}

var (
	regMu    sync.Mutex
	registry = map[string]Factory{}
)

// Register makes an executor type available. It is called from init.
func Register(typ string, f Factory) {
	regMu.Lock()
	defer regMu.Unlock()
	registry[typ] = f
}

// Types lists registered executor types.
func Types() []string {
	regMu.Lock()
	defer regMu.Unlock()
	var out []string
	for t := range registry {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// New creates an executor for an alias from its configuration.
func New(alias string, cfg config.Executor, opts Options) (Executor, error) {
	regMu.Lock()
	f, ok := registry[cfg.Type]
	regMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("executor %s: unknown type %q (known: %s)", alias, cfg.Type, strings.Join(Types(), ", "))
	}
	return f(alias, cfg, opts)
}

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*$`)
	envRE  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
)

// ValidName reports whether s is a safe file or ID component.
func ValidName(s string) bool { return len(s) <= 128 && nameRE.MatchString(s) }

// SplitPath checks "dir/name" for Put/Get. allowed lists permitted dirs.
func SplitPath(p string, allowed ...string) (dir, name string, err error) {
	before, after, found := strings.Cut(p, "/")
	if !found {
		return "", "", fmt.Errorf("invalid path %q", p)
	}
	dir, name = before, after
	ok := false
	for _, a := range allowed {
		ok = ok || a == dir
	}
	if !ok || !ValidName(name) {
		return "", "", fmt.Errorf("invalid path %q", p)
	}
	return dir, name, nil
}

// Interpreter maps a language to its interpreter and file extension.
func Interpreter(lang string) (bin, ext string, err error) {
	switch lang {
	case "bash":
		return "bash", "sh", nil
	case "sh":
		return "sh", "sh", nil
	case "python":
		return "python3", "py", nil
	}
	return "", "", fmt.Errorf("unsupported language %q", lang)
}

func checkRequest(req ExecRequest) error {
	if !req.Mode.Valid() {
		return fmt.Errorf("invalid mode %q", req.Mode)
	}
	if !ValidName(req.Part) || (req.Step != "" && !ValidName(req.Step)) {
		return fmt.Errorf("invalid part %q", req.Part)
	}
	for k := range req.Env {
		if !envRE.MatchString(k) {
			return fmt.Errorf("invalid env name %q", k)
		}
	}
	return nil
}

// CallChecker is implemented by declarative executors that can check code
// against the target when a run is requested (mcp: that the server offers
// the tools and that the arguments, filled with the request's parameters,
// match their input schemas). env holds the parameters as APPROK_PARAM_*.
// An error refuses the request; a non-empty warning means the check could
// not run (for example, the target is unreachable) and goes with the
// request. Executors repeat the check before they act.
type CallChecker interface {
	CheckCalls(ctx context.Context, code string, env map[string]string) (warning string, err error)
}

// ContainerUser is implemented by declarative executors whose code acts on
// containers (docker). TouchedContainers lists the containers that the code
// touches, so validation can check the part's "container:<name>" targets
// (the lock keys) against the code.
type ContainerUser interface {
	TouchedContainers(code string) []string
}

// ErrOutputUnavailable is wrapped by the error of Session.Get when the target
// answered for good that there is no value: the output was never written, is
// too large or is no regular file. Asking again does not help. Any other
// error of Get means that the output could not be read this time.
var ErrOutputUnavailable = errors.New("output not available")

// unavailableError makes err an ErrOutputUnavailable and keeps its text.
type unavailableError struct{ err error }

func (u *unavailableError) Error() string   { return u.err.Error() }
func (u *unavailableError) Unwrap() []error { return []error{ErrOutputUnavailable, u.err} }

// ErrWorkdirNotRemoved is returned by Session.Close(ctx, true) when the
// remote work directory could not be removed, not even over a new
// connection. The caller schedules a later cleanup then.
var ErrWorkdirNotRemoved = errors.New("remote work directory not removed")
