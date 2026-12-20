package engine

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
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
	if _, err := en.e.RevokeStanding(t.Context(), "auto", viewer); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if _, err := en.e.RevokeStanding(t.Context(), "auto", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("client: %v", err)
	}
	if _, err := en.e.RevokeStanding(t.Context(), "nope", approver); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if err := en.e.RestoreStanding(t.Context(), "auto", approver, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore without revoke: %v", err)
	}

	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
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

	if err := en.e.RestoreStanding(t.Context(), "auto", approver, ""); err != nil {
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
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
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
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	en.e.Shutdown(time.Second)
	en.open()
	if got := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now()); got != StandingRevoked {
		t.Fatalf("after a restart: %q", got)
	}
	// An action that needs approval has nothing to revoke.
	en.addAction(action.Action{ID: "plain", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	if _, err := en.e.RevokeStanding(t.Context(), "plain", approver); !errors.Is(err, ErrConflict) {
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
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err != nil {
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

// A revocation belongs to one version: A revoked, then B (nobody revoked it),
// then B revoked, then A again: A is still revoked, and restoring A does not
// touch the revocation of B.
func TestRevocationOfAnEarlierVersionHoldsWhenItComesBack(t *testing.T) {
	en := newEnv(t, nil)
	a := standingAction(time.Time{})
	b := a
	b.Title = "version b"
	state := func() string {
		c := en.e.Catalog()
		return c.StandingState(c.Actions["auto"], time.Now())
	}
	en.addAction(a)
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	en.addAction(b)
	if got := state(); got != StandingActive {
		t.Fatalf("B after the revocation of A: %q", got)
	}
	if c := en.e.Catalog(); c.EarlierRevocation(c.Actions["auto"]) == nil {
		t.Fatal("B does not know about the earlier revocation")
	}
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	en.addAction(a)
	if got := state(); got != StandingRevoked {
		t.Fatalf("A is back: %q, want revoked", got)
	}
	if r := en.requestStanding(); r.State != store.StatePendingApproval {
		t.Fatalf("a request for the revoked A: %s", r.State)
	}
	if err := en.e.RestoreStanding(t.Context(), "auto", approver, ""); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != StandingActive {
		t.Fatalf("A restored: %q", got)
	}
	en.addAction(b)
	if got := state(); got != StandingRevoked {
		t.Fatalf("B keeps its own revocation: %q", got)
	}
	// A restart reads both rows.
	en.e.Shutdown(time.Second)
	en.open()
	if got := state(); got != StandingRevoked {
		t.Fatalf("after a restart: %q", got)
	}
}

// A new definition lifts the revocation silently for the caller, so the audit
// log names it (and not for a change that does not lift anything).
func TestRevocationLapseIsAudited(t *testing.T) {
	en := newEnv(t, nil)
	a := standingAction(time.Time{})
	en.addAction(a)
	if slices.Contains(en.auditEvents(""), "standing_revocation_lapsed") {
		t.Fatal("audit entry without a revocation")
	}
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	en.addAction(a) // same version: nothing lapses
	if slices.Contains(en.auditEvents(""), "standing_revocation_lapsed") {
		t.Fatalf("audit entry for an unchanged definition: %v", en.auditEvents(""))
	}
	a.Title = "changed"
	en.addAction(a)
	if !slices.Contains(en.auditEvents(""), "standing_revocation_lapsed") {
		t.Fatalf("no standing_revocation_lapsed: %v", en.auditEvents(""))
	}
}

// A second revocation of the same version records and audits nothing; it is a
// conflict. An action that is changed to approval: required has no standing
// approval left: nothing lapsed there.
func TestRevokeTwiceAndNoLapseWhenApprovalIsRequired(t *testing.T) {
	en := newEnv(t, nil)
	a := standingAction(time.Time{})
	en.addAction(a)
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	count := func(event string) int {
		n := 0
		for _, ev := range en.auditEvents("") {
			if ev == event {
				n++
			}
		}
		return n
	}
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); !errors.Is(err, ErrConflict) {
		t.Fatalf("second revoke: %v", err)
	}
	if n := count("standing_revoked"); n != 1 {
		t.Fatalf("standing_revoked written %d times", n)
	}
	a.Approval = action.ApprovalRequired
	en.addAction(a)
	if count("standing_revocation_lapsed") != 0 {
		t.Fatalf("a lapse for an action that needs approval anyway: %v", en.auditEvents(""))
	}
}

// Restore needs a revocation that is in force: after approval_until nothing is
// left to restore, and a definition that changed since the caller looked is a
// conflict. Revoking a window that has ended is a conflict too.
func TestRestoreStandingNeedsARevocationInForce(t *testing.T) {
	en := newEnv(t, nil)
	a := standingAction(time.Now().Add(1500 * time.Millisecond))
	en.addAction(a)
	version := en.e.Catalog().Actions["auto"].Version
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	if err := en.e.RestoreStanding(t.Context(), "auto", approver, "stale-version"); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong version: %v", err)
	}
	if got := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now()); got != StandingRevoked {
		t.Fatalf("a refused restore changed the state: %q", got)
	}
	time.Sleep(1600 * time.Millisecond) // the window ends while the revocation stays in the table
	before := len(en.auditEvents(""))
	if err := en.e.RestoreStanding(t.Context(), "auto", approver, version); !errors.Is(err, ErrConflict) {
		t.Fatalf("restore of a revocation of an ended window: %v", err)
	}
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); !errors.Is(err, ErrConflict) {
		t.Fatalf("revoke of an ended window: %v", err)
	}
	if got := len(en.auditEvents("")); got != before {
		t.Fatalf("audit entries for refused calls: %v", en.auditEvents(""))
	}
}

// The revocation does not stop a run that was queued before it; the caller
// gets those runs so that it can offer to cancel them.
func TestRevokeStandingReturnsQueuedRuns(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Locks.WaitTimeout = action.Duration(time.Minute) })
	slow := part("a", action.Reversible, "sleep 60s")
	slow.Targets = []string{"container:web"}
	slow.Timeout = action.Duration(2 * time.Minute)
	en.addAction(action.Action{ID: "slow", Title: "t", Parts: []action.Part{slow}})
	a := standingAction(time.Time{})
	a.Parts[0].Targets = []string{"container:web"}
	en.addAction(a)

	r1 := en.request("slow", nil)
	if err := en.approve(r1.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitState(r1.ID, store.StateRunning)
	q := en.requestStanding() // runs without approval, waits for the lock
	en.waitState(q.ID, store.StateQueued)

	runs, err := en.e.RevokeStanding(t.Context(), "auto", approver)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs.Runs) != 1 || runs.Runs[0].ID != q.ID {
		t.Fatalf("queued runs: %+v", runs)
	}
	if got, _ := en.st.GetRun(t.Context(), q.ID); got.State != store.StateQueued {
		t.Fatalf("the revocation touched the queued run: %s", got.State)
	}
	if err := en.e.Cancel(t.Context(), q.ID, "user:alice"); err != nil {
		t.Fatal(err)
	}
	_ = en.e.Cancel(t.Context(), r1.ID, "user:alice")
}

// Requests and a revocation at the same time: every request is decided with
// the state it saw (no approval before, an approval after), and once the
// revocation has returned every request waits for approval.
func TestRevokeStandingWhileRequestsArrive(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(standingAction(time.Time{}))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				c, err := en.e.RequestFixed(t.Context(), bot, "auto", map[string]any{"level": "a"}, "", "", false)
				if err != nil {
					t.Error(err)
					return
				}
				if c.Run.State != store.StatePendingApproval {
					continue // decided before the revocation
				}
				if _, err := en.st.ApprovalByRun(t.Context(), c.Run.ID); err != nil {
					t.Errorf("run %s waits without an approval row: %v", c.Run.ID, err)
				}
			}
		})
	}
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Error(err)
	}
	wg.Wait()
	for range 3 {
		if r := en.requestStanding(); r.State != store.StatePendingApproval {
			t.Fatalf("a request after the revocation: %s", r.State)
		}
	}
}

// A stale request for a revoked action can be requested again (it needs an
// approval); once the standing approval is restored it cannot (run it from
// the action page).
func TestRequestAgainWithAStandingRevocation(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(standingAction(time.Time{}))
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatal(err)
	}
	r := en.requestStanding()
	if r.State != store.StatePendingApproval {
		t.Fatalf("%s", r.State)
	}
	old := staleRun(t, en, iso, r.ID)
	got, err := en.e.RequestAgain(t.Context(), old.ID, approver)
	if err != nil || got.Run.State != store.StatePendingApproval {
		t.Fatalf("again while revoked: %v %+v", err, got)
	}
	if err := en.e.RestoreStanding(t.Context(), "auto", approver, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.RequestAgain(t.Context(), old.ID, approver); !errors.Is(err, ErrConflict) {
		t.Fatalf("again after the restore: %v", err)
	}
}

// With the four-eyes principle one person revokes, but one person cannot
// restore: the standing approval comes back through a new definition.
func TestRestoreStandingRefusedWithFourEyes(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Approvals.MinApprovals = 2 })
	en.addAction(standingAction(time.Time{}))
	if _, err := en.e.RevokeStanding(t.Context(), "auto", approver); err != nil {
		t.Fatalf("one person can revoke: %v", err)
	}
	err := en.e.RestoreStanding(t.Context(), "auto", approver, "")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "min_approvals") {
		t.Fatalf("restore with min_approvals 2: %v", err)
	}
	if got := en.e.Catalog().StandingState(en.e.Catalog().Actions["auto"], time.Now()); got != StandingRevoked {
		t.Fatalf("a refused restore changed the state: %q", got)
	}
	if slices.Contains(en.auditEvents(""), "standing_restored") {
		t.Fatal("audit entry for a refused restore")
	}
	// Back to one approval: the restore works.
	en.cfg.Approvals.MinApprovals = 1
	if err := en.e.RestoreStanding(t.Context(), "auto", approver, ""); err != nil {
		t.Fatalf("restore with min_approvals 1: %v", err)
	}
}
