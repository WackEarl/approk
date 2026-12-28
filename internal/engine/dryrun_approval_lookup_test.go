package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// When the approval of a run cannot be looked up the run is not started as
// if none was needed (A14): only "not found" means that no approval is
// required.
func TestDryRunEndDoesNotStartTheRunWhenTheApprovalLookupFails(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "sleep 400ms")}})
	c, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(en.fake.Calls(), "a.dryrun") {
		if time.Now().After(deadline) {
			t.Fatal("the dry run did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := openSide(t, en).Exec(`ALTER TABLE approvals RENAME TO approvals_gone`); err != nil {
		t.Fatal(err)
	}
	en.e.Wait()
	if got := en.fake.Calls(); !slices.Equal(got, []string{"a.dryrun"}) {
		t.Errorf("calls = %v: the run was started without its approval being known", got)
	}
	if r, _ := en.st.GetRun(t.Context(), c.Run.ID); r.State == store.StateRunning || r.State == store.StateSucceeded || r.State == store.StateQueued {
		t.Errorf("run state %s", r.State)
	}
}
