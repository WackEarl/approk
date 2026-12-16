package engine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

func standingAction(until time.Time) action.Action {
	return action.Action{ID: "auto", Title: "t", Approval: action.ApprovalNone, ApprovalUntil: until,
		Params: []action.Param{{Name: "level", Type: "choice", Values: []string{"a", "b"}}},
		Parts:  []action.Part{part("a", action.Reversible, "exit 0")}}
}

func (en *env) requestStanding() *store.Run {
	en.t.Helper()
	c, err := en.e.RequestFixed(en.t.Context(), bot, "auto", map[string]any{"level": "a"}, "", "", false)
	if err != nil {
		en.t.Fatal(err)
	}
	return c.Run
}

// While approval_until has not passed the action runs without approval; after
// it a request needs an approval again, with the same restricted parameters.
func TestStandingApprovalEndsAtApprovalUntil(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(standingAction(time.Now().Add(700 * time.Millisecond)))
	r := en.requestStanding()
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("inside the window: %s %s", r.State, r.Message)
	}
	if _, err := en.st.ApprovalByRun(t.Context(), r.ID); err == nil {
		t.Fatal("an approval was created inside the window")
	}
	time.Sleep(800 * time.Millisecond)
	r2 := en.requestStanding()
	if r2.State != store.StatePendingApproval {
		t.Fatalf("after the window: %s", r2.State)
	}
	if ap, err := en.st.ApprovalByRun(t.Context(), r2.ID); err != nil || ap.State != "pending" {
		t.Fatalf("no pending approval after the window: %v", err)
	}
	if ev := en.auditEvents(r2.ID); slices.Contains(ev, "run_without_approval") {
		t.Fatalf("%v", ev)
	}
	// The parameters stay restricted.
	if _, err := en.e.RequestFixed(t.Context(), bot, "auto", map[string]any{"level": "zzz"}, "", "", false); err == nil {
		t.Fatal("a value outside the choice list was accepted")
	}
	// A person can still approve it, as any other run.
	if err := en.approve(r2.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if r2 = en.wait(r2.ID); r2.State != store.StateSucceeded {
		t.Fatalf("%s %s", r2.State, r2.Message)
	}
	st := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now())
	if st != StandingExpired {
		t.Fatalf("state %q", st)
	}
}

func TestRevokeAndRestoreStandingApproval(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(standingAction(time.Now().Add(time.Hour)))
	if got := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now()); got != StandingActive {
		t.Fatalf("state %q", got)
	}
	// Only a person with the right role.
	if err := en.e.RevokeStanding(t.Context(), "auto", viewer); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if err := en.e.RevokeStanding(t.Context(), "auto", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("client: %v", err)
	}
	if err := en.e.RevokeStanding(t.Context(), "nope", approver); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if err := en.e.RestoreStanding(t.Context(), "auto", approver); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore without revoke: %v", err)
	}

	if err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	r := en.requestStanding()
	if r.State != store.StatePendingApproval {
		t.Fatalf("after the revocation: %s", r.State)
	}
	if got := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now()); got != StandingRevoked {
		t.Fatalf("state %q", got)
	}
	// The same decision for a run that waits for approval does not change.
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(r.ID)

	if err := en.e.RestoreStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	r = en.requestStanding()
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("after the restore: %s", r.State)
	}
	ev := en.auditEvents("")
	for _, want := range []string{"standing_revoked", "standing_restored"} {
		if !slices.Contains(ev, want) {
			t.Errorf("audit lacks %s: %v", want, ev)
		}
	}
}

// An action without approval_until can be revoked too; a revocation belongs
// to the version it was made for, so a changed definition is a new standing
// approval.
func TestRevocationLapsesWithANewVersion(t *testing.T) {
	en := newEnv(t, nil)
	a := standingAction(time.Time{})
	en.addAction(a)
	if err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	if r := en.requestStanding(); r.State != store.StatePendingApproval {
		t.Fatalf("revoked: %s", r.State)
	}
	a.Title = "changed by whoever maintains the file"
	en.addAction(a)
	if got := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now()); got != StandingActive {
		t.Fatalf("a new version stays revoked: %q", got)
	}
	// The revocation survives a restart of the engine.
	if err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	en.e.Shutdown(time.Second)
	en.open()
	if got := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now()); got != StandingRevoked {
		t.Fatalf("after a restart: %q", got)
	}
	// An action that needs approval has nothing to revoke.
	en.addAction(action.Action{ID: "plain", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	if err := en.e.RevokeStanding(t.Context(), "plain", approver); !errors.Is(err, ErrConflict) {
		t.Fatalf("plain action: %v", err)
	}
}

func submitDef(t *testing.T, until string) []byte {
	t.Helper()
	d := `id: saved-window
title: Saved window
approval: none
`
	if until != "" {
		d += "approval_until: " + until + "\n"
	}
	d += `parts:
  - id: a
    title: a
    purpose: p
    category: safe
    executor: fake
    language: bash
    code: "# --- a ---\necho a"
    test: { run: "true" }
`
	return []byte(d)
}

func TestSavedActionWithApprovalUntil(t *testing.T) {
	en := newEnv(t, nil)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if _, _, err := en.e.SubmitAction(t.Context(), bot, submitDef(t, past)); err == nil || !strings.Contains(err.Error(), "in the past") {
		t.Fatalf("a window in the past: %v", err)
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	v, _, err := en.e.SubmitAction(t.Context(), bot, submitDef(t, future))
	if err != nil {
		t.Fatal(err)
	}
	// The end is part of what the approver reads and approves: another end
	// is another definition and needs its own review.
	other := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	if _, _, err := en.e.SubmitAction(t.Context(), bot, submitDef(t, other)); !errors.Is(err, ErrConflict) {
		t.Fatalf("second open submission: %v", err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver); err != nil {
		t.Fatal(err)
	}
	a := en.e.Catalog().Actions["saved-window"]
	if a == nil || a.ApprovalUntil.IsZero() || a.Approval != action.ApprovalNone {
		t.Fatalf("%+v", a)
	}
	c, err := en.e.RequestFixed(t.Context(), bot, "saved-window", nil, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if r := en.wait(c.Run.ID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
	if got := action.Version(a); got != a.Version {
		t.Fatalf("version of the saved action %s != %s", got, a.Version)
	}
	// The window is in the stored definition; another one differs in Version.
	b := *a
	b.ApprovalUntil = b.ApprovalUntil.Add(time.Hour)
	if action.Version(&b) == a.Version {
		t.Fatal("approval_until is not part of the version")
	}
}
