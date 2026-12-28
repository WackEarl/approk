package engine

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/dockerfake"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// A docker exec that approk stopped waiting for may still run. The run keeps
// the locks of the part until a person releases them (Vikunja 566).

const (
	execEvent  = "exec_may_still_run"
	noteWeb    = "the command may still run in container web; locks kept until released"
	secretArg  = "argument-of-the-command"
	fileTarget = "file:/x"
)

// execFake is an engine with the docker alias "dock" on a fake Docker API. Its
// commands run, undo, check, pre and save exec in the container web, dbrun in
// db. on decides what the nth exec of a command does.
type execFake struct {
	*env
	docker *dockerfake.Server
	log    *logRecorder

	mu    sync.Mutex
	count map[string]int
	on    func(cmd string, n int) dockerfake.Result
}

func (x *execFake) ran(cmd string) int {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.count[cmd]
}

// cut breaks the connection while the command runs.
func (x *execFake) cut() dockerfake.Result {
	time.AfterFunc(30*time.Millisecond, x.docker.CloseClientConnections)
	return hangs
}

var hangs = dockerfake.Result{Stdout: "working\n", Hang: true}

func newExecFake(t *testing.T, tweak func(*config.Config)) *execFake {
	t.Helper()
	x := &execFake{docker: dockerfake.New(t), log: &logRecorder{}, count: map[string]int{}}
	x.docker.Add("web", dockerfake.Container{Image: "nginx:1", Running: true})
	x.docker.Add("db", dockerfake.Container{Image: "postgres:18", Running: true})
	x.docker.Exec = func(cmd []string) dockerfake.Result {
		x.mu.Lock()
		x.count[cmd[0]]++
		n, on := x.count[cmd[0]], x.on
		x.mu.Unlock()
		if on == nil {
			return dockerfake.Result{}
		}
		return on(cmd[0], n)
	}
	ops := []string{"status", "start", "stop", "restart"}
	c := config.Executor{Type: "docker", Endpoint: "tcp://" + strings.TrimPrefix(x.docker.URL, "http://"),
		Containers: map[string][]string{"web": ops, "db": ops}, Commands: map[string]config.DockerCommand{}}
	for _, name := range []string{"run", "undo", "check", "pre", "save", "dbrun"} {
		container := "web"
		if name == "dbrun" {
			container = "db"
		}
		c.Commands[name] = config.DockerCommand{Container: container, Command: []string{name, secretArg}}
	}
	x.env = newEnv(t, func(cfg *config.Config) {
		cfg.Executors["dock"] = c
		if tweak != nil {
			tweak(cfg)
		}
	})
	x.close()
	dock, err := executor.New("dock", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	x.execs = map[string]executor.Executor{"fake": x.fake, "noadhoc": x.fake, "dock": dock}
	x.env.log = slog.New(x.log)
	x.open()
	return x
}

// dockPart is a docker part on the container web whose scripts time out fast.
func dockPart(id string, cat action.Category, code string) action.Part {
	p := part(id, cat, "")
	p.Executor, p.Language, p.Code = "dock", executor.DockerLanguage, code
	p.Targets, p.Timeout = []string{testTarget}, action.Duration(400*time.Millisecond)
	p.Test = script("running web")
	if p.Revert != nil {
		p.Revert = &action.Step{Run: "exec undo", Timeout: action.Duration(400 * time.Millisecond), Test: script("running web")}
	}
	return p
}

func (x *execFake) add(parts ...action.Part) {
	x.t.Helper()
	x.addAction(action.Action{ID: "act", Title: "t", Parts: parts})
}

func (x *execFake) wantEnd(r *store.Run, state string, locks ...string) {
	x.t.Helper()
	if r.State != state {
		x.t.Errorf("run ended %q (%s), want %q", r.State, r.Message, state)
	}
	if got := x.locks(r.ID); !slices.Equal(got, locks) {
		x.t.Errorf("locks after the end = %v, want %v", got, locks)
	}
}

// wantKept checks that the message and the audit log name the container.
func (x *execFake) wantKept(r *store.Run, state string, locks ...string) {
	x.t.Helper()
	x.wantEnd(r, state, locks...)
	if !strings.Contains(r.Message, noteWeb) {
		x.t.Errorf("message %q does not say %q", r.Message, noteWeb)
	}
	if got := x.archivedState(r.ID); got != state {
		x.t.Errorf("run.json says %q, want %q", got, state)
	}
	es, err := x.st.SearchAudit(context.Background(), store.AuditFilter{RunID: r.ID, Limit: 100})
	if err != nil {
		x.t.Fatal(err)
	}
	found := false
	for _, e := range es {
		if strings.Contains(e.Details, secretArg) {
			x.t.Errorf("audit entry %s shows the command: %s", e.Event, e.Details)
		}
		found = found || (e.Event == execEvent && strings.Contains(e.Details, "part a: ") && strings.Contains(e.Details, "container web"))
	}
	if !found {
		x.t.Errorf("no audit entry %s for part a and container web: %v", execEvent, x.auditEvents(r.ID))
	}
	if strings.Contains(r.Message, secretArg) {
		x.t.Errorf("message shows the command: %s", r.Message)
	}
}

func TestExecMayStillRunCodeTimeout(t *testing.T) {
	x := newExecFake(t, nil)
	x.on = func(cmd string, _ int) dockerfake.Result {
		if cmd == "run" {
			return hangs
		}
		return dockerfake.Result{}
	}
	other := dockPart("o", action.Safe, "exec dbrun")
	other.Targets, other.Test = []string{otherTarget}, script("running db")
	a := dockPart("a", action.Reversible, "exec run")
	a.Targets = []string{testTarget, fileTarget}
	x.add(other, a)
	r := x.finishedRun("act")
	// All targets of the part stay locked, the target of the other part is free.
	x.wantKept(r, store.StateReverted, testTarget, fileTarget)
	if x.ran("undo") != 1 {
		t.Errorf("the revert ran %d times, want once", x.ran("undo"))
	}
}

func TestExecMayStillRunCancel(t *testing.T) {
	x := newExecFake(t, nil)
	x.on = func(cmd string, _ int) dockerfake.Result {
		if cmd == "run" {
			return hangs
		}
		return dockerfake.Result{}
	}
	a := dockPart("a", action.Reversible, "exec run")
	a.Timeout = action.Duration(time.Minute)
	x.add(a)
	r := x.started("act")
	eventually(t, "the command runs", func() bool { return x.ran("run") == 1 })
	if err := x.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
		t.Fatal(err)
	}
	x.wantKept(x.wait(r.ID), store.StateReverted, testTarget)
}

// Every script of a part counts, also when a later attempt or step passes.
func TestExecMayStillRunEveryStep(t *testing.T) {
	for _, tc := range []struct {
		name, cmd, state string
		edit             func(p *action.Part)
	}{
		{"precheck", "pre", store.StateSucceeded, func(p *action.Part) { p.Precheck = "exec pre" }},
		{"backup", "save", store.StateReverted, func(p *action.Part) {
			p.Category, p.Revert = action.Irreversible, nil
			p.Backup = &action.Step{Run: "exec save", Timeout: action.Duration(400 * time.Millisecond), Test: script("running web")}
		}},
		{"code", "run", store.StateReverted, func(*action.Part) {}},
		{"test passes the second time", "check", store.StateSucceeded, func(p *action.Part) {
			p.Test = script("exec check")
			p.Test.Retries = 3
		}},
		{"revert", "undo", store.StateHalted, func(p *action.Part) { p.Code = "exec dbrun"; p.Targets = append(p.Targets, otherTarget) }},
		{"revert test passes the second time", "check", store.StateReverted, func(p *action.Part) {
			p.Code, p.Targets = "exec dbrun", append(p.Targets, otherTarget)
			p.Revert.Test = script("exec check")
			p.Revert.Test.Retries = 3
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newExecFake(t, nil)
			x.on = func(cmd string, n int) dockerfake.Result {
				switch {
				case cmd == tc.cmd && n == 1 && cmd == "check":
					// A timeout would use up the time for the second attempt.
					return x.cut()
				case cmd == tc.cmd && n == 1:
					return hangs
				case cmd == "dbrun":
					return dockerfake.Result{Exit: 3}
				}
				return dockerfake.Result{}
			}
			a := dockPart("a", action.Reversible, "exec run")
			tc.edit(&a)
			x.add(a)
			r := x.request("act", nil)
			if err := x.approve(r.ID, ApprovalInput{DoubleConfirm: true, BackupEnabled: a.Backup != nil}); err != nil {
				t.Fatal(err)
			}
			r = x.wait(r.ID)
			locks := slices.Sorted(slices.Values(a.Targets))
			x.wantKept(r, tc.state, locks...)
		})
	}
}

// Nothing is kept when the end of the command is known or it never started.
func TestExecMayStillRunNotKept(t *testing.T) {
	for name, set := range map[string]func(x *execFake){
		"exit code": func(x *execFake) {
			x.on = func(cmd string, _ int) dockerfake.Result {
				if cmd == "run" {
					return dockerfake.Result{Exit: 3}
				}
				return dockerfake.Result{}
			}
		},
		"start refused": func(x *execFake) { x.docker.StartStatus = 409 },
	} {
		t.Run(name, func(t *testing.T) {
			x := newExecFake(t, nil)
			set(x)
			p := dockPart("a", action.Safe, "exec run")
			x.add(p)
			r := x.finishedRun("act")
			x.wantEnd(r, store.StateReverted)
			if strings.Contains(r.Message, locksKept) || slices.Contains(x.auditEvents(r.ID), execEvent) {
				t.Errorf("message %q, audit %v", r.Message, x.auditEvents(r.ID))
			}
		})
	}
}

// The remaining revert takes over the locks of the halted run. It may run, but
// however it ends, the kept lock stays.
func TestExecMayStillRunRemainingRevert(t *testing.T) {
	// halted ends with a lock that is kept, or free when free is set, and a
	// part that is left to revert.
	halted := func(t *testing.T, free bool) (*execFake, *store.Run) {
		t.Helper()
		x := newExecFake(t, nil)
		x.on = func(cmd string, n int) dockerfake.Result {
			switch {
			case cmd == "run" && !free:
				return hangs
			case cmd == "run", cmd == "undo" && n == 1:
				return dockerfake.Result{Exit: 3}
			}
			return dockerfake.Result{}
		}
		x.add(dockPart("a", action.Reversible, "exec run"))
		r := x.finishedRun("act")
		if free {
			x.wantEnd(r, store.StateHalted)
		} else {
			x.wantKept(r, store.StateHalted, testTarget)
		}
		return x, r
	}
	t.Run("kept lock survives success", func(t *testing.T) {
		x, r := halted(t, false)
		if err := x.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		r = x.waitFinal(r.ID)
		x.wantEnd(r, store.StateReverted, testTarget)
		if !strings.Contains(r.Message, locksKept) {
			t.Errorf("message %q does not say that locks are kept", r.Message)
		}
	})
	t.Run("kept lock survives a cancel before the start", func(t *testing.T) {
		x, r := halted(t, false)
		defer fillSlots(x.e)()
		if err := x.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		if err := x.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		x.wantKept(x.waitFinal(r.ID), store.StateHalted, testTarget)
	})
	t.Run("timeout in the remaining revert", func(t *testing.T) {
		x, r := halted(t, true)
		x.mu.Lock()
		x.on = func(string, int) dockerfake.Result { return hangs }
		x.mu.Unlock()
		if err := x.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		x.wantKept(x.waitFinal(r.ID), store.StateHalted, testTarget)
	})
	t.Run("mark fails in the remaining revert", func(t *testing.T) {
		x, r := halted(t, true)
		x.mu.Lock()
		x.on = func(string, int) dockerfake.Result { return hangs }
		x.mu.Unlock()
		x.failMarkOnce(t)
		if err := x.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		x.wantKept(x.waitFinal(r.ID), store.StateHalted, testTarget)
	})
}

// failMarkOnce makes the store refuse to mark a lock until that has failed.
func (x *execFake) failMarkOnce(t *testing.T) {
	t.Helper()
	drop := injectFailure(t, x.env, "fail_mark", "BEFORE UPDATE OF kept ON locks")
	var once sync.Once
	x.log.setHook(func(_ slog.Level, msg string) {
		if strings.Contains(msg, "mark locks as kept failed") {
			once.Do(drop)
		}
	})
}

// The mark is in the database: it is still there after approk restarted itself
// in a later part of the run.
func TestExecMayStillRunRestart(t *testing.T) {
	for _, tc := range []struct {
		name              string
		markFails, killed bool
	}{{"marked at once", false, false}, {"marked when approk stops", true, false}, {"approk is killed", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			x := newExecFake(t, nil)
			x.on = func(cmd string, n int) dockerfake.Result {
				if cmd == "check" && n == 1 {
					return x.cut()
				}
				return dockerfake.Result{}
			}
			a := dockPart("a", action.Reversible, "exec run")
			a.Test = script("exec check")
			a.Test.Retries = 3
			r := part("r", action.Reversible, "restart")
			r.RestartsApprok, r.Targets = true, []string{fileTarget}
			x.add(a, r)
			if tc.markFails {
				x.failMarkOnce(t)
			}
			var run *store.Run
			if tc.killed {
				run = x.started("act")
				x.waitPart(run.ID, "r", PartAwaitingRestart)
				x.e.stop()
			} else {
				run = x.startedRestarting("act")
				if s := x.state(run.ID); s != store.StateRestarting {
					t.Fatalf("run is %q, want restarting", s)
				}
			}
			x.reopen()
			got := x.waitFinal(run.ID)
			x.wantEnd(got, store.StateSucceeded, testTarget)
			if !strings.Contains(got.Message, locksKept) {
				t.Errorf("message %q does not say that locks are kept", got.Message)
			}
		})
	}
}

// An exec that restarts approk itself is cut off by that restart. The test
// after the restart decides, and nothing is kept.
func TestExecMayStillRunDetached(t *testing.T) {
	x := newExecFake(t, nil)
	x.on = func(cmd string, _ int) dockerfake.Result {
		if cmd == "run" {
			return hangs
		}
		return dockerfake.Result{}
	}
	p := dockPart("r", action.Reversible, "exec run")
	p.RestartsApprok, p.Timeout = true, action.Duration(time.Minute)
	x.add(p)
	r := x.started("act")
	eventually(t, "the command runs", func() bool { return x.ran("run") == 1 })
	e := x.e
	time.AfterFunc(200*time.Millisecond, x.docker.CloseClientConnections)
	e.Shutdown(5 * time.Second)
	if s := x.state(r.ID); s != store.StateRestarting {
		t.Fatalf("run is %q, want restarting", s)
	}
	x.reopen()
	got := x.waitFinal(r.ID)
	x.wantEnd(got, store.StateSucceeded)
	if slices.Contains(x.auditEvents(r.ID), execEvent) {
		t.Errorf("audit %v", x.auditEvents(r.ID))
	}
}

// No failure of the store releases a lock that has to be kept.
func TestExecMayStillRunStoreError(t *testing.T) {
	// setup is an action that succeeds, with the target of a kept.
	setup := func(t *testing.T) *execFake {
		t.Helper()
		x := newExecFake(t, nil)
		x.on = func(cmd string, _ int) dockerfake.Result {
			if cmd == "pre" {
				return hangs
			}
			return dockerfake.Result{}
		}
		a := dockPart("a", action.Safe, "exec run")
		a.Precheck = "exec pre"
		b := part("b", action.Safe, "exit 0")
		b.Targets = []string{fileTarget}
		x.add(a, b)
		return x
	}
	// marked lists the targets whose lock has the mark in the database.
	marked := func(t *testing.T, x *execFake, id string) []string {
		t.Helper()
		if err := x.st.Unlock(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		return x.locks(id)
	}
	t.Run("mark fails once", func(t *testing.T) {
		x := setup(t)
		x.failMarkOnce(t)
		r := x.finishedRun("act")
		x.wantKept(r, store.StateSucceeded, testTarget)
		if got := marked(t, x, r.ID); !slices.Equal(got, []string{testTarget}) {
			t.Errorf("marked locks %v", got)
		}
		if len(x.log.find("ERROR mark locks as kept failed", "run="+r.ID)) != 1 {
			t.Errorf("the failure is not in the log")
		}
	})
	t.Run("mark always fails", func(t *testing.T) {
		x := setup(t)
		injectFailure(t, x.env, "fail_mark", "BEFORE UPDATE OF kept ON locks")
		r := x.finishedRun("act")
		x.wantKept(r, store.StateSucceeded, testTarget, fileTarget) // nothing could be released
		if !slices.Contains(x.auditEvents(r.ID), "locks_release_failed") {
			t.Errorf("audit %v", x.auditEvents(r.ID))
		}
	})
	t.Run("end fails once", func(t *testing.T) {
		x := setup(t)
		drop := injectFailure(t, x.env, "fail_state", "BEFORE UPDATE OF state ON runs WHEN NEW.state = 'succeeded'")
		var once sync.Once
		x.log.setHook(func(_ slog.Level, msg string) {
			if strings.Contains(msg, "store final state") {
				once.Do(drop)
			}
		})
		x.wantKept(x.finishedRun("act"), store.StateSucceeded, testTarget)
	})
	t.Run("mark fails until the state alone is stored", func(t *testing.T) {
		x := setup(t)
		x.failMarkOnce(t)
		injectFailure(t, x.env, "fail_unlock", "BEFORE DELETE ON locks")
		r := x.finishedRun("act")
		x.wantKept(r, store.StateSucceeded, testTarget, fileTarget)
		if _, err := openSide(t, x.env).Exec(`DROP TRIGGER fail_unlock`); err != nil {
			t.Fatal(err)
		}
		if got := marked(t, x, r.ID); !slices.Equal(got, []string{testTarget}) {
			t.Errorf("marked locks %v", got)
		}
	})
	// Someone else ended the run: the rest of its locks is released, no more.
	t.Run("run ended already", func(t *testing.T) {
		x := setup(t)
		r := x.finishedRun("act")
		all := []string{testTarget, otherTarget, fileTarget}
		if holder, err := x.st.TryLock(t.Context(), r.ID, all); holder != "" || err != nil {
			t.Fatal(holder, err)
		}
		ok, err := x.e.storeEnd(t.Context(), r, []string{store.StateRunning}, store.StateReverted, "", otherTarget)
		if ok || err != nil {
			t.Fatalf("storeEnd() = %v, %v", ok, err)
		}
		if got := x.locks(r.ID); !slices.Equal(got, []string{otherTarget, testTarget}) {
			t.Errorf("locks %v", got)
		}
	})
}

// A run that follows on the target waits until a person releases the lock.
func TestExecMayStillRunRelease(t *testing.T) {
	x := newExecFake(t, longLockWait)
	x.on = func(cmd string, n int) dockerfake.Result {
		if cmd == "run" && n == 1 {
			return hangs
		}
		return dockerfake.Result{}
	}
	x.add(dockPart("a", action.Reversible, "exec run"))
	r := x.finishedRun("act")
	x.wantKept(r, store.StateReverted, testTarget)
	next := x.started("act")
	x.waitPrepared(next)
	time.Sleep(200 * time.Millisecond) // several attempts to take the lock
	if s := x.state(next.ID); s != store.StateQueued || x.ran("run") != 1 {
		t.Fatalf("the next run is %q, the command ran %d times", s, x.ran("run"))
	}
	if _, err := x.e.ReleaseLocks(t.Context(), r.ID, viewer); !errors.Is(err, ErrForbidden) {
		t.Errorf("release by a viewer: %v", err)
	}
	released, err := x.e.ReleaseLocks(t.Context(), r.ID, approver)
	if err != nil || !slices.Equal(released, []string{testTarget}) {
		t.Fatalf("released %v, %v", released, err)
	}
	x.wantEnd(x.waitFinal(next.ID), store.StateSucceeded)
}
