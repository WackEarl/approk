package executor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/WackEarl/approk/internal/config"
)

func init() { Register("script", newScript) }

// Script runs code locally in the approk container.
type Script struct {
	base  string
	grace time.Duration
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
	return &Script{base: base, grace: g}, nil
}

var workSubdirs = []string{"in", "out", "files", "code", "pids", "logs"}

// Prepare implements Executor.
func (s *Script) Prepare(_ context.Context, runID string) (Session, error) {
	if !ValidName(runID) {
		return nil, errors.New("invalid run id")
	}
	wd := filepath.Join(s.base, runID)
	for _, d := range workSubdirs {
		if err := os.MkdirAll(filepath.Join(wd, d), 0o700); err != nil {
			return nil, err
		}
	}
	return &scriptSession{s: s, wd: wd}, nil
}

// Status implements Executor.
func (s *Script) Status(_ context.Context, runID string) (bool, string, error) {
	if !ValidName(runID) {
		return false, "", errors.New("invalid run id")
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

func (ss *scriptSession) Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error) {
	if err := checkRequest(req); err != nil {
		return ExecResult{}, err
	}
	bin, ext, err := Interpreter(req.Language)
	if err != nil {
		return ExecResult{}, err
	}
	file := filepath.Join(ss.wd, "code", req.Key()+"."+ext)
	if err := os.WriteFile(file, []byte(req.Code), 0o600); err != nil {
		return ExecResult{}, err
	}
	cmd := exec.Command(bin, file)
	cmd.Dir = ss.wd
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + ss.wd,
		"APPROK_WORKDIR=" + ss.wd, "APPROK_OUT=" + filepath.Join(ss.wd, "out")}
	for k, v := range req.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return ExecResult{}, err
	}
	pid := cmd.Process.Pid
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
	var res ExecResult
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
	p := filepath.Join(ss.wd, dir, file)
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink %s", name)
	}
	return os.WriteFile(p, data, 0o600)
}

func (ss *scriptSession) Get(_ context.Context, name string, max int) ([]byte, error) {
	dir, file, err := SplitPath(name, "out")
	if err != nil {
		return nil, err
	}
	p := filepath.Join(ss.wd, dir, file)
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if fi.Size() > int64(max) {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, max)
	}
	return os.ReadFile(p)
}

func (ss *scriptSession) Close(_ context.Context, remove bool) error {
	if remove {
		return os.RemoveAll(ss.wd)
	}
	return nil
}
