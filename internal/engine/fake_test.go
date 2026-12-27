package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WackEarl/approk/internal/executor"
)

// fakeExec is a scripted executor. Each line of a script is a command:
//
//	exit N | sleep DUR | echo TEXT | out NAME VALUE | failfirst N |
//	expectenv NAME VALUE | readin NAME | supervisorlost
//
// It records every call as "<key>" (part.step) in order.
type fakeExec struct {
	mu      sync.Mutex
	calls   []string
	counts  map[string]int
	codes   map[string][]string // the code of every call by key
	files   map[string][]byte   // workdir/name -> data
	envs    map[string]map[string]string
	running map[string]bool
	removed []string // work directories closed with remove
	causes  []error  // context.Cause of every cancelled sleep

	closeRemoveErr error // returned by Close(remove=true), and by Prepare while set

	putErr       func(name string) error // decides about every Put (nil: all pass)
	prepared     int                     // number of Prepare calls
	prepareErr   error                   // returned by Prepare
	dropOnPutErr bool                    // a failed Put also loses the connection

	getHook func(ctx context.Context, name string) error // decides about every Get, called without mu (nil: all pass)
	open    int                                          // sessions that are not closed
}

func newFake() *fakeExec {
	return &fakeExec{counts: map[string]int{}, codes: map[string][]string{}, files: map[string][]byte{}, envs: map[string]map[string]string{}, running: map[string]bool{}}
}

func (f *fakeExec) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Codes returns the code that was run for each call of a key.
func (f *fakeExec) Codes(key string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.codes[key]...)
}

// Causes returns the cancellation cause of every part that was cancelled.
func (f *fakeExec) Causes() []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]error(nil), f.causes...)
}

func (f *fakeExec) Env(key string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.envs[key]
}

func (f *fakeExec) setGetHook(hook func(ctx context.Context, name string) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.getHook = hook
}

func (f *fakeExec) setPrepareErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prepareErr = err
}

// Open is the number of sessions that are not closed.
func (f *fakeExec) Open() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

// CanRestartApprok lets parts of the fake executor use restarts_approk.
func (f *fakeExec) CanRestartApprok() bool { return true }

func (f *fakeExec) Prepare(_ context.Context, runID string) (executor.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.prepareErr != nil {
		return nil, f.prepareErr
	}
	f.prepared++
	f.open++
	return &fakeSession{f: f, wd: "/fake/" + runID}, nil
}

func (f *fakeExec) Status(_ context.Context, runID string) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running[runID] {
		return true, "running: fake", nil
	}
	return false, "no process running", nil
}

type fakeSession struct {
	f    *fakeExec
	wd   string
	lost bool // the connection is closed, like that of an ssh session
}

func (s *fakeSession) Disconnected() bool {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	return s.lost
}

func (s *fakeSession) Workdir() string { return s.wd }

func (s *fakeSession) Exec(ctx context.Context, req executor.ExecRequest, log io.Writer) (executor.ExecResult, error) {
	f := s.f
	key := req.Key()
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.counts[key]++
	f.codes[key] = append(f.codes[key], req.Code)
	n := f.counts[key]
	env := map[string]string{}
	maps.Copy(env, req.Env)
	f.envs[key] = env
	f.mu.Unlock()

	var timeout <-chan time.Time
	if req.Timeout > 0 {
		t := time.NewTimer(req.Timeout)
		defer t.Stop()
		timeout = t.C
	}
	for line := range strings.SplitSeq(req.Code, "\n") {
		cmd, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch cmd {
		case "exit":
			code, _ := strconv.Atoi(arg)
			return executor.ExecResult{ExitCode: code}, nil
		case "echo":
			fmt.Fprintln(log, arg)
		case "echoenv":
			fmt.Fprintln(log, env[arg])
		case "out":
			name, val, _ := strings.Cut(arg, " ")
			f.mu.Lock()
			f.files[s.wd+"/out/"+name] = []byte(val)
			f.mu.Unlock()
		case "readin":
			f.mu.Lock()
			data := f.files[s.wd+"/in/"+arg]
			f.mu.Unlock()
			fmt.Fprintf(log, "in %s=%s\n", arg, data)
		case "failfirst":
			k, _ := strconv.Atoi(arg)
			if n <= k {
				return executor.ExecResult{ExitCode: 1}, nil
			}
		case "expectenv":
			name, val, _ := strings.Cut(arg, " ")
			if env[name] != val {
				fmt.Fprintf(log, "env %s=%q, want %q\n", name, env[name], val)
				return executor.ExecResult{ExitCode: 99}, nil
			}
		case "supervisorlost":
			// The sandbox supervisor ended without reporting the script.
			return executor.ExecResult{ExitCode: -1}, errors.New("the sandbox supervisor ended unexpectedly; the run is not trusted and was stopped")
		case "restart":
			// Code that restarts approk: it runs until approk is shut down and
			// is then left running on the target, like the ssh executor does.
			select {
			case <-timeout:
				return executor.ExecResult{ExitCode: -1, TimedOut: true}, nil
			case <-ctx.Done():
				f.mu.Lock()
				f.causes = append(f.causes, context.Cause(ctx))
				f.mu.Unlock()
				if req.Restarts && errors.Is(context.Cause(ctx), executor.ErrShutdown) {
					return executor.ExecResult{ExitCode: -1, Canceled: true, Detached: true}, nil
				}
				return executor.ExecResult{ExitCode: -1, Canceled: true}, nil
			}
		case "sleep":
			d, _ := time.ParseDuration(arg)
			select {
			case <-time.After(d):
			case <-timeout:
				return executor.ExecResult{ExitCode: -1, TimedOut: true}, nil
			case <-ctx.Done():
				f.mu.Lock()
				f.causes = append(f.causes, context.Cause(ctx))
				f.mu.Unlock()
				return executor.ExecResult{ExitCode: -1, Canceled: true}, nil
			}
		}
	}
	return executor.ExecResult{}, nil
}

func (s *fakeSession) Put(_ context.Context, name string, data []byte) error {
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	if s.lost {
		return errors.New("connection closed")
	}
	if s.f.putErr != nil {
		if err := s.f.putErr(name); err != nil {
			s.lost = s.f.dropOnPutErr
			return err
		}
	}
	s.f.files[s.wd+"/"+name] = data
	return nil
}

func (s *fakeSession) Get(ctx context.Context, name string, _ int) ([]byte, error) {
	s.f.mu.Lock()
	hook := s.f.getHook
	s.f.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, name); err != nil {
			return nil, err
		}
	}
	s.f.mu.Lock()
	defer s.f.mu.Unlock()
	d, ok := s.f.files[s.wd+"/"+name]
	if !ok {
		return nil, fmt.Errorf("missing %s: %w", name, executor.ErrOutputUnavailable)
	}
	return d, nil
}

func (s *fakeSession) Close(_ context.Context, remove bool) error {
	s.f.mu.Lock()
	s.f.open--
	cerr := s.f.closeRemoveErr
	s.f.mu.Unlock()
	if remove && cerr != nil {
		return cerr
	}
	if remove {
		s.f.mu.Lock()
		s.f.removed = append(s.f.removed, s.wd)
		s.f.mu.Unlock()
	}
	return nil
}

func (f *fakeExec) Removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.removed...)
}
