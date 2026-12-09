package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// finishedRun runs an action to its end, approved with the double
// confirmation, and returns the finished run.
func (en *env) finishedRun(id string) *store.Run {
	en.t.Helper()
	r := en.request(id, nil)
	if err := en.approve(r.ID, ApprovalInput{DoubleConfirm: true, BackupEnabled: false}); err != nil {
		en.t.Fatal(err)
	}
	return en.wait(r.ID)
}

// halts: a and b are reversible, c irreversible, d fails. The way back
// stops at c; a and b are left over.
func (en *env) addHaltingAction() {
	en.addAction(action.Action{ID: "halts", Title: "t", Parts: []action.Part{
		part("a", action.Reversible, "exit 0"), part("b", action.Reversible, "exit 0"),
		part("c", action.Irreversible, "exit 0"), part("d", action.Safe, "exit 1"),
	}})
}

func (en *env) startRevert(runID, plan string) error {
	return en.e.StartRemainingRevert(context.Background(), runID, approver, plan, true)
}

func (en *env) waitFinal(runID string) *store.Run {
	en.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, _ := en.st.GetRun(context.Background(), runID)
		if store.Final(r.State) {
			en.e.Wait()
			r, _ = en.st.GetRun(context.Background(), runID)
			return r
		}
		if time.Now().After(deadline) {
			en.t.Fatalf("run %s stuck in %s", runID, r.State)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRemainingRevertAfterIrreversibleStop(t *testing.T) {
	en := newEnv(t, nil)
	en.addHaltingAction()
	r := en.finishedRun("halts")
	if r.State != store.StateHalted || !slices.Equal(partStates(r), []string{"a=not_reverted", "b=not_reverted", "c=ok", "d=failed"}) {
		t.Fatalf("setup: %s %v", r.State, partStates(r))
	}
	halt := r.Message
	plan := en.e.RemainingRevert(r)
	if !plan.Available() || !slices.Equal(plan.Parts, []string{"b", "a"}) || !slices.Equal(plan.Irreversible, []string{"c"}) {
		t.Fatalf("plan %+v", plan)
	}
	before := len(en.fake.Calls())

	if err := en.startRevert(r.ID, plan.Plan); err != nil {
		t.Fatal(err)
	}
	r = en.waitFinal(r.ID)
	// The way back goes backwards and every revert has its own test.
	if got := en.fake.Calls()[before:]; !slices.Equal(got, []string{"b.revert", "b.revert-test", "a.revert", "a.revert-test"}) {
		t.Fatalf("calls %v", got)
	}
	if !slices.Equal(partStates(r), []string{"a=reverted", "b=reverted", "c=ok", "d=failed"}) {
		t.Fatalf("parts %v", partStates(r))
	}
	// The irreversible part cannot be undone, so a human still has to look at the run, but the
	// rest is reverted: that is its own state, not "halted" again.
	if r.State != store.StateHaltedReverted || !strings.Contains(r.Message, "reverted: b, a") || !strings.Contains(r.Message, "irreversible parts stay changed: c") || !strings.Contains(r.Message, halt) {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	if again := en.e.RemainingRevert(r); len(again.Parts) != 0 {
		t.Fatalf("a plan is left after everything was reverted: %+v", again)
	}
	events := en.auditEvents(r.ID)
	for _, want := range []string{"revert_started", "run_finished"} {
		if !slices.Contains(events, want) {
			t.Errorf("audit lacks %s: %v", want, events)
		}
	}
	es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{RunID: r.ID, Limit: 100})
	for _, e := range es {
		if e.Event == "revert_started" && (e.Actor != "user:alice" || !strings.Contains(e.Details, "b, a") || !strings.Contains(e.Details, "stay: c")) {
			t.Errorf("revert_started audit entry: %+v", e)
		}
	}
	if l, _ := en.st.LocksOf(t.Context(), r.ID); len(l) != 0 {
		t.Errorf("locks left behind: %v", l)
	}
	// A second press after the end finds nothing to do.
	if err := en.startRevert(r.ID, plan.Plan); !errors.Is(err, ErrConflict) {
		t.Fatalf("second start: %v", err)
	}
}

func TestRemainingRevertRetriesFailedRevertAndEndsReverted(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "exit 0")
	b := part("b", action.Reversible, "exit 0")
	b.Revert = &action.Step{Run: "failfirst 1", Test: script("exit 0")}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a, b, part("c", action.Safe, "exit 1")}})
	r := en.finishedRun("act")
	if r.State != store.StateHalted || !slices.Equal(partStates(r), []string{"a=not_reverted", "b=revert_failed", "c=failed"}) {
		t.Fatalf("setup: %s %v", r.State, partStates(r))
	}
	plan := en.e.RemainingRevert(r)
	if !slices.Equal(plan.Parts, []string{"b", "a"}) {
		t.Fatalf("plan %+v", plan)
	}
	if err := en.startRevert(r.ID, plan.Plan); err != nil {
		t.Fatal(err)
	}
	r = en.waitFinal(r.ID)
	if r.State != store.StateReverted || !slices.Equal(partStates(r), []string{"a=reverted", "b=reverted", "c=failed"}) {
		t.Fatalf("state %s %v: %s", r.State, partStates(r), r.Message)
	}
}

func TestRemainingRevertStopsAtFailedRevert(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "exit 0")
	b := part("b", action.Reversible, "exit 0")
	b.Revert = &action.Step{Run: "exit 0", Test: script("exit 1")}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a, b, part("c", action.Safe, "exit 1")}})
	r := en.finishedRun("act")
	plan := en.e.RemainingRevert(r)
	if err := en.startRevert(r.ID, plan.Plan); err != nil {
		t.Fatal(err)
	}
	r = en.waitFinal(r.ID)
	if r.State != store.StateHalted || !slices.Equal(partStates(r), []string{"a=not_reverted", "b=revert_failed", "c=failed"}) {
		t.Fatalf("state %s %v", r.State, partStates(r))
	}
	if !strings.Contains(r.Message, "revert failed: b") || !strings.Contains(r.Message, "not reverted: a") {
		t.Fatalf("message %q", r.Message)
	}
	// The next part is not touched after a revert that did not pass.
	if n := strings.Count(strings.Join(en.fake.Calls(), " "), "a.revert "); n != 0 {
		t.Fatalf("a was reverted after b failed: %v", en.fake.Calls())
	}
	// The button is still there for another attempt.
	if again := en.e.RemainingRevert(r); !slices.Equal(again.Parts, []string{"b", "a"}) {
		t.Fatalf("plan after the failed attempt: %+v", again)
	}
}

func TestRemainingRevertGivesRevertsTheirOutputs(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "out old_value 41")
	a.Outputs = []string{"old_value"}
	a.Revert = &action.Step{Run: "readin old_value", Test: script("exit 0")}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a, part("b", action.Irreversible, "exit 0"), part("c", action.Safe, "exit 1")}})
	r := en.finishedRun("act")
	if !slices.Equal(partStates(r), []string{"a=not_reverted", "b=ok", "c=failed"}) {
		t.Fatalf("setup %v", partStates(r))
	}
	if err := en.startRevert(r.ID, en.e.RemainingRevert(r).Plan); err != nil {
		t.Fatal(err)
	}
	r = en.waitFinal(r.ID)
	b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "parts/01-a/revert.log"))
	if !strings.Contains(string(b), "in old_value=41") {
		t.Fatalf("the revert did not get the output of its part: %q", b)
	}
	if env := en.fake.Env("a.revert"); !strings.HasSuffix(env["APPROK_IN_OLD_VALUE"], "/in/old_value") {
		t.Errorf("env %v", env)
	}
}

func TestRemainingRevertNeedsApproverConfirmationAndCurrentPlan(t *testing.T) {
	en := newEnv(t, nil)
	en.addHaltingAction()
	r := en.finishedRun("halts")
	plan := en.e.RemainingRevert(r)
	before := len(en.fake.Calls())
	for name, tc := range map[string]struct {
		user      *store.User
		plan      string
		confirmed bool
		want      error
	}{
		"viewer":        {viewer, plan.Plan, true, ErrForbidden},
		"no user":       {nil, plan.Plan, true, ErrForbidden},
		"disabled user": {&store.User{Username: "x", Role: "admin", Disabled: true}, plan.Plan, true, ErrForbidden},
		"not confirmed": {approver, plan.Plan, false, nil},
		"old plan":      {approver, "0000000000000000", true, ErrConflict},
		"no plan":       {approver, "", true, ErrConflict},
	} {
		err := en.e.StartRemainingRevert(t.Context(), r.ID, tc.user, tc.plan, tc.confirmed)
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var ve *action.ValidationError
	if err := en.e.StartRemainingRevert(t.Context(), r.ID, approver, plan.Plan, false); !errors.As(err, &ve) {
		t.Errorf("without confirmation: %v", err)
	}
	if err := en.e.StartRemainingRevert(t.Context(), "no-such-run", approver, plan.Plan, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StateHalted || len(en.fake.Calls()) != before {
		t.Fatalf("a refused request changed the run: %s, calls %v", cur.State, en.fake.Calls()[before:])
	}
}

func TestRemainingRevertOnlyForHaltedRunsWithLeftovers(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "ok", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 0")}})
	en.addAction(action.Action{ID: "back", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 0"), part("b", action.Safe, "exit 1")}})
	en.addAction(action.Action{ID: "pre", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 0")}})
	for id, want := range map[string]string{"ok": store.StateSucceeded, "back": store.StateReverted} {
		r := en.finishedRun(id)
		if r.State != want {
			t.Fatalf("%s: %s", id, r.State)
		}
		if p := en.e.RemainingRevert(r); len(p.Parts) != 0 || p.Plan != "" {
			t.Errorf("%s has a plan: %+v", id, p)
		}
		if err := en.startRevert(r.ID, ""); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v", id, err)
		}
	}
	// A halted run that changed nothing (it never started) has no plan either.
	r := en.finishedRun("pre")
	r.State = store.StateHalted
	if p := en.e.RemainingRevert(r); len(p.Parts) != 0 {
		t.Errorf("halted without leftovers: %+v", p)
	}
}

// Two presses at the same time start exactly one revert.
func TestRemainingRevertNeverRunsTwice(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "exit 0")
	a.Revert = &action.Step{Run: "sleep 300ms", Test: script("exit 0")}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a, part("b", action.Irreversible, "exit 0"), part("c", action.Safe, "exit 1")}})
	r := en.finishedRun("act")
	plan := en.e.RemainingRevert(r)

	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() { errs[i] = en.startRevert(r.ID, plan.Plan) })
	}
	wg.Wait()
	ok, conflicts := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 || conflicts != len(errs)-1 {
		t.Fatalf("%d started, %d refused: %v", ok, conflicts, errs)
	}
	// While it runs, the state is reverting and there is no plan to start.
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StateReverting || len(en.e.RemainingRevert(cur).Parts) != 0 {
		t.Errorf("while reverting: %s", cur.State)
	}
	en.waitFinal(r.ID)
	n := 0
	for _, c := range en.fake.Calls() {
		if c == "a.revert" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("a was reverted %d times", n)
	}
}

// A second run that holds a lock of the first one delays the revert: it
// waits like every run and, if the lock stays taken, leaves the run as it
// was, ready for another attempt.
func TestRemainingRevertRespectsLocks(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "exit 0")
	a.Targets = []string{"container:web"}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a, part("b", action.Irreversible, "exit 0"), part("c", action.Safe, "exit 1")}})
	slow := part("s", action.Safe, "sleep 1s")
	slow.Targets = []string{"container:web"}
	en.addAction(action.Action{ID: "slow", Title: "t", Parts: []action.Part{slow}})
	r := en.finishedRun("act")
	plan := en.e.RemainingRevert(r)

	holder := en.request("slow", nil)
	if err := en.approve(holder.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitState(holder.ID, store.StateRunning)
	if err := en.startRevert(r.ID, plan.Plan); err != nil {
		t.Fatal(err)
	}
	r = en.waitFinal(r.ID)
	if r.State != store.StateHalted || !strings.Contains(r.Message, "remaining revert not started: lock held by run "+holder.ID) {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	if slices.Contains(en.fake.Calls(), "a.revert") {
		t.Fatal("reverted while the target was locked")
	}
	en.wait(holder.ID)
	again := en.e.RemainingRevert(r)
	if !again.Available() || !slices.Equal(again.Parts, []string{"a"}) {
		t.Fatalf("plan after the delay: %+v", again)
	}
	if err := en.startRevert(r.ID, again.Plan); err != nil {
		t.Fatal(err)
	}
	if r = en.waitFinal(r.ID); !slices.Equal(partStates(r), []string{"a=reverted", "b=ok", "c=failed"}) {
		t.Fatalf("parts %v (%s)", partStates(r), r.Message)
	}
}

func TestRemainingRevertIsStaleAfterConfigChange(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addHaltingAction()
	r := en.finishedRun("halts")
	plan := en.e.RemainingRevert(r)
	if !plan.Available() {
		t.Fatalf("setup: %+v", plan)
	}
	before := len(en.fake.Calls())
	iso.set("profile none") // the admin weakens the sandbox after the run
	if p := en.e.RemainingRevert(r); p.Available() || !strings.Contains(p.Blocked, "configuration changed") {
		t.Fatalf("plan after the change: %+v", p)
	}
	err := en.startRevert(r.ID, plan.Plan)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "configuration changed") {
		t.Fatalf("start: %v", err)
	}
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StateHalted || len(en.fake.Calls()) != before {
		t.Fatalf("a stale revert changed the run: %s %v", cur.State, en.fake.Calls()[before:])
	}
	if !slices.Contains(en.auditEvents(r.ID), "revert_refused") {
		t.Errorf("no audit entry: %v", en.auditEvents(r.ID))
	}
	// Back to the configuration of the run: the button works again.
	iso.set("profile workdir")
	if err := en.startRevert(r.ID, plan.Plan); err != nil {
		t.Fatal(err)
	}
	en.waitFinal(r.ID)
}

// The binding is checked again when the revert really starts, so a change
// between the click and the start is caught too.
func TestRemainingRevertVerifiesBindingBeforeRunning(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addHaltingAction()
	r := en.finishedRun("halts")
	before := len(en.fake.Calls())
	if ok, _ := en.st.SetRunState(t.Context(), r.ID, []string{store.StateHalted}, store.StateReverting, "x"); !ok {
		t.Fatal("setup")
	}
	iso.set("profile none")
	en.e.remainingRevert(r.ID, "earlier")
	cur, _ := en.st.GetRun(t.Context(), r.ID)
	if cur.State != store.StateHalted || !strings.Contains(cur.Message, "refused, the configuration changed") || !strings.Contains(cur.Message, "earlier") || len(en.fake.Calls()) != before {
		t.Fatalf("state %s: %s (calls %v)", cur.State, cur.Message, en.fake.Calls()[before:])
	}
}

func TestRemainingRevertNeedsTheWorkDirectory(t *testing.T) {
	en := newEnv(t, nil)
	en.addHaltingAction()
	r := en.finishedRun("halts")
	plan := en.e.RemainingRevert(r)
	if r.WorkdirCleanupAt.IsZero() {
		t.Fatal("a halted run keeps its work directory")
	}
	if err := en.st.SetWorkdirCleanup(t.Context(), r.ID, time.Time{}); err != nil { // what the janitor does
		t.Fatal(err)
	}
	cur, _ := en.st.GetRun(t.Context(), r.ID)
	if p := en.e.RemainingRevert(cur); p.Available() || !strings.Contains(p.Blocked, "work directory") {
		t.Fatalf("plan: %+v", p)
	}
	if err := en.startRevert(r.ID, plan.Plan); !errors.Is(err, ErrConflict) {
		t.Fatalf("start: %v", err)
	}
}

func TestRemainingRevertKeepsWorkdirUntilDone(t *testing.T) {
	en := newEnv(t, nil)
	a := part("a", action.Reversible, "exit 0")
	a.Revert = &action.Step{Run: "sleep 300ms", Test: script("exit 0")}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a, part("b", action.Irreversible, "exit 0"), part("c", action.Safe, "exit 1")}})
	r := en.finishedRun("act")
	if err := en.startRevert(r.ID, en.e.RemainingRevert(r).Plan); err != nil {
		t.Fatal(err)
	}
	// The janitor must not clean the directory while the revert needs it.
	if due, _ := en.st.RunsWithWorkdirDue(t.Context(), time.Now().Add(time.Hour)); len(due) != 0 {
		t.Errorf("the work directory is due while the revert runs: %d", len(due))
	}
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.WorkdirCleanupAt.IsZero() {
		t.Error("no cleanup is scheduled while the revert runs")
	}
	r = en.waitFinal(r.ID)
	if r.WorkdirCleanupAt.IsZero() {
		t.Error("the work directory is not scheduled for cleanup after the revert")
	}
}
