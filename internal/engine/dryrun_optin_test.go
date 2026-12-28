package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// requestDryRun requests the action "act" with a dry run and waits until
// everything it started has ended.
func requestDryRun(t *testing.T, en *env) (*Created, *store.Run) {
	t.Helper()
	c, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	en.e.Wait()
	r, err := en.st.GetRun(t.Context(), c.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return c, r
}

// A requested dry run of an action without a part that opted in runs nothing.
// The request goes on as usual, and a warning says so.
func TestDryRunNeedsOptIn(t *testing.T) {
	off := part("b", action.Safe, "echo b")
	off.DryRun = new(false)
	offA := part("a", action.Safe, "echo a")
	offA.DryRun = new(false)
	waits := func(t *testing.T, en *env) {
		t.Helper()
		c, r := requestDryRun(t, en)
		if c.Run.State != store.StatePendingApproval || r.State != store.StatePendingApproval || r.DryRunState != "" || r.DryRunResult != "" {
			t.Errorf("run %s, dry run %q %q; want pending_approval and no dry run", r.State, r.DryRunState, r.DryRunResult)
		}
		if calls := en.fake.Calls(); len(calls) != 0 {
			t.Errorf("calls %v before the approval", calls)
		}
		if !slices.Contains(c.Warnings, action.WarnNoDryRun) || !slices.Contains(r.Warnings, action.WarnNoDryRun) {
			t.Errorf("warnings %q, stored %q; want %q in both", c.Warnings, r.Warnings, action.WarnNoDryRun)
		}
	}
	for name, parts := range map[string][]action.Part{
		"no key":    {part("a", action.Safe, "echo a")},
		"all false": {offA, off},
	} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, nil)
			en.addAction(action.Action{ID: "act", Title: "t", Parts: parts})
			waits(t, en)
		})
	}
	t.Run("saved action", func(t *testing.T) {
		en := newEnv(t, nil)
		en.saveAction("act", part("a", action.Safe, "echo a"))
		version := en.e.Catalog().Actions["act"].Version
		waits(t, en)
		if got := en.e.Catalog().Actions["act"]; got.Version != version || got.Parts[0].DryRun != nil {
			t.Errorf("the saved action changed: version %s, dry_run %v; want %s and no key", got.Version, got.Parts[0].DryRun, version)
		}
	})
	t.Run("approval none", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(action.Action{ID: "act", Title: "t", Approval: action.ApprovalNone, Parts: []action.Part{part("a", action.Safe, "echo a")}})
		_, r := requestDryRun(t, en)
		if r.State != store.StateSucceeded || r.DryRunState != "" || !slices.Contains(r.Warnings, action.WarnNoDryRun) {
			t.Errorf("run %s, dry run %q, warnings %q", r.State, r.DryRunState, r.Warnings)
		}
		if calls := en.fake.Calls(); !slices.Equal(calls, []string{"a.run", "a.test"}) {
			t.Errorf("calls %v, want the run without a dry run", calls)
		}
	})
	t.Run("no warning without the wish", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo a")}})
		if r := en.request("act", nil); slices.Contains(r.Warnings, action.WarnNoDryRun) {
			t.Errorf("warnings %q", r.Warnings)
		}
	})
}

// Only the parts that opted in run; the plan says why the others did not.
func TestDryRunRunsOnlyPartsWithOptIn(t *testing.T) {
	en := newEnv(t, nil)
	off := part("c", action.Safe, "echo c")
	off.DryRun = new(false)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Safe, "echo plan-a"), part("b", action.Safe, "echo b"), off}})
	_, r := requestDryRun(t, en)
	if calls := en.fake.Calls(); !slices.Equal(calls, []string{"a.dryrun"}) {
		t.Errorf("calls %v, want only a.dryrun", calls)
	}
	if r.State != store.StatePendingApproval || r.DryRunState != "done" {
		t.Errorf("run %s, dry run %q", r.State, r.DryRunState)
	}
	for _, want := range []string{"plan-a", "== b: not executed in dry run (no dry_run: true)\n", "== c: not executed in dry run (dry_run: false)\n"} {
		if !strings.Contains(r.DryRunResult, want) {
			t.Errorf("plan lacks %q:\n%s", want, r.DryRunResult)
		}
	}
	if slices.Contains(r.Warnings, action.WarnNoDryRun) {
		t.Errorf("warnings %q although a dry run ran", r.Warnings)
	}
}

// The button and the API start a dry run only when a part opted in. A refusal
// leaves no trace.
func TestStartDryRunNeedsOptIn(t *testing.T) {
	for name, p := range map[string]action.Part{"without": part("a", action.Safe, "echo a"), "with": dryPart("a", action.Safe, "echo a")} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, nil)
			c, err := en.e.SubmitAdhoc(t.Context(), bot, &action.Submission{Title: "x", Reason: "r", DryRun: true, Parts: []action.Part{p}})
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(c.Warnings, action.WarnNoDryRun) {
				t.Errorf("ad-hoc run with the warning for fixed actions: %q", c.Warnings)
			}
			err = en.e.StartDryRun(t.Context(), c.Run.ID, approver)
			en.e.Wait()
			calls, state, started := en.fake.Calls(), en.dryRunState(c.Run.ID), slices.Contains(en.auditEvents(c.Run.ID), "dry_run_started")
			if p.DryRunEnabled() {
				if err != nil || !slices.Equal(calls, []string{"a.dryrun"}) || state != "done" || !started {
					t.Errorf("StartDryRun() = %v, calls %v, dry run %q, audit %v", err, calls, state, started)
				}
				return
			}
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no part of this run has dry_run: true") {
				t.Errorf("StartDryRun() = %v, want a conflict that names the reason", err)
			}
			if len(calls) != 0 || state != "" || started {
				t.Errorf("calls %v, dry run %q, audit dry_run_started %v; want nothing", calls, state, started)
			}
			if got := en.state(c.Run.ID); got != store.StatePendingApproval {
				t.Errorf("run %s, want it still waiting", got)
			}
		})
	}
}

// An approval from before dry_run became opt-in stays valid: the binding
// hashes are the ones that 1.2.1 computed for the same actions (parts without
// the key). verify and the plan of the remaining revert compute them again.
func TestDryRunOptInKeepsApprovedRuns(t *testing.T) {
	t.Run("approved run", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
		r := en.finishedRun("act")
		if r.BindingHash != "df633be6d5bc2a67d692b966660814a08ccb7a038486d28e5e670a3e3e0b8095" {
			t.Errorf("binding hash %s is not the one of 1.2.1", r.BindingHash)
		}
		if r.State != store.StateSucceeded {
			t.Errorf("run %s (%s)", r.State, r.Message)
		}
	})
	t.Run("remaining revert", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addHaltingAction()
		r := en.finishedRun("halts")
		if r.State != store.StateHalted || r.BindingHash != "e3ed88c10abfe9177cf4110eb7564f7bfe468facedaa36631a65237665a5b8e4" {
			t.Errorf("run %s, binding hash %s; want halted and the hash of 1.2.1", r.State, r.BindingHash)
		}
		plan := en.e.RemainingRevert(r)
		if plan.Blocked != "" || !plan.Available() {
			t.Fatalf("the remaining revert is blocked: %+v", plan)
		}
		if err := en.startRevert(r.ID, plan.Plan); err != nil {
			t.Fatal(err)
		}
		if r = en.waitFinal(r.ID); r.State != store.StateHaltedReverted {
			t.Errorf("run %s (%s)", r.State, r.Message)
		}
	})
}
