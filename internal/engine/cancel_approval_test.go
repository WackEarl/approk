package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// #532: a run that is withdrawn before anyone decided keeps the approval
// state cancelled. Nobody denied it, and the state must not say so.
func TestCancelClosesApprovalAsCancelled(t *testing.T) {
	t.Run("pending_approval", func(t *testing.T) {
		en := newEnv(t, nil)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
		r := en.request("act", nil)
		if err := en.e.Cancel(t.Context(), r.ID, "client:bot"); err != nil {
			t.Fatal(err)
		}
		checkCancelledApproval(t, en, r.ID)
	})
	t.Run("dry_run", func(t *testing.T) {
		en := newEnv(t, nil)
		id := startSleepingDryRun(t, en)
		if err := en.e.Cancel(t.Context(), id, "client:bot"); err != nil {
			t.Fatal(err)
		}
		waitDryRunKilled(t, en)
		checkCancelledApproval(t, en, id)
	})
}

func checkCancelledApproval(t *testing.T, en *env, runID string) {
	t.Helper()
	r, err := en.st.GetRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := en.st.ApprovalByRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != store.StateCancelled {
		t.Errorf("run state %q, want cancelled", r.State)
	}
	if ap.State != "cancelled" {
		t.Errorf("approval state %q, want cancelled", ap.State)
	}
	if ap.DecidedBy != "client:bot" || ap.Comment != "cancelled by client:bot" {
		t.Errorf("decided_by %q, comment %q; want client:bot and %q", ap.DecidedBy, ap.Comment, "cancelled by client:bot")
	}
}

// Negative: Deny still ends as denied for the approval and the run, and a
// cancel of a run that was decided before changes nothing (conflict).
func TestDenyStaysDeniedAndLateCancelLeavesTheApprovalAlone(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}}, Parts: []action.Part{part("a", action.Safe, "exit 0")}})

	r1 := en.request("act", map[string]any{"n": "1"})
	ap1, _ := en.st.ApprovalByRun(t.Context(), r1.ID)
	if err := en.e.Deny(t.Context(), ap1.ID, approver, "no"); err != nil {
		t.Fatal(err)
	}
	r, _ := en.st.GetRun(t.Context(), r1.ID)
	ap, _ := en.st.ApprovalByRun(t.Context(), r1.ID)
	if r.State != store.StateDenied || ap.State != store.StateDenied {
		t.Errorf("after Deny: run %q, approval %q; want denied for both", r.State, ap.State)
	}
	if err := en.e.Cancel(t.Context(), r1.ID, "client:bot"); !errors.Is(err, ErrConflict) {
		t.Errorf("cancel of a denied run: %v, want a conflict", err)
	}
	if ap, _ := en.st.ApprovalByRun(t.Context(), r1.ID); ap.State != store.StateDenied {
		t.Errorf("approval after the refused cancel %q, want denied", ap.State)
	}

	r2 := en.request("act", map[string]any{"n": "2"})
	if err := en.approve(r2.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(r2.ID)
	if err := en.e.Cancel(t.Context(), r2.ID, "client:bot"); !errors.Is(err, ErrConflict) {
		t.Errorf("cancel of a finished run: %v, want a conflict", err)
	}
	if ap, _ := en.st.ApprovalByRun(t.Context(), r2.ID); ap.State != "approved" {
		t.Errorf("approval after the refused cancel %q, want approved", ap.State)
	}
}

// A late approval of a withdrawn run is refused and names cancelled.
func TestLateApprovalOfACancelledRunSaysCancelled(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	if err := en.e.Cancel(t.Context(), r.ID, "client:bot"); err != nil {
		t.Fatal(err)
	}
	err := en.approve(r.ID, ApprovalInput{})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "approval is cancelled") {
		t.Errorf("late approval: %v, want a conflict that says the approval is cancelled", err)
	}
}
