package engine

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
	_ "modernc.org/sqlite" // driver, to change a run row behind the store's back
)

// restartingAction is "a" (writes an output), "r" (restarts approk) and "c"
// (reads the output of a). The code of r blocks until approk is shut down.
func restartingAction() action.Action {
	a := part("a", action.Reversible, "out v hello")
	a.Outputs = []string{"v"}
	r := part("r", action.Reversible, "restart")
	r.RestartsApprok = true
	r.Test.Run = "# --- r test ---\nexit 0"
	c := part("c", action.Safe, "readin v")
	c.Inputs = []string{"v"}
	return action.Action{ID: "selfrestart", Title: "t", Parts: []action.Part{a, r, c}}
}

// waitPart waits until part id of the run is in state.
func (en *env) waitPart(runID, id, state string) {
	en.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, _ := en.st.GetRun(context.Background(), runID)
		for _, p := range r.Parts {
			if p.PartID == id && p.State == state {
				return
			}
		}
		if time.Now().After(deadline) {
			en.t.Fatalf("run %s: part %s never reached %s: %v", runID, id, state, partStates(r))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// startedRestarting runs the action up to the point where its restarting part
// is executing, then stops approk. It returns the run.
func (en *env) startedRestarting(id string) *store.Run {
	en.t.Helper()
	r := en.request(id, nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		en.t.Fatal(err)
	}
	en.waitPart(r.ID, "r", PartAwaitingRestart)
	en.e.Shutdown(5 * time.Second)
	return r
}

func (en *env) reopen() {
	en.t.Helper()
	if err := en.st.Close(); err != nil {
		en.t.Fatal(err)
	}
	en.e = nil
	en.open()
}

func countCalls(calls []string, key string) int {
	n := 0
	for _, c := range calls {
		if c == key {
			n++
		}
	}
	return n
}

// A run whose part restarts approk does not end when approk stops: it waits
// in "restarting" with its locks and without a revert, and the next start
// continues it with the test of that part and the parts after it.
func TestRestartingRunResumesAfterRestart(t *testing.T) {
	en := newEnv(t, nil)
	a := restartingAction()
	for i := range a.Parts {
		a.Parts[i].Targets = []string{"container:web"}
	}
	en.addAction(a)
	r := en.startedRestarting("selfrestart")

	got, _ := en.st.GetRun(t.Context(), r.ID)
	if got.State != store.StateRestarting {
		t.Fatalf("run after the stop is %q (%s), want %q; parts %v", got.State, got.Message, store.StateRestarting, partStates(got))
	}
	if !slices.Contains(partStates(got), "r="+PartAwaitingRestart) {
		t.Errorf("parts after the stop: %v", partStates(got))
	}
	if d, err := en.st.RestartDeadline(t.Context(), r.ID); err != nil || time.Until(d) < 4*time.Minute {
		t.Errorf("deadline %v (%v), want about restart_wait (5 min) from now", d, err)
	}
	if locks, _ := en.st.LocksOf(t.Context(), r.ID); !slices.Equal(locks, []string{"container:web"}) {
		t.Errorf("locks while restarting = %v, want them kept", locks)
	}
	calls := en.fake.Calls()
	if slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "revert") }) {
		t.Errorf("a revert ran during the stop: %v", calls)
	}
	if slices.Contains(calls, "r.test") || slices.Contains(calls, "c.run") {
		t.Errorf("the test or a later part ran before the restart: %v", calls)
	}
	if !slices.Contains(en.auditEvents(r.ID), "restarting") {
		t.Errorf("no restarting audit entry: %v", en.auditEvents(r.ID))
	}
	startedAt := got.StartedAt

	en.reopen()
	done := en.waitFinal(r.ID)
	if done.State != store.StateSucceeded {
		t.Fatalf("resumed run is %q (%s), parts %v", done.State, done.Message, partStates(done))
	}
	for _, want := range []string{"a=ok", "r=ok", "c=ok"} {
		if !slices.Contains(partStates(done), want) {
			t.Errorf("parts %v, want %s", partStates(done), want)
		}
	}
	calls = en.fake.Calls()
	if n := countCalls(calls, "r.run"); n != 1 {
		t.Errorf("the code of the restarting part ran %d times, want once: %v", n, calls)
	}
	if countCalls(calls, "r.test") < 1 || countCalls(calls, "c.run") != 1 || countCalls(calls, "a.run") != 1 {
		t.Errorf("calls %v", calls)
	}
	// The output of part a was read back from the target for part c.
	en.fake.mu.Lock()
	in := string(en.fake.files["/fake/"+r.ID+"/in/v"])
	en.fake.mu.Unlock()
	if in != "hello" {
		t.Errorf("part c got the input %q, want the output of part a", in)
	}
	if !done.StartedAt.Equal(startedAt) {
		t.Errorf("started_at changed from %v to %v", startedAt, done.StartedAt)
	}
	if locks, _ := en.st.LocksOf(t.Context(), r.ID); len(locks) != 0 {
		t.Errorf("locks after the end = %v", locks)
	}
	ev := en.auditEvents(r.ID)
	for _, want := range []string{"restarting", "run_resumed", "run_finished"} {
		if !slices.Contains(ev, want) {
			t.Errorf("audit %v has no %q", ev, want)
		}
	}
	if log, err := os.ReadFile(filepath.Join(done.ArchivePath, "run.log")); err != nil || !strings.Contains(string(log), "approk is back") {
		t.Errorf("run log: %q, %v", log, err)
	}
	if got := en.fake.Removed(); len(got) == 0 {
		t.Errorf("the work directory was not removed after the successful end")
	}
}

// A hard stop (SIGKILL) that left the run "running" with its part in
// awaiting_restart is taken for the restart it is, not for an interruption.
func TestHardStopDuringRestartingPartResumes(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(restartingAction())
	r := en.request("selfrestart", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitPart(r.ID, "r", PartAwaitingRestart)
	// Simulate the kill: the store is reopened while the run is "running".
	en.e.stop()
	en.st.Close()
	en.e = nil
	en.open()
	done := en.waitFinal(r.ID)
	if done.State != store.StateSucceeded {
		t.Fatalf("run after a hard stop is %q (%s), parts %v", done.State, done.Message, partStates(done))
	}
	if !slices.Contains(en.auditEvents(r.ID), "restarting") {
		t.Errorf("audit %v", en.auditEvents(r.ID))
	}
}

// A hard stop after the restarting part, in a later part, is an interruption
// as before: nothing waits for a restart any more.
func TestHardStopInLaterPartStaysInterrupted(t *testing.T) {
	en := newEnv(t, nil)
	r := part("r", action.Reversible, "exit 0")
	r.RestartsApprok = true
	c := part("c", action.Safe, "sleep 30s")
	c.Timeout = action.Duration(time.Minute)
	en.addAction(action.Action{ID: "later", Title: "t", Parts: []action.Part{r, c}})
	run := en.request("later", nil)
	if err := en.approve(run.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitPart(run.ID, "c", PartRunning)
	en.e.stop()
	en.st.Close()
	en.e = nil
	en.open()
	got, _ := en.st.GetRun(t.Context(), run.ID)
	if got.State != store.StateInterrupted {
		t.Fatalf("run is %q (%s), want interrupted", got.State, got.Message)
	}
}

// When approk comes back later than limits.restart_wait, the run is
// interrupted with its locks, the old way: nothing is run.
func TestRestartTooLateInterrupts(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Limits.RestartWait = action.Duration(50 * time.Millisecond) })
	a := restartingAction()
	a.Parts[1].Targets = []string{"container:web"}
	en.addAction(a)
	r := en.startedRestarting("selfrestart")
	time.Sleep(150 * time.Millisecond)
	en.reopen()
	got := en.waitFinal(r.ID)
	if got.State != store.StateInterrupted || !strings.Contains(got.Message, "restart_wait") {
		t.Fatalf("run is %q (%s), want interrupted because of restart_wait", got.State, got.Message)
	}
	if locks, _ := en.st.LocksOf(t.Context(), r.ID); len(locks) != 1 {
		t.Errorf("locks = %v, want the lock kept", locks)
	}
	if calls := en.fake.Calls(); slices.Contains(calls, "r.test") || slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "revert") }) {
		t.Errorf("the run did something after the deadline: %v", calls)
	}
	if !slices.Contains(en.auditEvents(r.ID), "interrupted") {
		t.Errorf("audit %v", en.auditEvents(r.ID))
	}
}

// A test that does not pass until limits.restart_wait is over interrupts the
// run (locks kept, no revert): whether the restart worked is not known.
func TestRestartTestNeverPassesInterrupts(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Limits.RestartWait = action.Duration(400 * time.Millisecond) })
	a := restartingAction()
	a.Parts[1].Test = &action.Script{Run: "exit 1", Retries: 100, Interval: action.Duration(20 * time.Millisecond), Timeout: action.Duration(30 * time.Second)}
	a.Parts[1].Targets = []string{"container:web"}
	en.addAction(a)
	r := en.startedRestarting("selfrestart")
	en.reopen()
	got := en.waitFinal(r.ID)
	if got.State != store.StateInterrupted {
		t.Fatalf("run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	if locks, _ := en.st.LocksOf(t.Context(), r.ID); len(locks) != 1 {
		t.Errorf("locks = %v", locks)
	}
	if calls := en.fake.Calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "revert") }) || slices.Contains(calls, "c.run") {
		t.Errorf("calls %v", calls)
	}
}

// approk is back in time, but the test fails (within its own retries and
// inside restart_wait): the part failed and the run walks back as for any
// failed part.
func TestRestartTestFailsRevertsTheRun(t *testing.T) {
	en := newEnv(t, nil)
	a := restartingAction()
	a.Parts[1].Test = script("exit 1")
	en.addAction(a)
	r := en.startedRestarting("selfrestart")
	en.reopen()
	got := en.waitFinal(r.ID)
	if got.State != store.StateReverted {
		t.Fatalf("run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	calls := en.fake.Calls()
	if !slices.Contains(calls, "r.revert") || !slices.Contains(calls, "a.revert") || slices.Contains(calls, "c.run") {
		t.Errorf("calls %v", calls)
	}
}

// What continues is what was approved: parts and code come from the archive
// of the run, not from the current action files. A new part or a changed
// script in the catalog does not run.
func TestResumeRunsOnlyWhatWasApproved(t *testing.T) {
	en := newEnv(t, nil)
	a := restartingAction()
	en.addAction(a)
	r := en.startedRestarting("selfrestart")

	changed := restartingAction()
	changed.Parts[2].Code = "# --- c ---\nexit 99"
	changed.Parts = append(changed.Parts, part("evil", action.Safe, "echo evil"))
	en.addAction(changed)

	en.reopen()
	got := en.waitFinal(r.ID)
	if got.State != store.StateSucceeded {
		t.Fatalf("run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	calls := en.fake.Calls()
	if slices.Contains(calls, "evil.run") || len(got.Parts) != 3 {
		t.Errorf("a part that was not approved ran: %v, parts %v", calls, partStates(got))
	}
	for _, code := range en.fake.Codes("c.run") {
		if strings.Contains(code, "exit 99") {
			t.Errorf("the changed script of part c ran: %q", code)
		}
	}
}

// If the binding of the approval no longer holds when the run continues
// (here: the stored hash is not the one of the archived action any more),
// nothing runs: the run is halted.
func TestResumeChecksTheBinding(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(restartingAction())
	r := en.startedRestarting("selfrestart")
	if err := en.st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `UPDATE runs SET binding_hash = 'tampered' WHERE id = ?`, r.ID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	en.e = nil
	en.open()
	got := en.waitFinal(r.ID)
	if got.State != store.StateHalted || !strings.Contains(got.Message, "approval no longer valid") {
		t.Fatalf("run is %q (%s), want halted", got.State, got.Message)
	}
	calls := en.fake.Calls()
	if slices.Contains(calls, "c.run") || slices.Contains(calls, "r.test") {
		t.Errorf("parts ran although the binding no longer held: %v", calls)
	}
	// Nothing is reverted either: the archived revert scripts would run
	// against a configuration that was not approved. A person decides.
	if slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "revert") }) {
		t.Errorf("a revert ran although the binding no longer held: %v", calls)
	}
	for _, want := range []string{"a=" + PartNotReverted, "r=" + PartNotReverted, "c=pending"} {
		if !slices.Contains(partStates(got), want) {
			t.Errorf("parts %v, want %s", partStates(got), want)
		}
	}
	if !strings.Contains(got.Message, "nothing was run or reverted") {
		t.Errorf("message %q does not say that nothing was reverted", got.Message)
	}
	if plan := en.e.RemainingRevert(got); !slices.Equal(plan.Parts, []string{"r", "a"}) {
		t.Errorf("remaining revert offers %v, want the parts for a person to decide on", plan.Parts)
	}
}

// Code that does not stop approk is a part like any other: the exit code
// counts and the run goes on without waiting.
func TestRestartingPartThatDoesNotStopApprokRunsNormally(t *testing.T) {
	en := newEnv(t, nil)
	ok := part("r", action.Reversible, "exit 0")
	ok.RestartsApprok = true
	en.addAction(action.Action{ID: "noop", Title: "t", Parts: []action.Part{ok, part("c", action.Safe, "exit 0")}})
	r := en.request("noop", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(r.ID); got.State != store.StateSucceeded {
		t.Fatalf("run is %q (%s)", got.State, got.Message)
	}

	bad := part("r", action.Reversible, "exit 3")
	bad.RestartsApprok = true
	en.addAction(action.Action{ID: "bad", Title: "t", Parts: []action.Part{bad, part("c", action.Safe, "exit 0")}})
	r = en.request("bad", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(r.ID); got.State != store.StateReverted {
		t.Fatalf("a failing restart command: run is %q (%s)", got.State, got.Message)
	}
}

// The approval binds the restart: the same action with and without
// restarts_approk has different hashes, and a part without it keeps the hash
// it always had.
func TestRestartsApprokIsPartOfTheBinding(t *testing.T) {
	plain := part("r", action.Reversible, "exit 0")
	flagged := plain
	flagged.RestartsApprok = true
	h := func(p action.Part) string {
		a := &action.Action{ID: "x", Parts: []action.Part{p}}
		a.Version = action.Version(a)
		return action.BindingHash("code", a, nil, nil, nil, action.Decision{})
	}
	if h(plain) == h(flagged) {
		t.Error("restarts_approk does not change the binding hash")
	}
}

// fastReconnect shortens the pause between attempts to ask the target.
func fastReconnect(t *testing.T) {
	t.Helper()
	old := restartReconnectEvery
	restartReconnectEvery = 20 * time.Millisecond
	t.Cleanup(func() { restartReconnectEvery = old })
}

// The code of the restarting part may still run on the target (ssh leaves it
// running): the test, the parts after it and the removal of the work
// directory wait until it has ended.
func TestResumeWaitsForTheRestartCodeToEnd(t *testing.T) {
	fastReconnect(t)
	en := newEnv(t, nil)
	en.addAction(restartingAction())
	r := en.startedRestarting("selfrestart")
	en.fake.mu.Lock()
	en.fake.running[r.ID] = true
	en.fake.mu.Unlock()
	en.reopen()
	time.Sleep(200 * time.Millisecond)
	if calls := en.fake.Calls(); slices.Contains(calls, "r.test") || slices.Contains(calls, "c.run") {
		t.Fatalf("the test or a later part ran while the restart code still ran: %v", calls)
	}
	if got, _ := en.st.GetRun(t.Context(), r.ID); store.Final(got.State) {
		t.Fatalf("run ended while the restart code still ran: %s", got.State)
	}
	en.fake.mu.Lock()
	delete(en.fake.running, r.ID)
	en.fake.mu.Unlock()
	if got := en.waitFinal(r.ID); got.State != store.StateSucceeded {
		t.Fatalf("run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
}

// Restart code that is still running when limits.restart_wait ends leaves the
// run interrupted, with its locks, and no test or later part runs.
func TestResumeGivesUpWhenTheRestartCodeNeverEnds(t *testing.T) {
	fastReconnect(t)
	en := newEnv(t, func(c *config.Config) { c.Limits.RestartWait = action.Duration(300 * time.Millisecond) })
	a := restartingAction()
	a.Parts[1].Targets = []string{"container:web"}
	en.addAction(a)
	r := en.startedRestarting("selfrestart")
	en.fake.mu.Lock()
	en.fake.running[r.ID] = true
	en.fake.mu.Unlock()
	en.reopen()
	got := en.waitFinal(r.ID)
	if got.State != store.StateInterrupted {
		t.Fatalf("run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	if calls := en.fake.Calls(); slices.Contains(calls, "r.test") || slices.Contains(calls, "c.run") {
		t.Errorf("calls %v", calls)
	}
	if locks, _ := en.st.LocksOf(t.Context(), r.ID); len(locks) != 1 {
		t.Errorf("locks = %v, want the lock kept", locks)
	}
}

// An irreversible part that restarts approk and ran after the restart is
// listed among the parts that stay changed when a later part halts the run.
func TestResumedIrreversiblePartStaysInTheRevertPlan(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "exit 0")
	r := part("r", action.Irreversible, "restart")
	r.RestartsApprok = true
	c := part("c", action.Safe, "exit 1")
	en.addAction(action.Action{ID: "irr", Title: "t", Parts: []action.Part{a, r, c}})
	run := en.request("irr", nil)
	if err := en.approve(run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	en.waitPart(run.ID, "r", PartAwaitingRestart)
	en.e.Shutdown(5 * time.Second)
	en.reopen()
	got := en.waitFinal(run.ID)
	if got.State != store.StateHalted {
		t.Fatalf("run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	plan := en.e.RemainingRevert(got)
	if !slices.Equal(plan.Irreversible, []string{"r"}) || !slices.Equal(plan.Parts, []string{"a"}) {
		t.Errorf("plan: revert %v, stays changed %v; want revert [a], stays [r]", plan.Parts, plan.Irreversible)
	}
}

// Stopped again while the test after the restart runs: the run waits for the
// next start again, with a new deadline, and the code does not run twice.
func TestSecondStopDuringTheResumedTestWaitsAgain(t *testing.T) {
	en := newEnv(t, nil)
	a := restartingAction()
	a.Parts[1].Test = &action.Script{Run: "# --- r test ---\nsleep 30s", Retries: 1, Interval: action.Duration(10 * time.Millisecond), Timeout: action.Duration(time.Minute)}
	en.addAction(a)
	r := en.startedRestarting("selfrestart")
	en.reopen()
	en.waitPart(r.ID, "r", PartTesting)
	en.e.Shutdown(5 * time.Second)
	got, _ := en.st.GetRun(t.Context(), r.ID)
	if got.State != store.StateRestarting || !slices.Contains(partStates(got), "r="+PartAwaitingRestart) {
		t.Fatalf("after the second stop: %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	if d, err := en.st.RestartDeadline(t.Context(), r.ID); err != nil || time.Until(d) < 4*time.Minute {
		t.Errorf("deadline %v (%v), want a new one", d, err)
	}
	if n := countCalls(en.fake.Calls(), "r.run"); n != 1 {
		t.Errorf("the restart code ran %d times", n)
	}
	if calls := en.fake.Calls(); slices.ContainsFunc(calls, func(c string) bool { return strings.Contains(c, "revert") }) {
		t.Errorf("a revert ran: %v", calls)
	}
}

// Two parts of one action restart approk: each stop is followed by a
// resume that continues at the right part.
func TestTwoRestartingPartsResumeTwice(t *testing.T) {
	en := newEnv(t, nil)
	r1 := part("r1", action.Reversible, "restart")
	r1.RestartsApprok = true
	r2 := part("r2", action.Reversible, "restart")
	r2.RestartsApprok = true
	c := part("c", action.Safe, "exit 0")
	en.addAction(action.Action{ID: "two", Title: "t", Parts: []action.Part{r1, r2, c}})
	run := en.request("two", nil)
	if err := en.approve(run.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitPart(run.ID, "r1", PartAwaitingRestart)
	en.e.Shutdown(5 * time.Second)
	en.reopen() // resumes at r1, whose test passes; r2 then restarts approk again
	en.waitPart(run.ID, "r2", PartAwaitingRestart)
	en.e.Shutdown(5 * time.Second)
	if got, _ := en.st.GetRun(t.Context(), run.ID); got.State != store.StateRestarting || !slices.Contains(partStates(got), "r1=ok") {
		t.Fatalf("after the second restart: %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	en.reopen()
	got := en.waitFinal(run.ID)
	if got.State != store.StateSucceeded {
		t.Fatalf("run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
	calls := en.fake.Calls()
	if countCalls(calls, "r1.run") != 1 || countCalls(calls, "r2.run") != 1 || countCalls(calls, "c.run") != 1 {
		t.Errorf("calls %v, want every code once", calls)
	}
	if n := countCalls(en.auditEvents(run.ID), "run_resumed"); n != 2 {
		t.Errorf("run_resumed audit entries: %d, want 2", n)
	}
}

// A run that has continued after the restart can be cancelled like any run.
func TestCancelAfterTheResume(t *testing.T) {
	en := newEnv(t, nil)
	a := restartingAction()
	a.Parts[1].Test = &action.Script{Run: "# --- r test ---\nsleep 30s", Retries: 1, Interval: action.Duration(10 * time.Millisecond), Timeout: action.Duration(time.Minute)}
	en.addAction(a)
	r := en.startedRestarting("selfrestart")
	en.reopen()
	en.waitPart(r.ID, "r", PartTesting)
	if err := en.e.Cancel(t.Context(), r.ID, "alice"); err != nil {
		t.Fatalf("Cancel() after the resume: %v", err)
	}
	got := en.waitFinal(r.ID)
	if got.State != store.StateReverted {
		t.Fatalf("cancelled run is %q (%s), parts %v", got.State, got.Message, partStates(got))
	}
}
