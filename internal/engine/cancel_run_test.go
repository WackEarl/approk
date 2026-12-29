package engine

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
)

const testTarget = "container:web"

// eventually polls cond for up to five seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// waitActive waits until work is registered under the ID of the run.
func (en *env) waitActive(runID string) {
	en.t.Helper()
	eventually(en.t, "run "+runID+" is active", func() bool {
		en.e.mu.Lock()
		defer en.e.mu.Unlock()
		_, ok := en.e.active[runID]
		return ok
	})
}

// fillSlots takes every slot, so that runs wait. The returned function frees
// them again.
func fillSlots(e *Engine) func() {
	for range cap(e.sem) {
		e.sem <- struct{}{}
	}
	return sync.OnceFunc(func() {
		for range cap(e.sem) {
			<-e.sem
		}
	})
}

// reopenFull is reopen, but every slot of the new engine is taken before it
// starts: the runs it takes up wait for a slot.
func (en *env) reopenFull() func() {
	en.t.Helper()
	if err := en.st.Close(); err != nil {
		en.t.Fatal(err)
	}
	st, err := store.Open(context.Background(), filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		en.t.Fatal(err)
	}
	log := en.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	en.st = st
	en.e = New(en.cfg, st, map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake}, nil, secretbox.New("test-key"), log)
	en.e.LockPoll, en.e.SweepInterval, en.e.ReloadPoll = 20*time.Millisecond, time.Hour, time.Hour
	free := fillSlots(en.e)
	if err := en.e.Start(context.Background()); err != nil {
		en.t.Fatal(err)
	}
	en.opened = append(en.opened, openedEngine{e: en.e, st: st})
	en.t.Cleanup(en.stopOpened)
	return free
}

// forceState changes the state of a run behind the back of the engine.
func (en *env) forceState(runID, state string) {
	en.t.Helper()
	if _, err := openSide(en.t, en).Exec(`UPDATE runs SET state = ? WHERE id = ?`, state, runID); err != nil {
		en.t.Fatal(err)
	}
}

func (en *env) state(runID string) string {
	en.t.Helper()
	r, err := en.st.GetRun(context.Background(), runID)
	if err != nil {
		en.t.Fatal(err)
	}
	return r.State
}

// archivedState is the state in the run.json of the archive.
func (en *env) archivedState(runID string) string {
	en.t.Helper()
	r, err := en.st.GetRun(context.Background(), runID)
	if err != nil {
		en.t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(r.ArchivePath, "run.json"))
	if err != nil {
		return "unreadable: " + err.Error()
	}
	var x struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return "unreadable: " + err.Error()
	}
	return x.State
}

func (en *env) locks(runID string) []string {
	en.t.Helper()
	l, err := en.st.LocksOf(context.Background(), runID)
	if err != nil {
		en.t.Fatal(err)
	}
	return l
}

// finished counts the run_finished events of a run.
func (r *recorder) finished(runID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return countCalls(r.evs, EventRunFinished+"@"+runID)
}

func (l *logRecorder) setHook(hook func(slog.Level, string)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hook = hook
}

func wantConflict(t *testing.T, err error, msg string) {
	t.Helper()
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), msg) {
		t.Errorf("Cancel() = %v, want a conflict that says %q", err, msg)
	}
}

func anyRevert(calls []string) bool {
	return slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "revert") })
}

func longLockWait(c *config.Config) { c.Locks.WaitTimeout = action.Duration(time.Minute) }

func lockedRestartingAction() action.Action {
	a := restartingAction()
	for i := range a.Parts {
		a.Parts[i].Targets = []string{testTarget}
	}
	return a
}

// lockedHaltingAction is addHaltingAction with a lock.
func (en *env) lockedHaltingAction(revert string) {
	a := part("a", action.Reversible, "exit 0")
	a.Targets = []string{testTarget}
	a.Revert.Run = revert
	en.addAction(action.Action{ID: "halts", Title: "t", Parts: []action.Part{
		a, part("c", action.Irreversible, "exit 0"), part("d", action.Safe, "exit 1"),
	}})
}

// startPlannedRevert starts the remaining revert of a halted run.
func (en *env) startPlannedRevert(runID string) error {
	en.t.Helper()
	r, err := en.st.GetRun(context.Background(), runID)
	if err != nil {
		en.t.Fatal(err)
	}
	return en.startRevert(runID, en.e.RemainingRevert(r).Plan)
}

// holdTarget lets another run hold the target. The returned function frees it.
func (en *env) holdTarget() func() {
	en.t.Helper()
	if holder, err := en.st.TryLock(context.Background(), "other", []string{testTarget}); holder != "" || err != nil {
		en.t.Fatal(holder, err)
	}
	return func() {
		if err := en.st.Unlock(context.Background(), "other"); err != nil {
			en.t.Error(err)
		}
	}
}

// A run that waits in restarting can be cancelled: it ends as interrupted and
// keeps its locks, because something may still run on the target.
func TestCancelRestarting(t *testing.T) {
	checkEnd := func(t *testing.T, en *env, rec *recorder, id string) {
		t.Helper()
		got := en.waitFinal(id)
		if got.State != store.StateInterrupted || !strings.Contains(got.Message, "cancelled by user:alice") {
			t.Fatalf("cancelled run is %q (%s), want interrupted with the one who cancelled", got.State, got.Message)
		}
		if l := en.locks(id); !slices.Equal(l, []string{testTarget}) {
			t.Errorf("locks after the cancel = %v, want them kept", l)
		}
		if s := en.archivedState(id); s != store.StateInterrupted {
			t.Errorf("run.json says %q, want interrupted", s)
		}
		if n := rec.finished(id); n != 1 {
			t.Errorf("%d run_finished events, want 1", n)
		}
		ev := en.auditEvents(id)
		if countCalls(ev, "run_finished") != 1 || countCalls(ev, "cancel") != 1 {
			t.Errorf("audit %v, want one cancel and one run_finished", ev)
		}
		if released, err := en.e.ReleaseLocks(t.Context(), id, approver); err != nil || !slices.Equal(released, []string{testTarget}) {
			t.Errorf("ReleaseLocks() = %v, %v", released, err)
		}
		en.e.Shutdown(5 * time.Second)
		en.reopen()
		en.e.Wait()
		if s := en.state(id); s != store.StateInterrupted {
			t.Errorf("after the next start the run is %q", s)
		}
		if calls := en.fake.Calls(); slices.Contains(calls, "r.test") || slices.Contains(calls, "c.run") || anyRevert(calls) {
			t.Errorf("the cancelled run went on: %v", calls)
		}
	}
	// idle leaves a restarting run that no goroutine waits for.
	idle := func(t *testing.T, en *env) string {
		t.Helper()
		en.addAction(lockedRestartingAction())
		r := en.startedRestarting("selfrestart")
		en.forceState(r.ID, store.StateHalted)
		en.reopen()
		en.forceState(r.ID, store.StateRestarting)
		return r.ID
	}

	t.Run("waits for a slot", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(lockedRestartingAction())
		r := en.startedRestarting("selfrestart")
		defer en.reopenFull()()
		rec := &recorder{}
		en.e.OnEvent(rec.add)
		en.waitActive(r.ID)
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		checkEnd(t, en, rec, r.ID)
	})
	t.Run("nothing is active", func(t *testing.T) {
		en := newEnv(t, nil)
		id := idle(t, en)
		rec := &recorder{}
		en.e.OnEvent(rec.add)
		if err := en.e.Cancel(t.Context(), id, "user:alice"); err != nil {
			t.Fatal(err)
		}
		checkEnd(t, en, rec, id)
	})
	t.Run("store error", func(t *testing.T) {
		en := newEnv(t, nil)
		id := idle(t, en)
		rec := &recorder{}
		en.e.OnEvent(rec.add)
		en.e.UnlockPauses = []time.Duration{time.Millisecond}
		drop := injectFailure(t, en, "fail_state", "BEFORE UPDATE OF state ON runs WHEN NEW.state = 'interrupted'")
		err := en.e.Cancel(t.Context(), id, "user:alice")
		if err == nil || errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "injected") {
			t.Fatalf("Cancel() = %v, want the error of the store", err)
		}
		if ev := en.auditEvents(id); slices.Contains(ev, "cancel") || slices.Contains(ev, "run_finished") {
			t.Errorf("audit after the failed cancel: %v", ev)
		}
		if s := en.state(id); s != store.StateRestarting {
			t.Errorf("state after the failed cancel is %q", s)
		}
		drop()
		if err := en.e.Cancel(t.Context(), id, "user:alice"); err != nil {
			t.Fatal(err)
		}
		checkEnd(t, en, rec, id)
	})
}

// A revert that runs is not cancelled, and Cancel says so. A remaining revert
// that still waits can be cancelled.
func TestCancelReverting(t *testing.T) {
	const refused = "the revert runs to its end and cannot be cancelled"
	t.Run("revert after a failure", func(t *testing.T) {
		en := newEnv(t, nil)
		a := part("a", action.Reversible, "exit 0")
		a.Test = script("exit 1")
		a.Revert.Run = "sleep 100ms"
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a}})
		r := en.request("act", nil)
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the revert runs", func() bool { return slices.Contains(en.fake.Calls(), "a.revert") })
		if en.e.RevertWaits(r.ID) {
			t.Error("RevertWaits is true for a revert that runs")
		}
		wantConflict(t, en.e.Cancel(t.Context(), r.ID, "user:alice"), refused)
		if got := en.wait(r.ID); got.State != store.StateReverted || !slices.Contains(en.fake.Calls(), "a.revert-test") {
			t.Errorf("run is %q (%s), calls %v; want the revert to end", got.State, got.Message, en.fake.Calls())
		}
		if ev := en.auditEvents(r.ID); slices.Contains(ev, "cancel") {
			t.Errorf("a refused cancel is in the audit log: %v", ev)
		}
	})
	t.Run("remaining revert runs", func(t *testing.T) {
		en := newEnv(t, nil)
		en.lockedHaltingAction("sleep 100ms")
		r := en.finishedRun("halts")
		if err := en.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the revert runs", func() bool { return slices.Contains(en.fake.Calls(), "a.revert") })
		if en.e.RevertWaits(r.ID) {
			t.Error("RevertWaits is true for a revert that runs")
		}
		wantConflict(t, en.e.Cancel(t.Context(), r.ID, "user:alice"), refused)
		if got := en.wait(r.ID); got.State != store.StateHaltedReverted {
			t.Errorf("run is %q (%s), want the revert to end", got.State, got.Message)
		}
		if ev := en.auditEvents(r.ID); slices.Contains(ev, "cancel") {
			t.Errorf("a refused cancel is in the audit log: %v", ev)
		}
	})
	checkNotStarted := func(t *testing.T, en *env, id string) {
		t.Helper()
		got := en.waitFinal(id)
		if got.State != store.StateHalted || !strings.Contains(got.Message, "cancelled by user:alice") {
			t.Errorf("run is %q (%s), want halted with the one who cancelled", got.State, got.Message)
		}
		if calls := en.fake.Calls(); anyRevert(calls) {
			t.Errorf("a revert ran after the cancel: %v", calls)
		}
		if l := en.locks(id); len(l) != 0 {
			t.Errorf("locks = %v, want none", l)
		}
	}
	t.Run("remaining revert waits for a slot", func(t *testing.T) {
		en := newEnv(t, nil)
		en.lockedHaltingAction("exit 0")
		r := en.finishedRun("halts")
		defer fillSlots(en.e)()
		if err := en.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		en.waitActive(r.ID)
		if !en.e.RevertWaits(r.ID) {
			t.Error("RevertWaits is false for a revert that waits for a slot")
		}
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		checkNotStarted(t, en, r.ID)
		if en.wait(r.ID); en.e.RevertWaits(r.ID) {
			t.Error("RevertWaits is true without active work")
		}
	})
	t.Run("remaining revert waits for a lock", func(t *testing.T) {
		en := newEnv(t, longLockWait)
		en.lockedHaltingAction("exit 0")
		r := en.finishedRun("halts")
		defer en.holdTarget()()
		if err := en.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		en.waitActive(r.ID)
		time.Sleep(30 * time.Millisecond)
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		checkNotStarted(t, en, r.ID)
	})
	// Either the cancel is refused and the revert ran, or it is accepted and
	// no script ran. Nothing in between.
	t.Run("at the moment the revert begins", func(t *testing.T) {
		en := newEnv(t, nil)
		en.lockedHaltingAction("exit 0")
		r := en.finishedRun("halts")
		for i := range 8 {
			if err := en.startPlannedRevert(r.ID); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Duration(i) * 400 * time.Microsecond)
			err := en.e.Cancel(t.Context(), r.ID, "user:alice")
			got := en.waitFinal(r.ID)
			ran := anyRevert(en.fake.Calls())
			switch {
			case err == nil && (ran || got.State != store.StateHalted):
				t.Fatalf("the cancel was accepted, but the run is %q (%s), revert ran: %v", got.State, got.Message, ran)
			case err != nil && (!errors.Is(err, ErrConflict) || !ran || got.State != store.StateHaltedReverted):
				t.Fatalf("Cancel() = %v, the run is %q (%s), revert ran: %v", err, got.State, got.Message, ran)
			}
			if ran {
				return
			}
		}
	})
}

// Whoever ends the run writes run.json and sends run_finished, once.
func TestCancelArchiveAndEvent(t *testing.T) {
	check := func(t *testing.T, en *env, rec *recorder, id, state string) {
		t.Helper()
		if got := en.waitFinal(id); got.State != state {
			t.Errorf("run is %q (%s), want %q", got.State, got.Message, state)
		}
		if s := en.archivedState(id); s != state {
			t.Errorf("run.json says %q, want %q", s, state)
		}
		if n := rec.finished(id); n != 1 {
			t.Errorf("%d run_finished events, want 1", n)
		}
		if ev := en.auditEvents(id); countCalls(ev, "cancel") != 1 {
			t.Errorf("audit %v, want one cancel", ev)
		}
	}
	setup := func(t *testing.T) (*env, *recorder) {
		t.Helper()
		en, rec := newEnv(t, nil), &recorder{}
		en.e.OnEvent(rec.add)
		return en, rec
	}
	t.Run("pending approval", func(t *testing.T) {
		en, rec := setup(t)
		lockedAction(en)
		r := en.request("act", nil)
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		check(t, en, rec, r.ID, store.StateCancelled)
	})
	t.Run("dry run", func(t *testing.T) {
		en, rec := setup(t)
		id := startSleepingDryRun(t, en)
		if err := en.e.Cancel(t.Context(), id, "user:alice"); err != nil {
			t.Fatal(err)
		}
		check(t, en, rec, id, store.StateCancelled)
	})
	t.Run("queued, nothing is active", func(t *testing.T) {
		en, rec := setup(t)
		lockedAction(en)
		r := en.request("act", nil)
		en.forceState(r.ID, store.StateQueued)
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		check(t, en, rec, r.ID, store.StateCancelled)
	})
	// The run ends while Cancel is still writing its audit entry.
	t.Run("queued, ends at the same time", func(t *testing.T) {
		en, log := newLoggedEnv(t)
		rec := &recorder{}
		en.e.OnEvent(rec.add)
		lockedAction(en)
		defer fillSlots(en.e)()
		r := en.request("act", nil)
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		en.waitActive(r.ID)
		drop := injectFailure(t, en, "fail_audit", "BEFORE INSERT ON audit WHEN NEW.event = 'cancel'")
		log.setHook(func(_ slog.Level, msg string) {
			if strings.Contains(msg, "audit write failed") {
				en.e.Wait()
			}
		})
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		drop()
		if len(log.find("audit write failed")) != 1 {
			t.Fatal("setup: the audit entry of the cancel was not held back")
		}
		got := en.waitFinal(r.ID)
		if got.State != store.StateCancelled || !strings.Contains(got.Message, "cancelled by user:alice") {
			t.Errorf("run is %q (%s), want cancelled with the one who cancelled", got.State, got.Message)
		}
		if s := en.archivedState(r.ID); s != store.StateCancelled {
			t.Errorf("run.json says %q", s)
		}
		if n := rec.finished(r.ID); n != 1 {
			t.Errorf("%d run_finished events, want 1", n)
		}
	})
	t.Run("running, races with the end", func(t *testing.T) {
		en, rec := setup(t)
		lockedAction(en)
		for i := range 5 {
			r := en.request("act", nil)
			if err := en.approve(r.ID, ApprovalInput{}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Duration(i) * time.Millisecond)
			err := en.e.Cancel(t.Context(), r.ID, "user:alice")
			if err != nil && !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
			got := en.waitFinal(r.ID)
			if s := en.archivedState(r.ID); s != got.State {
				t.Errorf("run.json says %q, the run is %q", s, got.State)
			}
			if n := rec.finished(r.ID); n != 1 {
				t.Errorf("%d run_finished events, want 1", n)
			}
			if l := en.locks(r.ID); len(l) != 0 {
				t.Errorf("locks = %v", l)
			}
		}
	})
}

// A run that is being finished cannot be cancelled any more.
func TestCancelWhileFinishing(t *testing.T) {
	en, log := newLoggedEnv(t)
	lockedAction(en)
	drop := injectFailure(t, en, "fail_state", "BEFORE UPDATE OF state ON runs WHEN NEW.state = 'succeeded'")
	finishing, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	log.setHook(func(_ slog.Level, msg string) {
		if strings.Contains(msg, "store final state") {
			once.Do(func() { close(finishing); <-goOn })
		}
	})
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finishing:
	case <-time.After(5 * time.Second):
		t.Fatal("the failed write of the final state was not logged")
	}
	err := en.e.Cancel(t.Context(), r.ID, "user:alice")
	drop()
	close(goOn)
	wantConflict(t, err, "the run is already finishing")
	if got := en.waitFinal(r.ID); got.State != store.StateSucceeded {
		t.Errorf("run is %q (%s)", got.State, got.Message)
	}
	if ev := en.auditEvents(r.ID); slices.Contains(ev, "cancel") {
		t.Errorf("a refused cancel is in the audit log: %v", ev)
	}
}

// A cancel that was accepted is carried out even when approk is stopped right
// after it, and a cancel after the stop is refused.
func TestCancelBeforeShutdown(t *testing.T) {
	// Every start leaves a run that waits, and names its end after a cancel.
	type waiting struct{ id, end string }
	run := func(t *testing.T, en *env) string {
		t.Helper()
		lockedTarget := part("a", action.Safe, "exit 0")
		lockedTarget.Targets = []string{testTarget}
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{lockedTarget}})
		r := en.request("act", nil)
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	cases := []struct {
		name  string
		start func(t *testing.T, en *env) waiting
	}{
		{"run waits for a slot", func(t *testing.T, en *env) waiting {
			t.Helper()
			fillSlots(en.e)
			return waiting{run(t, en), store.StateCancelled}
		}},
		{"run waits for a lock", func(t *testing.T, en *env) waiting {
			t.Helper()
			en.holdTarget()
			return waiting{run(t, en), store.StateCancelled}
		}},
		{"remaining revert waits for a slot", func(t *testing.T, en *env) waiting {
			t.Helper()
			en.lockedHaltingAction("exit 0")
			r := en.finishedRun("halts")
			fillSlots(en.e)
			if err := en.startPlannedRevert(r.ID); err != nil {
				t.Fatal(err)
			}
			return waiting{r.ID, store.StateHalted}
		}},
		{"remaining revert waits for a lock", func(t *testing.T, en *env) waiting {
			t.Helper()
			en.lockedHaltingAction("exit 0")
			r := en.finishedRun("halts")
			en.holdTarget()
			if err := en.startPlannedRevert(r.ID); err != nil {
				t.Fatal(err)
			}
			return waiting{r.ID, store.StateHalted}
		}},
		{"restarting run waits for a slot", func(t *testing.T, en *env) waiting {
			t.Helper()
			en.addAction(lockedRestartingAction())
			r := en.startedRestarting("selfrestart")
			en.reopenFull()
			return waiting{r.ID, store.StateInterrupted}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			en := newEnv(t, longLockWait)
			w := c.start(t, en)
			en.waitActive(w.id)
			time.Sleep(5 * time.Millisecond)
			if err := en.e.Cancel(t.Context(), w.id, "user:alice"); err != nil {
				t.Fatal(err)
			}
			en.e.Shutdown(5 * time.Second)
			if s := en.state(w.id); s != w.end {
				t.Fatalf("after the cancel and the stop the run is %q, want %q", s, w.end)
			}
			calls := len(en.fake.Calls())
			_ = en.st.Unlock(t.Context(), "other")
			en.reopen()
			en.e.Wait()
			if s := en.state(w.id); s != w.end || len(en.fake.Calls()) != calls {
				t.Errorf("after the next start the run is %q, calls %v", s, en.fake.Calls()[calls:])
			}
		})
	}
	// Both the cancel and the stop are there when the wait looks, and a slot
	// is free: select may pick any of them, the cancel has to win.
	t.Run("cancel, stop and slot at once", func(t *testing.T) {
		en := newEnv(t, longLockWait)
		ctx, cancel := context.WithCancelCause(context.Background())
		w := &activeWork{runID: "r", cancel: cancel}
		if err := en.e.register(w); err != nil {
			t.Fatal(err)
		}
		if ok, err := en.e.requestCancel("r", "user:alice"); !ok || err != nil {
			t.Fatalf("requestCancel() = %v, %v", ok, err)
		}
		en.e.Shutdown(time.Second)
		sl := &slot{e: en.e, notAfter: time.Now().Add(-time.Second)}
		for range 50 {
			if err := sl.take(ctx); sl.held || err == nil || err.Error() != "cancelled by user:alice" {
				t.Fatalf("take() = slot %v, %v; want the cancel", sl.held, err)
			}
		}
		if len(en.e.sem) != 0 {
			t.Errorf("%d slots are still taken", len(en.e.sem))
		}
		if state, msg, quit := en.e.lockAll(ctx, sl, "r", []string{testTarget}); state != store.StateCancelled || quit || !strings.Contains(msg, "user:alice") {
			t.Errorf("lockAll() = %q, %q, %v; want the cancel", state, msg, quit)
		}
		if err := en.e.beginRevert(ctx, w); err == nil || errors.Is(err, ErrShutdown) {
			t.Errorf("beginRevert() = %v, want the cancel", err)
		}
	})
	// A remaining revert is not started while approk stops: the run stays
	// halted and the button comes back after the start.
	t.Run("remaining revert after the stop", func(t *testing.T) {
		en := newEnv(t, nil)
		en.lockedHaltingAction("exit 0")
		r := en.finishedRun("halts")
		en.e.Shutdown(5 * time.Second)
		if err := en.startPlannedRevert(r.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "approk is shutting down") {
			t.Errorf("StartRemainingRevert() = %v, want a conflict", err)
		}
		if s := en.state(r.ID); s != store.StateHalted {
			t.Errorf("run is %q, want it still halted", s)
		}
		w := &activeWork{runID: r.ID}
		if err := en.e.beginRevert(t.Context(), w); !errors.Is(err, ErrShutdown) || w.phase != phaseCancellable {
			t.Errorf("beginRevert() = %v, phase %v; want ErrShutdown and no revert", err, w.phase)
		}
	})
	t.Run("cancel after the stop", func(t *testing.T) {
		en := newEnv(t, longLockWait)
		en.holdTarget()
		id := run(t, en)
		en.waitActive(id)
		en.e.Shutdown(5 * time.Second)
		wantConflict(t, en.e.Cancel(t.Context(), id, "user:alice"), "approk is shutting down")
		if ev := en.auditEvents(id); slices.Contains(ev, "cancel") || en.state(id) != store.StateQueued {
			t.Errorf("state %q, audit %v; want the run untouched", en.state(id), ev)
		}
	})
}

// Work that ends after its successor has started must not take the entry of
// the successor with it: Cancel and Shutdown would not reach it any more.
func TestActiveEntryOwner(t *testing.T) {
	t.Run("run, then remaining revert", func(t *testing.T) {
		en := newEnv(t, longLockWait)
		en.lockedHaltingAction("exit 0")
		ended, goOn := make(chan struct{}), make(chan struct{})
		var once sync.Once
		en.e.OnEvent(func(ev Event) {
			if ev.Name == EventRunFinished {
				once.Do(func() { close(ended); <-goOn })
			}
		})
		r := en.request("halts", nil)
		if err := en.approve(r.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
			t.Fatal(err)
		}
		<-ended // the run is halted, but its goroutine has not returned
		defer en.holdTarget()()
		if err := en.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the revert has a slot", func() bool { return len(en.e.sem) == 2 })
		close(goOn)
		eventually(t, "the run has returned", func() bool { return len(en.e.sem) == 1 })
		time.Sleep(20 * time.Millisecond)
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatalf("Cancel() of the waiting revert: %v", err)
		}
		if got := en.waitFinal(r.ID); got.State != store.StateHalted || anyRevert(en.fake.Calls()) {
			t.Errorf("run is %q (%s), calls %v", got.State, got.Message, en.fake.Calls())
		}
	})
	// Of several starts one wins; the ones that lose leave its entry alone.
	t.Run("remaining revert started several times", func(t *testing.T) {
		en := newEnv(t, longLockWait)
		en.lockedHaltingAction("exit 0")
		r := en.finishedRun("halts")
		plan := en.e.RemainingRevert(r).Plan
		defer en.holdTarget()()
		var wg sync.WaitGroup
		var mu sync.Mutex
		won := 0
		for range 8 {
			wg.Go(func() {
				err := en.startRevert(r.ID, plan)
				if err != nil && !errors.Is(err, ErrConflict) {
					t.Error(err)
				}
				if err == nil {
					mu.Lock()
					won++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if won != 1 {
			t.Fatalf("%d of 8 starts succeeded, want 1", won)
		}
		if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
			t.Fatalf("Cancel() of the waiting revert: %v", err)
		}
		if got := en.waitFinal(r.ID); got.State != store.StateHalted {
			t.Errorf("run is %q (%s)", got.State, got.Message)
		}
	})
	// startAfterDryRun leaves a running run whose dry run returned after the
	// run had started.
	startAfterDryRun := func(t *testing.T) (*env, string) {
		t.Helper()
		en, log := newLoggedEnv(t)
		p := part("a", action.Reversible, "sleep 60s")
		p.Timeout = action.Duration(2 * time.Minute)
		p.DryRun = new(false)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p, dryPart("b", action.Safe, "exit 0")}})
		ended, goOn, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
		injectFailure(t, en, "fail_audit", "BEFORE INSERT ON audit WHEN NEW.event = 'dry_run'")
		log.setHook(func(_ slog.Level, msg string) {
			if strings.Contains(msg, "audit write failed") {
				close(ended)
				<-goOn
				close(returned)
			}
		})
		r := en.request("act", nil)
		if err := en.e.StartDryRun(t.Context(), r.ID, approver); err != nil {
			t.Fatal(err)
		}
		<-ended // the result is stored, but the goroutine has not returned
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the code runs", func() bool { return slices.Contains(en.fake.Calls(), "a.run") })
		close(goOn)
		<-returned
		time.Sleep(20 * time.Millisecond)
		return en, r.ID
	}
	t.Run("dry run, then run: Cancel", func(t *testing.T) {
		en, id := startAfterDryRun(t)
		if err := en.e.Cancel(t.Context(), id, "user:alice"); err != nil {
			t.Fatalf("Cancel() of the run: %v", err)
		}
		if got := en.waitFinal(id); got.State != store.StateReverted {
			t.Errorf("run is %q (%s)", got.State, got.Message)
		}
	})
	t.Run("dry run, then run: Shutdown", func(t *testing.T) {
		en, id := startAfterDryRun(t)
		start := time.Now()
		en.e.Shutdown(3 * time.Second)
		if d := time.Since(start); d > 2*time.Second || en.state(id) != store.StateInterrupted {
			t.Errorf("Shutdown took %v and left the run %q, want it interrupted at once", d, en.state(id))
		}
	})
}

// remainingRevert runs a remaining revert whose state change was made by the
// test instead of StartRemainingRevert.
func (e *Engine) remainingRevert(runID, earlier string) {
	ctx, cancel := context.WithCancelCause(e.detached())
	w := &activeWork{runID: runID, cancel: cancel}
	if err := e.register(w); err != nil {
		cancel(err)
		return
	}
	e.walkBackRemaining(ctx, w, earlier)
}
