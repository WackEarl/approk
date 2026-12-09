package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// staleRun requests a run, then lets the sandbox configuration change, so the
// open approval goes stale.
func staleRun(t *testing.T, en *env, iso *isoFake, runID string) *store.Run {
	t.Helper()
	ap, err := en.st.ApprovalByRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	iso.set("profile none")
	if err := en.e.CheckApproval(t.Context(), ap.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("check approval: %v", err)
	}
	r, _ := en.st.GetRun(t.Context(), runID)
	if r.State != store.StateStale {
		t.Fatalf("setup: run is %s", r.State)
	}
	return r
}

func paramAction() action.Action {
	return action.Action{ID: "act", Title: "t", Params: []action.Param{
		{Name: "n", Type: "int"}, {Name: "token", Type: "string", Secret: true}, {Name: "mode", Type: "choice", Values: []string{"fast", "slow"}, Default: "fast"}, {Name: "dry", Type: "bool"},
	}, Parts: []action.Part{part("a", action.Reversible, "exit 0")}}
}

func TestRequestAgainCreatesAFreshRequestUnderTheCurrentConfig(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(paramAction())
	c, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": 7, "token": "s3cr3t", "mode": "slow", "dry": true}, "because", "T-1", false)
	if err != nil {
		t.Fatal(err)
	}
	old := staleRun(t, en, iso, c.Run.ID)
	if old.Parts[0].Isolation != "profile workdir" {
		t.Fatalf("setup: %q", old.Parts[0].Isolation)
	}

	got, err := en.e.RequestAgain(t.Context(), old.ID, approver)
	if err != nil {
		t.Fatal(err)
	}
	r := got.Run
	if got.Deduped || r.ID == old.ID {
		t.Fatalf("not a new run: %+v", got)
	}
	// Never started, never approved: it waits for a human like any request.
	if r.State != store.StatePendingApproval || len(en.fake.Calls()) != 0 {
		t.Fatalf("state %s, calls %v", r.State, en.fake.Calls())
	}
	ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
	if err != nil || ap.State != "pending" || ap.DecidedBy != "" {
		t.Fatalf("approval %+v %v", ap, err)
	}
	// Same action, ticket and parameters (the secret one too, sealed again).
	if r.ActionID != "act" || r.Ticket != "T-1" || r.Params["n"] != "7" || r.Params["mode"] != "slow" || r.Params["dry"] != "true" || r.Params["token"] != "***" {
		t.Fatalf("run %+v", r)
	}
	if p, err := en.e.runParams(r); err != nil || p["token"] != "s3cr3t" || p["n"] != "7" {
		t.Fatalf("params %v %v", p, err)
	}
	if !strings.HasPrefix(r.Reason, "because") || !strings.Contains(r.Reason, "requested again from run "+old.ID) {
		t.Fatalf("reason %q", r.Reason)
	}
	// Under the configuration as it is now.
	if r.Parts[0].Isolation != "profile none" {
		t.Fatalf("isolation %q, want the current one", r.Parts[0].Isolation)
	}
	// The requester is the person, the old run is left as it was.
	if r.UserID != approver.ID || r.ClientID != "" {
		t.Errorf("requester %q/%q", r.UserID, r.ClientID)
	}
	if o, _ := en.st.GetRun(t.Context(), old.ID); o.State != store.StateStale {
		t.Errorf("old run is %s", o.State)
	}
	if !slices.Contains(en.auditEvents(r.ID), "requested_again") || !slices.Contains(en.auditEvents(r.ID), "approval_requested") {
		t.Errorf("audit %v", en.auditEvents(r.ID))
	}

	// The new request can be approved and runs; the approval is the human's.
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if done := en.wait(r.ID); done.State != store.StateSucceeded {
		t.Fatalf("%s %s", done.State, done.Message)
	}
}

func TestRequestAgainTwiceGivesTheSameOpenRequest(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(paramAction())
	c, _ := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": 1}, "x", "", false)
	old := staleRun(t, en, iso, c.Run.ID)
	first, err := en.e.RequestAgain(t.Context(), old.ID, approver)
	if err != nil {
		t.Fatal(err)
	}
	second, err := en.e.RequestAgain(t.Context(), old.ID, approver)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Deduped || second.Run.ID != first.Run.ID {
		t.Fatalf("second press: %+v", second)
	}
	runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{States: []string{store.StatePendingApproval}})
	if len(runs) != 1 {
		t.Fatalf("%d open requests", len(runs))
	}
}

func TestRequestAgainOnlyForStaleRunsByApprovers(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(paramAction())
	c, _ := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": 1}, "x", "", false)
	// Not stale yet: pending.
	if _, err := en.e.RequestAgain(t.Context(), c.Run.ID, approver); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending run: %v", err)
	}
	old := staleRun(t, en, iso, c.Run.ID)
	for name, u := range map[string]*store.User{"viewer": viewer, "nobody": nil, "disabled": {Username: "x", Role: "admin", Disabled: true}} {
		if _, err := en.e.RequestAgain(t.Context(), old.ID, u); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := en.e.RequestAgain(t.Context(), "nope", approver); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown run: %v", err)
	}
	// A finished run cannot be requested again either.
	iso.set("profile workdir")
	ok := en.request("act", map[string]any{"n": 2})
	if err := en.approve(ok.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if done := en.wait(ok.ID); done.State != store.StateSucceeded {
		t.Fatal(done.State)
	}
	if _, err := en.e.RequestAgain(t.Context(), ok.ID, approver); !errors.Is(err, ErrConflict) {
		t.Errorf("succeeded run: %v", err)
	}
	runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{})
	if len(runs) != 2 {
		t.Errorf("%d runs, a refused request created one", len(runs))
	}
}

// Whatever the action says now, "Request again" never starts anything: an
// action that needs no approval any more is refused, not run.
func TestRequestAgainNeverRunsWithoutApproval(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(paramAction())
	c, _ := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": 1}, "x", "", false)
	old := staleRun(t, en, iso, c.Run.ID)

	free := paramAction()
	free.Params = []action.Param{{Name: "mode", Type: "choice", Values: []string{"fast", "slow"}, Default: "fast"}}
	free.Approval = action.ApprovalNone
	en.addAction(free)
	if _, err := en.e.RequestAgain(t.Context(), old.ID, approver); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "needs no approval") {
		t.Fatalf("approval none: %v", err)
	}
	disabled := paramAction()
	disabled.Approval = action.ApprovalDisabled
	en.addAction(disabled)
	if _, err := en.e.RequestAgain(t.Context(), old.ID, approver); !errors.Is(err, ErrForbidden) {
		t.Fatalf("disabled: %v", err)
	}
	other := paramAction()
	other.ID = "other"
	en.addAction(other)
	// Removed action: its YAML file is gone.
	if err := removeAction(en, "act"); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.RequestAgain(t.Context(), old.ID, approver); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("removed: %v", err)
	}
	runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{})
	if len(runs) != 1 || len(en.fake.Calls()) != 0 {
		t.Fatalf("%d runs, calls %v", len(runs), en.fake.Calls())
	}
}

func TestRequestAgainOfAdhocScript(t *testing.T) {
	en, iso := newIsoEnv(t)
	sub := &action.Submission{Title: "x", Reason: "r", Ticket: "T-2", Parts: []action.Part{part("a", action.Reversible, "echo hi")}}
	c, err := en.e.SubmitAdhoc(t.Context(), bot, sub)
	if err != nil {
		t.Fatal(err)
	}
	old := staleRun(t, en, iso, c.Run.ID)
	got, err := en.e.RequestAgain(t.Context(), old.ID, approver)
	if err != nil {
		t.Fatal(err)
	}
	r := got.Run
	if r.State != store.StatePendingApproval || r.Kind != action.KindAdhoc || r.ActionID == old.ActionID || r.CodeHash != old.CodeHash || r.Ticket != "T-2" {
		t.Fatalf("%+v (old %+v)", r, old)
	}
	if r.Parts[0].Isolation != "profile none" || len(en.fake.Calls()) != 0 {
		t.Fatalf("isolation %q, calls %v", r.Parts[0].Isolation, en.fake.Calls())
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if done := en.wait(r.ID); done.State != store.StateSucceeded {
		t.Fatalf("%s %s", done.State, done.Message)
	}
}

func TestStaleMessageIsShort(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(paramAction())
	c, _ := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": 1}, "x", "", false)
	old := staleRun(t, en, iso, c.Run.ID)
	const want = "sandbox configuration changed since the request, request the run again"
	if old.Message != want || strings.Count(old.Message, "stale") != 0 {
		t.Fatalf("message %q", old.Message)
	}
	if ap, _ := en.st.ApprovalByRun(t.Context(), old.ID); ap.State != store.StateStale {
		t.Errorf("approval %s", ap.State)
	}
}

// removeAction deletes the YAML file of an action and reloads the catalog.
func removeAction(en *env, id string) error {
	if err := os.Remove(filepath.Join(en.cfg.Paths.Actions, id+".yaml")); err != nil {
		return err
	}
	_, err := en.e.Reload(context.Background())
	return err
}

// Review stage 2, N2: if the action stops needing an approval after "Request
// again" looked at it, creating the request is refused, so nothing runs
// without a human. The check uses the action that would be recorded.
func TestCreateWithMustWaitRefusesAnActionWithoutApproval(t *testing.T) {
	en := newEnv(t, nil)
	free := action.Action{ID: "free", Title: "t", Approval: action.ApprovalNone, Parts: []action.Part{part("a", action.Safe, "exit 0")}}
	en.addAction(free)
	if _, err := en.e.requestFixed(t.Context(), bot, "free", nil, "x", "", false, true); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "needs no approval") {
		t.Fatalf("approval none: %v", err)
	}
	if runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{}); len(runs) != 0 {
		t.Fatalf("%d runs, a refused request created one", len(runs))
	}
	// A normal request of the same action still runs without approval.
	c, err := en.e.RequestFixed(t.Context(), bot, "free", nil, "x", "", false)
	if err != nil || c.Run.State == store.StatePendingApproval {
		t.Fatalf("normal request: %+v %v", c, err)
	}
	en.wait(c.Run.ID)
}
