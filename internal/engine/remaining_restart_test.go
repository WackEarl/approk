package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// haltedWithOutputs runs an action that halts and leaves the reversible parts
// a and b, whose reverts read their outputs. The irreversible part c after
// them has an output too, which no revert needs.
func (en *env) haltedWithOutputs(revertB string, params map[string]any) *store.Run {
	en.t.Helper()
	a := part("a", action.Reversible, "out va 41")
	a.Targets, a.Outputs, a.Revert.Run = []string{testTarget}, []string{"va"}, "readin va"
	b := part("b", action.Reversible, "out vb 42")
	b.Outputs, b.Revert.Run = []string{"vb"}, revertB
	c := part("c", action.Irreversible, "out vc 43")
	c.Outputs = []string{"vc"}
	act := action.Action{ID: "halts", Title: "t", Parts: []action.Part{a, b, c, part("d", action.Safe, "exit 1")}}
	if params != nil {
		act.Params = []action.Param{{Name: "token", Type: "string", Secret: true}}
	}
	en.addAction(act)
	r := en.request("halts", params)
	if err := en.approve(r.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		en.t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State != store.StateHalted || !slices.Equal(partStates(r), []string{"a=not_reverted", "b=not_reverted", "c=ok", "d=failed"}) {
		en.t.Fatalf("setup: %s %v", r.State, partStates(r))
	}
	return r
}

const readBoth = "readin va\nreadin vb"

// checkNotStarted checks that a remaining revert ended before any script: the
// run is halted, says why, and is ready for another attempt.
func (en *env) checkNotStarted(id, why string) *store.Run {
	en.t.Helper()
	r, err := en.st.GetRun(context.Background(), id)
	if err != nil {
		en.t.Fatal(err)
	}
	if r.State != store.StateHalted || !strings.Contains(r.Message, why) {
		en.t.Errorf("run is %q (%s), want halted and %q", r.State, r.Message, why)
	}
	if calls := en.fake.Calls(); anyRevert(calls) {
		en.t.Errorf("a revert ran: %v", calls)
	}
	if l := en.locks(id); len(l) != 0 {
		en.t.Errorf("locks = %v, want none", l)
	}
	if p := en.e.RemainingRevert(r); !p.Available() || !slices.Equal(p.Parts, []string{"b", "a"}) {
		en.t.Errorf("the remaining revert is not offered: %+v", p)
	}
	if n := en.fake.Open(); n != 0 {
		en.t.Errorf("%d sessions were left open", n)
	}
	if rm := en.fake.Removed(); len(rm) != 0 {
		en.t.Errorf("work directories were removed: %v", rm)
	}
	return r
}

// checkReverts starts the remaining revert again and checks that it gets all
// its inputs and succeeds.
func (en *env) checkReverts(id string) {
	en.t.Helper()
	if err := en.startPlannedRevert(id); err != nil {
		en.t.Fatal(err)
	}
	r := en.waitFinal(id)
	if r.State != store.StateHaltedReverted {
		en.t.Errorf("the second attempt ended %q (%s)", r.State, r.Message)
	}
	if got := archived(en.t, r, "parts/02-b/revert.log"); !strings.Contains(got, "in va=41") || !strings.Contains(got, "in vb=42") {
		en.t.Errorf("the revert of b ran without its inputs: %q", got)
	}
	if got := archived(en.t, r, "parts/01-a/revert.log"); !strings.Contains(got, "in va=41") {
		en.t.Errorf("the revert of a ran without its inputs: %q", got)
	}
}

// holdGet makes the fake hold the first Get until its context has ended. With
// late, the value is read all the same, as by an executor that takes no notice
// of the context. The channel is closed when the Get waits.
func (f *fakeExec) holdGet(late bool) <-chan struct{} {
	reading := make(chan struct{})
	first := true // Get calls of a run come one after another
	f.setGetHook(func(ctx context.Context, _ string) error {
		if first {
			first = false
			close(reading)
			<-ctx.Done()
		}
		if late {
			return nil
		}
		return context.Cause(ctx)
	})
	return reading
}

func waitFor(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting until %s", what)
	}
}

// A remaining revert that has not run a script when approk stops is not lost:
// the run is halted again, and after the start the button is back.
func TestRemainingRevertShutdown(t *testing.T) {
	const why = "remaining revert not started: approk is shutting down"
	cases := []struct {
		name string
		// block keeps the revert from starting, reached waits until it is
		// blocked, free ends the block for the next attempt.
		block func(en *env, id string) (reached, free func())
	}{
		{"waits for a slot", func(en *env, id string) (func(), func()) {
			free := fillSlots(en.e)
			return func() { en.waitActive(id) }, free
		}},
		{"waits for a lock", func(en *env, id string) (func(), func()) {
			en.holdTarget()
			return func() {
				eventually(en.t, "the revert has a slot", func() bool { return len(en.e.sem) == 1 })
				time.Sleep(5 * time.Millisecond)
			}, func() { _ = en.st.Unlock(context.Background(), "other") }
		}},
		{"reads the outputs", func(en *env, id string) (func(), func()) {
			reading := en.fake.holdGet(false)
			return func() { waitFor(en.t, "an output is read", reading) }, func() { en.fake.setGetHook(nil) }
		}},
		{"has read the outputs", func(en *env, id string) (func(), func()) {
			reading := en.fake.holdGet(true)
			return func() { waitFor(en.t, "an output is read", reading) }, func() { en.fake.setGetHook(nil) }
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			en := newEnv(t, longLockWait)
			r := en.haltedWithOutputs(readBoth, nil)
			halt := r.Message
			rec := &recorder{}
			for attempt := 1; attempt <= 2; attempt++ {
				en.e.OnEvent(rec.add)
				reached, free := c.block(en, r.ID)
				if err := en.startPlannedRevert(r.ID); err != nil {
					t.Fatal(err)
				}
				reached()
				en.e.Shutdown(5 * time.Second)
				free()
				en.checkNotStarted(r.ID, why)
				if s := en.archivedState(r.ID); s != store.StateHalted {
					t.Errorf("run.json says %q", s)
				}
				if n := rec.finished(r.ID); n != attempt {
					t.Errorf("%d run_finished events after attempt %d", n, attempt)
				}
				if n := countCalls(en.auditEvents(r.ID), "run_finished"); n != attempt+1 {
					t.Errorf("%d run_finished audit entries after attempt %d", n, attempt)
				}
				en.reopen()
				got := en.checkNotStarted(r.ID, why)
				if want := why + " (halted before: " + halt + ")"; got.Message != want {
					t.Errorf("message after attempt %d is %q, want %q", attempt, got.Message, want)
				}
			}
			en.checkReverts(r.ID)
		})
	}
	t.Run("cancel while the outputs are read", func(t *testing.T) {
		for _, late := range []bool{false, true} {
			en := newEnv(t, nil)
			r := en.haltedWithOutputs(readBoth, nil)
			reading := en.fake.holdGet(late)
			if err := en.startPlannedRevert(r.ID); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "an output is read", reading)
			if err := en.e.Cancel(t.Context(), r.ID, "user:alice"); err != nil {
				t.Fatal(err)
			}
			en.e.Shutdown(5 * time.Second) // the cancel came first, it counts
			en.checkNotStarted(r.ID, "cancelled by user:alice")
		}
	})
	// A revert that runs goes to its end, with all inputs.
	t.Run("revert runs", func(t *testing.T) {
		en := newEnv(t, nil)
		r := en.haltedWithOutputs("sleep 200ms\n"+readBoth, nil)
		if err := en.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the revert runs", func() bool { return slices.Contains(en.fake.Calls(), "b.revert") })
		en.e.Shutdown(5 * time.Second)
		if s := en.state(r.ID); s != store.StateHaltedReverted {
			t.Errorf("run is %q, want the revert to end", s)
		}
		if got := archived(t, r, "parts/02-b/revert.log"); !strings.Contains(got, "in va=41") || !strings.Contains(got, "in vb=42") {
			t.Errorf("the revert ran without its inputs: %q", got)
		}
	})
}

// A remaining revert whose inputs cannot be read does not start. An output
// that is not there for good does not hold it up.
func TestRemainingRevertOutputs(t *testing.T) {
	failGet := func(name string, err error) func(context.Context, string) error {
		return func(_ context.Context, got string) error {
			if got == "out/"+name {
				return err
			}
			return nil
		}
	}
	t.Run("not readable", func(t *testing.T) {
		en := newEnv(t, nil)
		r := en.haltedWithOutputs(readBoth, map[string]any{"token": "s3cr3t-value"})
		en.fake.setGetHook(failGet("va", errors.New("read error near s3cr3t-value")))
		if err := en.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		en.waitFinal(r.ID)
		got := en.checkNotStarted(r.ID, "output va of part a cannot be read: read error")
		if strings.Contains(got.Message, "s3cr3t-value") {
			t.Errorf("the message shows a secret: %q", got.Message)
		}
		en.fake.setGetHook(nil)
		en.checkReverts(r.ID)
	})
	t.Run("no session", func(t *testing.T) {
		en := newEnv(t, nil)
		r := en.haltedWithOutputs(readBoth, nil)
		en.fake.setPrepareErr(errors.New("no route to host"))
		if err := en.startPlannedRevert(r.ID); err != nil {
			t.Fatal(err)
		}
		en.waitFinal(r.ID)
		en.checkNotStarted(r.ID, "output va of part a cannot be read: no route to host")
		en.fake.setPrepareErr(nil)
		en.checkReverts(r.ID)
	})
	for name, err := range map[string]error{
		"never written": fmt.Errorf("missing: %w", executor.ErrOutputUnavailable),
		"too large":     fmt.Errorf("exceeds 5 bytes: %w", executor.ErrOutputUnavailable),
	} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, nil)
			r := en.haltedWithOutputs(readBoth, nil)
			en.fake.setGetHook(failGet("va", err))
			if err := en.startPlannedRevert(r.ID); err != nil {
				t.Fatal(err)
			}
			r = en.waitFinal(r.ID)
			if r.State != store.StateHaltedReverted {
				t.Errorf("run is %q (%s), want the revert to run", r.State, r.Message)
			}
			if got := archived(t, r, "run.log"); !strings.Contains(got, "output va of a not available") {
				t.Errorf("the run log does not name the output: %q", got)
			}
			env := en.fake.Env("b.revert")
			if _, ok := env["APPROK_IN_VA"]; ok || env["APPROK_IN_VB"] == "" {
				t.Errorf("inputs of the revert: %v, want only vb", env)
			}
		})
	}
	t.Run("later part", func(t *testing.T) {
		en := newEnv(t, nil)
		r := en.haltedWithOutputs(readBoth, nil)
		en.fake.setGetHook(failGet("vc", errors.New("read error")))
		en.checkReverts(r.ID)
	})
}

// The message keeps the last attempt that ran something and why the run
// halted at first, and does not grow with every attempt.
func TestHaltedBefore(t *testing.T) {
	const (
		halt = "stopped at irreversible part c; part d failed"
		ran  = "remaining revert: reverted: b; revert failed: a; not reverted: none (halted before: " + halt + ")"
	)
	for _, c := range []struct{ msg, last, first string }{
		{"", "", ""},
		{halt, halt, halt},
		{ran, ran, halt},
		{"remaining revert not started: x", "", ""},
		{"remaining revert not started: x (halted before: " + halt + ")", halt, halt},
		{"remaining revert cancelled by y before it started (halted before: " + ran + ")", ran, halt},
		{"remaining revert not started: x (halted before: remaining revert not started: x (halted before: " + ran + "))", ran, halt},
	} {
		if got := haltedBefore(c.msg, false); got != c.last {
			t.Errorf("haltedBefore(%q, false) = %q, want %q", c.msg, got, c.last)
		}
		if got := haltedBefore(c.msg, true); got != c.first {
			t.Errorf("haltedBefore(%q, true) = %q, want %q", c.msg, got, c.first)
		}
	}
}

// The run changes its state between the look of Cancel and the cancel: the
// second look finds its goroutine.
func TestCancelLooksAgain(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "auto", Title: "t", Approval: action.ApprovalNone, Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	defer fillSlots(en.e)()
	c, err := en.e.RequestFixed(t.Context(), bot, "auto", nil, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	id := c.Run.ID
	en.waitActive(id)
	// Cancel reads dry_run. When it wants to end the run, the run has been
	// queued meanwhile, and that write changes nothing.
	en.forceState(id, store.StateDryRun)
	if _, err := openSide(t, en).Exec(`CREATE TRIGGER overtake BEFORE UPDATE OF state ON runs WHEN OLD.state = 'dry_run' AND NEW.state = 'cancelled'
		BEGIN UPDATE runs SET state = 'queued' WHERE id = OLD.id; SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := en.e.Cancel(t.Context(), id, "user:alice"); err != nil {
		t.Fatalf("Cancel() = %v, want the second look to find the run", err)
	}
	if got := en.waitFinal(id); got.State != store.StateCancelled || !strings.Contains(got.Message, "cancelled by user:alice while queued") {
		t.Errorf("run is %q (%s)", got.State, got.Message)
	}
	if n := countCalls(en.auditEvents(id), "cancel"); n != 1 {
		t.Errorf("%d cancel audit entries, want 1", n)
	}
}

// Somebody else ended the run while it was worked on: its locks are free all
// the same, and its end is not announced again.
func TestFinishRunEndedByOther(t *testing.T) {
	en := newEnv(t, nil)
	rec := &recorder{}
	en.e.OnEvent(rec.add)
	p := part("a", action.Safe, "sleep 100ms")
	p.Targets = []string{testTarget}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the code runs", func() bool { return slices.Contains(en.fake.Calls(), "a.run") })
	if l := en.locks(r.ID); len(l) != 1 {
		t.Fatalf("setup: locks = %v", l)
	}
	en.forceState(r.ID, store.StateCancelled)
	en.e.Wait()
	if s := en.state(r.ID); s != store.StateCancelled {
		t.Errorf("run is %q, want it left as it was", s)
	}
	if l := en.locks(r.ID); len(l) != 0 {
		t.Errorf("locks = %v, want none", l)
	}
	if n := rec.finished(r.ID); n != 0 {
		t.Errorf("%d run_finished events for an end that was not stored here", n)
	}
}
