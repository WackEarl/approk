package engine

import (
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// The category of a run is the strictest category of its parts as the
// approver confirmed them, not the one that was proposed with the request.
// Before, run.category stayed at the proposed value (for example "reversible"
// for a script that the approver confirmed as irreversible).
func TestRunCategoryFollowsConfirmedCategories(t *testing.T) {
	for _, tc := range []struct {
		name    string
		propose action.Category
		confirm action.Category
	}{
		{"reversible proposal raised to irreversible", action.Reversible, action.Irreversible},
		{"reversible proposal lowered to safe", action.Reversible, action.Safe},
		{"confirmed as proposed", action.Reversible, action.Reversible},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, nil)
			p := part("a", tc.propose, "exit 0")
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
			r := en.request("act", nil)
			if r.Category != string(tc.propose) {
				t.Fatalf("category of the new run = %q, want the proposed %q", r.Category, tc.propose)
			}
			if err := en.approve(r.ID, ApprovalInput{Categories: map[string]action.Category{"a": tc.confirm}, DoubleConfirm: true}); err != nil {
				t.Fatal(err)
			}
			got := en.wait(r.ID)
			if got.State != store.StateSucceeded {
				t.Fatalf("run ended %s: %s", got.State, got.Message)
			}
			if got.Category != string(tc.confirm) {
				t.Errorf("category of the approved run = %q, want the confirmed %q", got.Category, tc.confirm)
			}
		})
	}
}
