package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
			Required: o.Sandbox.Required, ReadPaths: o.Sandbox.ReadPaths, WritePaths: o.Sandbox.WritePaths}}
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
		// parent directories (approk doctor checks it).
		dirs := []string{base}
		if cfg.WorkDir == "" {
			dirs = append(dirs, filepath.Dir(base), o.DataDir)
		}
		for _, d := range dirs {
			if err := os.Chmod(d, 0o711); err != nil {
				return nil, fmt.Errorf("executor %s: %w", alias, err)
			}
		}
	}
	return s, nil
}

// Isolation implements Isolator.
func (s *Script) Isolation() string {
	return fmt.Sprintf("profile %s, network %s, run as %s, landlock required %v",
		s.spec.Profile, s.spec.Network, s.runAs, s.spec.Required)
}

var workSubdirs = []string{"in", "out", "files", "code", "pids", "logs", "tmp"}

// Prepare implements Executor.
func (s *Script) Prepare(_ context.Context, runID string) (Session, error) {
	if !ValidName(runID) {
		return nil, fmt.Errorf("invalid run id")
	}
	wd := filepath.Join(s.base, runID)
	for _, d := range workSubdirs {
		if err := os.MkdirAll(filepath.Join(wd, d), 0o700); err != nil {
			return nil, err
		}
	}
	if s.runAs.Set {
		if err := s.shareWorkdir(wd); err != nil {
			return nil, err
		}
	}
	return &scriptSession{s: s, wd: wd}, nil
}

// shareWorkdir sets the permissions for a separate script user: the work
// directory and pids/ and logs/ stay with approk; in/, files/ and code/ are
// readable; out/ and tmp/ belong to the script user.
func (s *Script) shareWorkdir(wd string) error {
	modes := map[string]os.FileMode{"": 0o711, "in": 0o755, "files": 0o755, "code": 0o755, "pids": 0o700, "logs": 0o700}
	for d, m := range modes {
		if err := os.Chmod(filepath.Join(wd, d), m); err != nil {
			return err
		}
	}
	for _, d := range sandbox.WritableSubdirs {
		p := filepath.Join(wd, d)
		if err := os.Lchown(p, int(s.runAs.UID), int(s.runAs.GID)); err != nil {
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
		return false, "", fmt.Errorf("invalid run id")
	}
	entries, err := os.ReadDir(filepath.Join(s.base, runID, "pids"))
	if errors.Is(err, os.ErrNotExist) {
		return false, "no work directory", nil
	} else if err != nil {
		return false, "", err
	}
	var alive []string
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(s.base, runID, "pids", e.Name()))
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
	s  *Script
	wd string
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
	file := filepath.Join(ss.wd, "code", req.Key()+"."+ext)
	if err := writeFile(file, []byte(req.Code), ss.s.fileMode()); err != nil {
		return ExecResult{}, err
	}
	spec := ss.s.spec
	spec.Workdir = ss.wd
	args := append(append([]string{"sandbox-exec"}, spec.Args()...), "--", bin, file)
	cmd := exec.Command(ss.s.helper, args...)
	cmd.Dir = ss.wd
	// Fixed variables come last so that they win over the request.
	cmd.Env = nil
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(cmd.Env, "PATH="+os.Getenv("PATH"), "LANG=C.UTF-8", "HOME="+ss.wd,
		"TMPDIR="+filepath.Join(ss.wd, "tmp"),
		"APPROK_WORKDIR="+ss.wd, "APPROK_OUT="+filepath.Join(ss.wd, "out"), sandbox.HelperEnv+"=1")
	if v, ok := os.LookupEnv(sandbox.TestABIEnv); ok && testing.Testing() {
		cmd.Env = append(cmd.Env, sandbox.TestABIEnv+"="+v)
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if ss.s.runAs.Set {
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: ss.s.runAs.UID, Gid: ss.s.runAs.GID, Groups: []uint32{}}
	}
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
		if ss.s.runAs.Set && errors.Is(err, os.ErrPermission) {
			return ExecResult{}, fmt.Errorf("the script user %s cannot execute %s or enter the work directory: %w", ss.s.runAs, ss.s.helper, err)
		}
		return ExecResult{}, err
	}
	pid := cmd.Process.Pid
	st, stErr := readStatus(statusR)
	if stErr != nil || st.Error != "" {
		// The helper refused or died before the script started.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		if stErr != nil {
			return ExecResult{}, fmt.Errorf("sandbox helper: %w", stErr)
		}
		return ExecResult{Sandbox: st.Summary()}, fmt.Errorf("sandbox refused to run the script: %s", st.Error)
	}
	pidFile := filepath.Join(ss.wd, "pids", req.Key()+".pid")
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(pid)), 0o600)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var timeout <-chan time.Time
	if req.Timeout > 0 {
		t := time.NewTimer(req.Timeout)
		defer t.Stop()
		timeout = t.C
	}
	res := ExecResult{Sandbox: st.Summary()}
	select {
	case err = <-done:
	case <-timeout:
		res.TimedOut = true
		err = ss.kill(pid, done)
	case <-ctx.Done():
		res.Canceled = true
		err = ss.kill(pid, done)
	}
	_ = os.Remove(pidFile)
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

// readStatus reads the helper's report from the status pipe.
func readStatus(r *os.File) (sandbox.Status, error) {
	var st sandbox.Status
	_ = r.SetReadDeadline(time.Now().Add(statusTimeout))
	if err := json.NewDecoder(r).Decode(&st); err != nil {
		return st, fmt.Errorf("no status report: %w", err)
	}
	return st, nil
}

// writeFile replaces p without following a symlink at p.
func writeFile(p string, data []byte, mode os.FileMode) error {
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink %s", filepath.Base(p))
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, mode)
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

// kill terminates the process group: SIGTERM, then SIGKILL after grace.
func (ss *scriptSession) kill(pid int, done <-chan error) error {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case err := <-done:
		_ = syscall.Kill(-pid, syscall.SIGKILL) // stray children
		return err
	case <-time.After(ss.s.grace):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		return <-done
	}
}

func (ss *scriptSession) Put(_ context.Context, name string, data []byte) error {
	dir, file, err := SplitPath(name, "in", "files")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(ss.wd, dir, file), data, ss.s.fileMode())
}

func (ss *scriptSession) Get(_ context.Context, name string, max int) ([]byte, error) {
	dir, file, err := SplitPath(name, "out")
	if err != nil {
		return nil, err
	}
	// O_NOFOLLOW and fstat: the script may own out/ and could swap the
	// file for a symlink to something only approk can read.
	f, err := os.OpenFile(filepath.Join(ss.wd, dir, file), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if fi.Size() > int64(max) {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, max)
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err == nil && len(b) > max {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, max)
	}
	return b, err
}

func (ss *scriptSession) Close(_ context.Context, remove bool) error {
	if remove {
		return os.RemoveAll(ss.wd)
	}
	return nil
}
