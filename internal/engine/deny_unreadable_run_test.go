package engine

import (
	"slices"
	"testing"

	"github.com/WackEarl/approk/internal/action"
)

// A run that cannot be read after its approval was closed must not panic
// the denial (A7): the audit entry is written without an action id.
func TestDenyWithUnreadableRunDoesNotPanic(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Reversible, "echo a")}})
	r := en.request("act", nil)
	ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The run vanishes in the same transaction that closes its approval.
	if _, err := openSide(t, en).Exec(`CREATE TRIGGER vanish AFTER UPDATE OF state ON runs WHEN NEW.state = 'denied' BEGIN DELETE FROM runs WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	if err := en.e.Deny(t.Context(), ap.ID, approver, "no"); err != nil {
		t.Fatalf("Deny() = %v", err)
	}
	if !slices.Contains(en.auditEvents(r.ID), "denied") {
		t.Errorf("no denied audit entry: %v", en.auditEvents(r.ID))
	}
}
