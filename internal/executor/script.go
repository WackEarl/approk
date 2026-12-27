package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sandbox"
)

func init() { Register("script", newScript) }

// Script runs code locally in the approk container, through the sandbox
// helper (see package sandbox).
type Script struct {
	base   string
	grace  time.Duration
	spec   sandbox.Spec // Workdir is set per run
	runAs  sandbox.RunAs
	helper string
}

func newScript(alias string, cfg config.Executor, o Options) (Executor, error) {
	base := cfg.WorkDir
	if base == "" {
		base = filepath.Join(o.DataDir, "work", alias)
	}
	// The work directory is also the working directory of the child process,
	// so every path derived from it must be absolute.
	base, err := filepath.Abs(base)
	if err != nil {
		return nil, fmt.Errorf("executor %s: %w", alias, err)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, fmt.Errorf("executor %s: %w", alias, err)
	}
	g := o.KillGrace
	if g <= 0 {
		g = 10 * time.Second
	}
	s := &Script{base: base, grace: g, runAs: o.Sandbox.RunAs, helper: o.Sandbox.Helper,
		spec: sandbox.Spec{Profile: sandbox.Profile(cfg.Sandbox), Network: sandbox.Network(cfg.Network),
			Required: o.Sandbox.Required, AllowUnconfined: o.Sandbox.AllowUnconfined, ReadPaths: o.Sandbox.ReadPaths, WritePaths: o.Sandbox.WritePaths,
			Limits: o.Sandbox.Limits}}
	if s.spec.Profile == "" {
		s.spec.Profile = sandbox.Workdir
	}
	if s.spec.Network == "" {
		s.spec.Network = sandbox.NetAllow
	}
	if s.helper == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("executor %s: sandbox helper: %w", alias, err)
		}
		s.helper = exe
	}
	if s.runAs.Set {
		// The separate user must reach its work directory but must not list
		// or read anything else on the way. With the default work_dir this
		// covers the data directory; a custom work_dir needs searchable
		// parent directories, otherwise the script user cannot reach its
		// work directory and the probe run of approk doctor fails.
		dirs := []string{base}
		if cfg.WorkDir == "" {
			dirs = append(dirs, filepath.Dir(base), o.DataDir)
		}
		for _, d := range dirs {
			if err := os.Chmod(d, 0o711); err != nil { //nolint:gosec // G302: directories the separate script user must traverse (execute) but not list (read)
				return nil, fmt.Errorf("executor %s: %w", alias, err)
			}
		}
	}
	return s, nil
}

// Isolation implements Isolator. It names every setting that changes what
// a script can reach, so binding_hash changes with any of them.
func (s *Script) Isolation() string {
	list := func(p []string) string {
		if len(p) == 0 {
			return "none"
		}
		p = slices.Clone(p)
		slices.Sort(p)
		return strings.Join(p, " ")
	}
	write := list(s.spec.WritePaths)
	if s.spec.Profile != sandbox.Workdir {
		write = "ignored" // only profile workdir grants write_paths
	}
	return fmt.Sprintf("profile %s, network %s, run as %s, landlock required %v, allow unconfined %v, read paths %s, write paths %s, limits: %s",
		s.spec.Profile, s.spec.Network, s.runAs, s.spec.Required, s.spec.AllowUnconfined, list(s.spec.ReadPaths), write, s.spec.Limits)
}

// EnforcedIsolation implements EnforcementPreview. It predicts the sandbox
// line of a run on this host (for example that Landlock is unavailable).
func (s *Script) EnforcedIsolation() string {
	spec := s.spec
	spec.RunAs = s.runAs
	return sandbox.Expected(spec).Summary()
}

var workSubdirs = []string{"in", "out", "files", "code", "pids", "logs", "tmp"}

// Prepare implements Executor.
func (s *Script) Prepare(_ context.Context, runID string) (Session, error) {
	if !ValidName(runID) {
		return nil, errors.New("invalid run id")
	}
	wd := filepath.Join(s.base, runID)
	if err := os.Mkdir(wd, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	// Every later access of approk to the work directory goes through root,
	// which never resolves a path outside wd, even if a script managed to
	// replace a subdirectory with a symlink.
	root, err := os.OpenRoot(wd)
	if err != nil {
		return nil, err
	}
	for _, d := range workSubdirs {
		if err := root.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			root.Close()
			return nil, err
		}
	}
	if s.runAs.Set {
		if err := s.shareWorkdir(root); err != nil {
			root.Close()
			return nil, err
		}
	}
	return &scriptSession{s: s, wd: wd, root: root}, nil
}

// shareWorkdir sets the permissions for a separate script user: the work
// directory and pids/ and logs/ stay with approk; in/, files/ and code/ are
// readable; out/ and tmp/ belong to the script user.
func (s *Script) shareWorkdir(root *os.Root) error {
	modes := map[string]os.FileMode{".": 0o711, "in": 0o755, "files": 0o755, "code": 0o755, "pids": 0o700, "logs": 0o700}
	for d, m := range modes {
		if err := root.Chmod(d, m); err != nil {
			return err
		}
	}
	for _, d := range sandbox.WritableSubdirs {
		if err := root.Lchown(d, int(s.runAs.UID), int(s.runAs.GID)); err != nil {
			return fmt.Errorf("sandbox: chown %s: %w (run_as needs CAP_CHOWN)", d, err)
		}
	}
	return nil
}

// fileMode is the mode of files approk writes for the script to read.
func (s *Script) fileMode() os.FileMode {
	if s.runAs.Set {
		return 0o644
	}
	return 0o600
}

// Status implements Executor.
func (s *Script) Status(_ context.Context, runID string) (bool, string, error) {
	if !ValidName(runID) {
		return false, "", errors.New("invalid run id")
	}
	root, err := os.OpenRoot(filepath.Join(s.base, runID))
	if errors.Is(err, os.ErrNotExist) {
		return false, "no work directory", nil
	} else if err != nil {
		return false, "", err
	}
	defer root.Close()
	dir, err := root.Open("pids")
	if errors.Is(err, os.ErrNotExist) {
		return false, "no work directory", nil
	} else if err != nil {
		return false, "", err
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return false, "", err
	}
	var alive []string
	for _, e := range entries {
		b, err := readRegular(root, "pids/"+e.Name(), 64)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err == nil && pid > 1 && syscall.Kill(-pid, 0) == nil {
			alive = append(alive, strings.TrimSuffix(e.Name(), ".pid"))
		}
	}
	if len(alive) > 0 {
		return true, "running: " + strings.Join(alive, ", "), nil
	}
	return false, "no process running", nil
}

type scriptSession struct {
	s    *Script
	wd   string
	root *os.Root // wd; see Prepare
}

func (ss *scriptSession) Workdir() string { return ss.wd }

// statusTimeout bounds the wait for the helper's report.
const statusTimeout = 10 * time.Second

func (ss *scriptSession) Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error) {
	if err := checkRequest(req); err != nil {
		return ExecResult{}, err
	}
	name, ext, err := Interpreter(req.Language)
	if err != nil {
		return ExecResult{}, err
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		return ExecResult{}, err
	}
	rel := "code/" + req.Key() + "." + ext
	file := filepath.Join(ss.wd, rel)
	if err := writeFile(ss.root, rel, []byte(req.Code), ss.s.fileMode()); err != nil {
		return ExecResult{}, err
	}
	spec := ss.s.spec
	spec.Workdir = ss.wd
	spec.Grace = ss.s.grace
	spec.RunAs = ss.s.runAs
	args := append(append([]string{"sandbox-exec"}, spec.Args()...), "--", bin, file)
	cmd := exec.Command(ss.s.helper, args...)
	cmd.Dir = ss.wd
	// One entry per name: the variables approk sets overwrite those of the
	// request, so no duplicate is left for a reader to pick the wrong one.
	env := make(map[string]string, len(req.Env)+8)
	maps.Copy(env, req.Env)
	env["PATH"], env["LANG"], env["HOME"] = os.Getenv("PATH"), "C.UTF-8", ss.wd
	env["TMPDIR"] = filepath.Join(ss.wd, "tmp")
	env["APPROK_WORKDIR"], env["APPROK_OUT"] = ss.wd, filepath.Join(ss.wd, "out")
	env[sandbox.HelperEnv] = "1"
	if v, ok := os.LookupEnv(sandbox.TestABIEnv); ok && testing.Testing() {
		env[sandbox.TestABIEnv] = v
	}
	cmd.Env = make([]string, 0, len(env))
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout, cmd.Stderr = log, log
	// The helper keeps approk's own user. Only its second stage drops to the
	// script user (see sandbox.Spec.RunAs), so the script cannot signal the
	// supervisor.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	statusR, statusW, err := os.Pipe()
	if err != nil {
		return ExecResult{}, err
	}
	defer statusR.Close()
	cmd.ExtraFiles = []*os.File{statusW} // fd 3 = sandbox.StatusFD
	err = cmd.Start()
	statusW.Close()
	if err != nil {
		return ExecResult{}, err
	}
	pid := cmd.Process.Pid
	dec := json.NewDecoder(statusR)
	st, stErr := readStatus(dec, statusR)
	if stErr != nil || st.Error != "" {
		// The helper refused or died before the script started.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		if stErr != nil {
			return ExecResult{}, fmt.Errorf("sandbox helper: %w", stErr)
		}
		return ExecResult{Sandbox: st.Summary()}, fmt.Errorf("sandbox refused to run the script: %s", st.Error)
	}
	pidFile := "pids/" + req.Key() + ".pid"
	_ = writeFile(ss.root, pidFile, []byte(strconv.Itoa(pid)), 0o600)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	// The supervisor reports the exit of the script itself before it stops
	// leftovers. From then on the part deadline no longer applies.
	scriptExited := make(chan struct{})
	reported := make(chan bool, 1) // did the supervisor report the exit?
	go func() {
		var ex sandbox.ExitReport
		ok := dec.Decode(&ex) == nil && ex.Exited
		if ok {
			close(scriptExited)
		}
		reported <- ok
	}()
	var timeout <-chan time.Time
	if req.Timeout > 0 {
		t := time.NewTimer(req.Timeout)
		defer t.Stop()
		timeout = t.C
	}
	res := ExecResult{Sandbox: st.Summary()}
	ended := false // the script itself has exited
loop:
	for {
		select {
		case err = <-done:
			break loop
		case <-scriptExited:
			ended, scriptExited, timeout = true, nil, nil
		case <-timeout:
			if ended || closed(scriptExited) {
				ended, timeout = true, nil
				continue
			}
			res.TimedOut = true
			err = ss.kill(ctx, pid, done)
			break loop
		case <-ctx.Done():
			res.Canceled = true
			err = ss.kill(ctx, pid, done)
			break loop
		}
	}
	_ = ss.root.Remove(pidFile)
	// The supervisor reports the exit of the script before it ends. If it
	// ended without a report, it was killed or crashed and did not clean up:
	// stop what is left in the process group and fail the run.
	if !res.TimedOut && !res.Canceled && !supervisorReported(reported) {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return ExecResult{Sandbox: res.Sandbox, ExitCode: -1}, errSupervisorLost
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
		if res.ExitCode < 0 {
			res.ExitCode = 128 + int(ee.Sys().(syscall.WaitStatus).Signal())
		}
	case errors.Is(err, exec.ErrWaitDelay):
	default:
		return res, err
	}
	if (res.TimedOut || res.Canceled) && res.ExitCode == 0 {
		res.ExitCode = -1
	}
	return res, nil
}

// errSupervisorLost is returned when the sandbox supervisor ended without
// reporting the exit of the script.
var errSupervisorLost = errors.New("the sandbox supervisor ended unexpectedly; the run is not trusted and was stopped")

// supervisorReported waits briefly for the decoder goroutine's verdict.
func supervisorReported(reported <-chan bool) bool {
	select {
	case ok := <-reported:
		return ok
	case <-time.After(2 * time.Second):
		return false
	}
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// readStatus reads the helper's report from the status pipe.
func readStatus(dec *json.Decoder, r *os.File) (sandbox.Status, error) {
	var st sandbox.Status
	_ = r.SetReadDeadline(time.Now().Add(statusTimeout))
	err := dec.Decode(&st)
	_ = r.SetReadDeadline(time.Time{})
	if err != nil {
		return st, fmt.Errorf("no status report: %w", err)
	}
	return st, nil
}

// writeFile replaces name below root. It refuses a symlink at name, and
// root keeps every path inside the work directory.
func writeFile(root *os.Root, name string, data []byte, mode os.FileMode) error {
	if fi, err := root.Lstat(name); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("refusing %s: not a regular file", name)
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// readRegular reads a regular file below root of at most limit bytes. A
// symlink is refused even when it points inside root: the file must be
// the one the script wrote. The errors for a file of the wrong kind or size are
// ErrOutputUnavailable.
func readRegular(root *os.Root, name string, limit int) ([]byte, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, &unavailableError{fmt.Errorf("%s is not a regular file", name)}
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(before, fi) {
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	if fi.Size() > int64(limit) {
		return nil, &unavailableError{fmt.Errorf("%s exceeds %d bytes", name, limit)}
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err == nil && len(b) > limit {
		return nil, &unavailableError{fmt.Errorf("%s exceeds %d bytes", name, limit)}
	}
	return b, err
}

// kill terminates the process group: SIGTERM, then SIGKILL. The helper
// at the head of the group stops every descendant itself, including those
// that left the group, within the grace period; the extra margin gives it
// time to do so before the group gets SIGKILL. When ctx was cancelled because
// approk shuts down, killNow applies instead.
const killMargin = 2 * time.Second

// Stopping because of a shutdown: approk exits soon after (the engine waits
// 3 s), so scripts get a second to react to SIGTERM and then everything
// that is left is killed, including processes outside the process group.
const (
	shutdownTermWait  = time.Second
	shutdownHurryWait = 500 * time.Millisecond
)

func (ss *scriptSession) kill(ctx context.Context, pid int, done <-chan error) error {
	if errors.Is(context.Cause(ctx), ErrShutdown) {
		return killNow(pid, done)
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case err := <-done:
		_ = syscall.Kill(-pid, syscall.SIGKILL) // stray children
		return err
	case <-time.After(ss.s.grace + killMargin):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return <-done
	}
}

// killNow stops the script within shutdownTermWait + shutdownHurryWait
// whatever kill_grace is: SIGTERM to the group, then SIGUSR1 to the helper,
// which kills every descendant without further grace (also those that left
// the group), and finally SIGKILL to the group.
func killNow(pid int, done <-chan error) error {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	for _, step := range []struct {
		wait time.Duration
		then func()
	}{
		{shutdownTermWait, func() { _ = syscall.Kill(pid, syscall.SIGUSR1) }},
		{shutdownHurryWait, func() { _ = syscall.Kill(-pid, syscall.SIGKILL) }},
	} {
		select {
		case err := <-done:
			_ = syscall.Kill(-pid, syscall.SIGKILL) // stray children
			return err
		case <-time.After(step.wait):
			step.then()
		}
	}
	return <-done
}

func (ss *scriptSession) Put(_ context.Context, name string, data []byte) error {
	dir, file, err := SplitPath(name, "in", "files")
	if err != nil {
		return err
	}
	return writeFile(ss.root, dir+"/"+file, data, ss.s.fileMode())
}

func (ss *scriptSession) Get(_ context.Context, name string, limit int) ([]byte, error) {
	dir, file, err := SplitPath(name, "out")
	if err != nil {
		return nil, err
	}
	b, err := readRegular(ss.root, dir+"/"+file, limit)
	if errors.Is(err, os.ErrNotExist) {
		err = &unavailableError{err}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return b, nil
}

func (ss *scriptSession) Close(_ context.Context, remove bool) error {
	ss.root.Close()
	if !remove {
		return nil
	}
	// Through a root at the base directory: RemoveAll never follows a
	// symlink a script left in its work directory.
	base, err := os.OpenRoot(ss.s.base)
	if err != nil {
		return err
	}
	defer base.Close()
	return base.RemoveAll(filepath.Base(ss.wd))
}
