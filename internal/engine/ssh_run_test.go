package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/sshfake"
	"github.com/WackEarl/approk/internal/store"
)

// newSSHEnv is newEnv with the real ssh executor, connected to an in-process
// target that runs the reference wrapper.
func newSSHEnv(t *testing.T, tweak func(*config.Config)) (*env, *sshfake.Server) {
	t.Helper()
	srv := sshfake.Start(t, "../../contrib/approk-wrapper.sh")
	ex, err := executor.New("fake", srv.Config, executor.Options{KillGrace: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	en := newEnv(t, tweak)
	en.e.execs["fake"] = ex
	en.execs = en.e.execs
	return en, srv
}

// startSlowOutput starts a run whose only part writes an output, then runs on
// until it is stopped. The revert logs the output it got.
func (en *env) startSlowOutput(srv *sshfake.Server, timeout time.Duration) *store.Run {
	en.t.Helper()
	p := part("a", action.Reversible, `printf 41 >"$APPROK_OUT/old.tmp"; mv "$APPROK_OUT/old.tmp" "$APPROK_OUT/old"; sleep 30`)
	p.Outputs, p.Targets, p.Timeout = []string{"old"}, []string{"container:web"}, action.Duration(timeout)
	p.Revert = &action.Step{Run: `echo "old=$(cat "${APPROK_IN_OLD:-/dev/null}")"`, Test: script("exit 0"), Timeout: action.Duration(10 * time.Second)}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		en.t.Fatal(err)
	}
	eventually(en.t, "the output of the part", func() bool {
		_, err := os.Stat(filepath.Join(srv.Base, r.ID, "out", "old"))
		return err == nil
	})
	return r
}

func archived(t *testing.T, r *store.Run, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.ArchivePath, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The outputs of a stopped part used to be read with the context that had
// already ended. That closed the ssh connection, and the revert failed on it.
func TestCancelWithOutputsReverts(t *testing.T) {
	wantReverted := func(t *testing.T, en *env, r *store.Run, old string) {
		t.Helper()
		if r.State != store.StateReverted {
			t.Fatalf("run is %s (%s), want reverted\n%s", r.State, r.Message, archived(t, r, "run.log"))
		}
		if got := archived(t, r, "parts/01-a/revert.log"); !strings.Contains(got, "old="+old+"\n") {
			t.Errorf("revert log %q, want the output %q", got, old)
		}
		if l := en.locks(r.ID); len(l) != 0 {
			t.Errorf("locks left: %v", l)
		}
	}
	t.Run("cancel", func(t *testing.T) {
		en, srv := newSSHEnv(t, nil)
		r := en.startSlowOutput(srv, time.Minute)
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		wantReverted(t, en, en.wait(r.ID), "41")
	})
	t.Run("run_timeout_max", func(t *testing.T) {
		en, srv := newSSHEnv(t, func(c *config.Config) { c.Limits.RunTimeoutMax = action.Duration(3 * time.Second) })
		r := en.startSlowOutput(srv, time.Minute)
		wantReverted(t, en, en.wait(r.ID), "41")
	})
	t.Run("reading hangs", func(t *testing.T) {
		old := outputsAfterEnd
		outputsAfterEnd = 500 * time.Millisecond
		t.Cleanup(func() { outputsAfterEnd = old })
		en, srv := newSSHEnv(t, nil)
		srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
			if r.Mode == "get" {
				return sshfake.Hang
			}
			return sshfake.Pass
		})
		r := en.startSlowOutput(srv, time.Minute)
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		wantReverted(t, en, en.wait(r.ID), "")
		if n := srv.Conns(); n != 2 {
			t.Errorf("%d connections, want a second one for the revert", n)
		}
	})
	t.Run("kill closed the connection", func(t *testing.T) {
		en, srv := newSSHEnv(t, nil)
		srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
			if r.Mode == "kill" {
				return sshfake.Drop
			}
			return sshfake.Pass
		})
		r := en.startSlowOutput(srv, 2*time.Second) // the timeout of the part, the run goes on
		wantReverted(t, en, en.wait(r.ID), "41")
	})
}

// A cancel while the outputs of a finished part are read must not lose them.
func TestCancelWhileReadingOutputsReverts(t *testing.T) {
	en, srv := newSSHEnv(t, nil)
	reading := make(chan struct{}, 1)
	srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
		if r.Mode == "get" && r.Conn == 1 {
			reading <- struct{}{}
			return sshfake.Hang
		}
		return sshfake.Pass
	})
	p := part("a", action.Reversible, `printf 41 >"$APPROK_OUT/old"`)
	p.Outputs = []string{"old"}
	p.Revert = &action.Step{Run: `echo "old=$(cat "$APPROK_IN_OLD")"`, Test: script("exit 0")}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reading:
	case <-time.After(10 * time.Second):
		t.Fatal("the output was not read")
	}
	if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State != store.StateReverted {
		t.Fatalf("run is %s (%s), want reverted", r.State, r.Message)
	}
	if got := archived(t, r, "parts/01-a/revert.log"); !strings.Contains(got, "old=41\n") {
		t.Errorf("revert log %q, want the output", got)
	}
}

// While approk shuts down there is no revert, so the outputs are not read.
func TestShutdownReadsNoOutputs(t *testing.T) {
	en, srv := newSSHEnv(t, nil)
	r := en.startSlowOutput(srv, time.Minute)
	en.e.Shutdown(10 * time.Second)
	if got := en.state(r.ID); got != store.StateInterrupted {
		t.Errorf("run is %s, want interrupted", got)
	}
	for _, q := range srv.Requests() {
		if q.Mode == "get" {
			t.Error("an output was read during the shutdown")
		}
	}
	if n := srv.Conns(); n != 1 {
		t.Errorf("%d connections, want no new one during the shutdown", n)
	}
}

// A stop that the target did not confirm is visible in the log and in the
// message of the part.
func TestKillNotConfirmed(t *testing.T) {
	for name, c := range map[string]struct {
		timeout time.Duration
		kill    sshfake.Verdict
		message string
	}{
		"timeout":   {2 * time.Second, sshfake.Drop, "code timed out; the remote process did not stop"},
		"cancel":    {time.Minute, sshfake.Drop, "cancelled; the remote process did not stop"},
		"confirmed": {2 * time.Second, sshfake.Pass, "code timed out"},
	} {
		t.Run(name, func(t *testing.T) {
			en, srv := newSSHEnv(t, nil)
			srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
				if r.Mode == "kill" {
					return c.kill
				}
				return sshfake.Pass
			})
			r := en.startSlowOutput(srv, c.timeout)
			if name == "cancel" {
				if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
					t.Fatal(err)
				}
			}
			r = en.wait(r.ID)
			if got := r.Parts[0].Message; got != c.message {
				t.Errorf("message %q, want %q", got, c.message)
			}
			for _, f := range []string{"run.log", "parts/01-a/run.log"} {
				if got := strings.Contains(archived(t, r, f), "the remote process did not stop"); got != (c.kill != sshfake.Pass) {
					t.Errorf("%s says that the process did not stop: %v", f, got)
				}
			}
		})
	}
}

// filesAction is an action with two files and two parts that a dry run runs.
func filesAction() action.Action {
	a, b := part("a", action.Safe, "exit 0"), part("b", action.Safe, "exit 0")
	a.DryRun, b.DryRun = new(true), new(true)
	return action.Action{ID: "act", Title: "t", Parts: []action.Part{a, b},
		Files: []action.File{{Name: "one", Content: "1"}, {Name: "two", Content: "2"}}}
}

// A session whose files were not uploaded completely used to be handed out to
// the next step as if it was complete.
func TestSessionUploadFails(t *testing.T) {
	prepare := func(t *testing.T, putErr func(string) error) (*env, *runCtx) {
		t.Helper()
		en := newEnv(t, nil)
		en.addAction(filesAction())
		r := en.request("act", nil)
		rc, err := en.e.prepareRun(t.Context(), r, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { rc.runFile.Close() })
		en.fake.mu.Lock()
		en.fake.putErr, en.fake.prepared, en.fake.removed = putErr, 0, nil
		clear(en.fake.files)
		en.fake.mu.Unlock()
		return en, rc
	}
	failTwo := func(times int) func(string) error {
		return func(name string) error {
			if name == "files/two" && times != 0 {
				times--
				return errors.New("disk full")
			}
			return nil
		}
	}
	for _, drop := range []bool{false, true} {
		name, wantPrepared := "next access uploads again", 1
		if drop {
			name, wantPrepared = "next access reconnects and uploads again", 2
		}
		t.Run(name, func(t *testing.T) {
			en, rc := prepare(t, failTwo(1))
			en.fake.dropOnPutErr = drop
			if _, err := rc.session(t.Context(), "fake"); err == nil {
				t.Fatal("a session without its files was handed out")
			}
			en.fake.mu.Lock()
			clear(en.fake.files) // every file has to be sent again
			en.fake.mu.Unlock()
			s, err := rc.session(t.Context(), "fake")
			if err != nil {
				t.Fatal(err)
			}
			for f, want := range map[string]string{"one": "1", "two": "2"} {
				if got := string(en.fake.files[s.Workdir()+"/files/"+f]); got != want {
					t.Errorf("file %s = %q, want %q", f, got, want)
				}
			}
			if en.fake.prepared != wantPrepared {
				t.Errorf("prepared %d times, want %d", en.fake.prepared, wantPrepared)
			}
			if got := en.fake.Removed(); len(got) != 0 {
				t.Errorf("work directory removed on the way: %v", got)
			}
		})
	}
	t.Run("no new connection: the work directory is still cleaned up", func(t *testing.T) {
		en, rc := prepare(t, failTwo(-1))
		en.fake.dropOnPutErr = true
		_, err1 := rc.session(t.Context(), "fake")
		en.fake.prepareErr = errors.New("unreachable")
		_, err2 := rc.session(t.Context(), "fake")
		if err1 == nil || err2 == nil {
			t.Fatalf("errors %v, %v, want both", err1, err2)
		}
		rc.closeSessions(true)
		if got := en.fake.Removed(); len(got) != 1 {
			t.Errorf("removed %v, want the work directory", got)
		}
	})
	t.Run("no script starts while it fails", func(t *testing.T) {
		en := newEnv(t, nil)
		en.fake.putErr = failTwo(-1)
		en.addAction(filesAction())
		r := en.request("act", nil)
		en.e.dryRun(r.ID)
		if got := en.fake.Calls(); len(got) != 0 {
			t.Errorf("scripts started without their files: %v", got)
		}
		if got, want := en.fake.Removed(), "/fake/"+r.ID+dryRunWorkdirSuffix; !slices.Contains(got, want) {
			t.Errorf("removed %v, want %s", got, want)
		}
	})
}

// A target that accepts connection and login, but no longer answers, must not
// keep a run waiting.
func TestTargetStopsAnswering(t *testing.T) {
	setup := func(t *testing.T) (*env, *sshfake.Server) {
		t.Helper()
		old := sessionRequestMax
		sessionRequestMax = time.Second
		t.Cleanup(func() { sessionRequestMax = old })
		return newSSHEnv(t, nil)
	}
	const cause = "the target did not answer within 1s"
	// finished is en.wait with room for the grace of the stop as well.
	finished := func(en *env, id string) *store.Run {
		en.t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !store.Final(en.state(id)) {
			if time.Now().After(deadline) {
				en.t.Fatalf("run %s stuck in %s", id, en.state(id))
			}
			time.Sleep(10 * time.Millisecond)
		}
		return en.wait(id)
	}
	// loseConnection lets the stop of the part drop the connection, and leaves
	// the preparation of the connections that hang picks unanswered.
	loseConnection := func(srv *sshfake.Server, hang func(conn int) bool) {
		srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
			switch {
			case r.Mode == "kill":
				return sshfake.Drop
			case r.Mode == "prepare" && hang(r.Conn):
				return sshfake.Hang
			}
			return sshfake.Pass
		})
	}
	// start approves a run of the action without waiting for it.
	start := func(en *env, a action.Action) *store.Run {
		en.t.Helper()
		en.addAction(a)
		r := en.request(a.ID, nil)
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			en.t.Fatal(err)
		}
		return r
	}

	t.Run("no command runs any more", func(t *testing.T) {
		en, srv := setup(t)
		r := en.startSlowOutput(srv, 2*time.Second)
		srv.HoldExec()
		r = finished(en, r.ID)
		if r.State != store.StateHalted || !strings.Contains(r.Message, "revert of part a failed") {
			t.Errorf("run is %s (%s), want halted by the failed revert", r.State, r.Message)
		}
		if got := archived(t, r, "parts/01-a/revert.log"); !strings.Contains(got, cause) {
			t.Errorf("revert log %q, want the cause", got)
		}
	})
	t.Run("one preparation hangs", func(t *testing.T) {
		en, srv := setup(t)
		loseConnection(srv, func(conn int) bool { return conn == 2 })
		r := finished(en, en.startSlowOutput(srv, 2*time.Second).ID)
		if r.State != store.StateReverted {
			t.Errorf("run is %s (%s), want reverted\n%s", r.State, r.Message, archived(t, r, "run.log"))
		}
		if n := srv.Conns(); n != 3 {
			t.Errorf("%d connections, want a third one for the revert", n)
		}
	})
	t.Run("no session for the outputs", func(t *testing.T) {
		en, srv := setup(t)
		loseConnection(srv, func(conn int) bool { return conn > 1 })
		p := part("a", action.Reversible, `sleep 30`)
		p.Outputs, p.Timeout = []string{"x", "y", "z"}, action.Duration(2*time.Second)
		r := finished(en, start(en, action.Action{ID: "act", Title: "t", Parts: []action.Part{p}}).ID)
		if r.State != store.StateHalted {
			t.Errorf("run is %s (%s), want halted", r.State, r.Message)
		}
		log := archived(t, r, "parts/01-a/run.log")
		for _, n := range p.Outputs {
			if !strings.Contains(log, "output "+n+" not available: ") {
				t.Errorf("run log %q, want a line for output %s", log, n)
			}
		}
		if n := srv.Conns(); n != 3 {
			t.Errorf("%d connections, want one to read the outputs and one for the revert", n)
		}
	})
	t.Run("upload of a file hangs", func(t *testing.T) {
		en, srv := setup(t)
		srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
			if r.Mode == "put" {
				return sshfake.Hang
			}
			return sshfake.Pass
		})
		a := action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")},
			Files: []action.File{{Name: "one", Content: "1"}}}
		r := finished(en, start(en, a).ID)
		if got := r.Parts[0].Message; !strings.HasPrefix(got, "executor: ") || !strings.Contains(got, cause) {
			t.Errorf("message %q, want the cause", got)
		}
	})
	t.Run("upload of an input hangs", func(t *testing.T) {
		en, srv := setup(t)
		srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
			if r.Mode == "put" && r.Conn == 1 {
				return sshfake.Hang
			}
			return sshfake.Pass
		})
		a, b := part("a", action.Reversible, `printf 41 >"$APPROK_OUT/x"`), part("b", action.Safe, "exit 0")
		a.Outputs, b.Inputs = []string{"x"}, []string{"x"}
		r := finished(en, start(en, action.Action{ID: "act", Title: "t", Parts: []action.Part{a, b}}).ID)
		if got := r.Parts[1].Message; !strings.HasPrefix(got, "inputs: ") || !strings.Contains(got, cause) {
			t.Errorf("message %q, want the cause", got)
		}
		if r.State != store.StateReverted {
			t.Errorf("run is %s (%s), want reverted", r.State, r.Message)
		}
	})
}
