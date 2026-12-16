package engine

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// With approvals.min_approvals above 1 nobody restores a standing approval
// alone. The 409 names the way out that fits: a saved action changes through a
// new storage review (which then needs that many approvals), an action from a
// file is changed in its file.
func TestRestoreStandingFourEyesNamesTheWayOutOfASavedAction(t *testing.T) {
	en := newEnv(t, nil)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	v, _, err := en.e.SubmitAction(t.Context(), bot, submitDef(t, future))
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.RevokeStanding(t.Context(), "saved-window", approver); err != nil {
		t.Fatal(err)
	}
	en.cfg.Approvals.MinApprovals = 2
	err = en.e.RestoreStanding(t.Context(), "saved-window", approver, "")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "a new storage review needs 2 approvals") || strings.Contains(err.Error(), "in its file") {
		t.Fatalf("restore of a saved action: %v", err)
	}
}
