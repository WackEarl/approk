package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// storeSaved changes the state of a saved action in the store only: the
// engine does not close open approvals or rebuild the catalog, as when another
// process or a competing request does it.
func (en *env) storeSaved(id, state string) {
	en.t.Helper()
	if err := en.st.SetSavedState(en.t.Context(), id, state); err != nil {
		en.t.Fatal(err)
	}
}

// holdLock takes the lock that lockedPart wants, so an approved run waits.
func (en *env) holdLock() {
	en.t.Helper()
	if holder, err := en.st.TryLock(en.t.Context(), "holder", []string{"container:web"}); err != nil || holder != "" {
		en.t.Fatal(holder, err)
	}
}

func (en *env) lockIsFree() bool {
	en.t.Helper()
	holder, err := en.st.TryLock(en.t.Context(), "probe", []string{"container:web"})
	return err == nil && holder == ""
}

// The check that the action is available and the start of the run are two
// steps. A human who disables or deletes the action between them must still
// stop the run: the start itself checks the state (StartRun).
func TestRunDoesNotStartWhenTheActionIsLockedBetweenCheckAndStart(t *testing.T) {
	for _, state := range []string{store.SavedDisabled, store.SavedDeleted} {
		t.Run(state, func(t *testing.T) {
			en := newEnv(t, nil)
			en.saveAction("act", lockedPart("exit 0"))
			r := en.request("act", nil)
			var hookErr error
			en.e.beforeStartRun = func(string) {
				en.e.beforeStartRun = nil
				hookErr = en.e.SetSavedState(t.Context(), "act", state, approver)
			}
			if err := en.approve(r.ID, ApprovalInput{}); err != nil {
				t.Fatal(err)
			}
			got := en.wait(r.ID)
			en.e.Wait()
			if hookErr != nil {
				t.Fatalf("locking the action: %v", hookErr)
			}
			if got.State != store.StateHalted || !strings.Contains(got.Message, "not started") || !strings.Contains(got.Message, state) {
				t.Fatalf("run %s %q, want halted: not started, %s", got.State, got.Message, state)
			}
			if !got.StartedAt.IsZero() {
				t.Errorf("the halted run has a start time %v", got.StartedAt)
			}
			if calls := en.fake.Calls(); len(calls) != 0 {
				t.Fatalf("script ran: %v", calls)
			}
			if ev := en.auditEvents(r.ID); slices.Contains(ev, "run_started") {
				t.Errorf("audit %v has run_started", ev)
			}
			if !en.lockIsFree() {
				t.Error("the locks of the halted run are still held")
			}
		})
	}
}

// An action that is not touched starts as before (the conditional start does
// not refuse a healthy run), and so does an ad-hoc script, which has no saved
// action.
func TestConditionalStartLetsHealthyRunsStart(t *testing.T) {
	en := newEnv(t, nil)
	en.saveAction("act", lockedPart("exit 0"))
	seen := 0
	en.e.beforeStartRun = func(string) { seen++ }
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(r.ID); got.State != store.StateSucceeded || got.StartedAt.IsZero() {
		t.Fatalf("run %s %q", got.State, got.Message)
	}
	if seen != 1 {
		t.Errorf("beforeStartRun called %d times, want 1", seen)
	}
}

// When the state of the saved action cannot be read, the run does not start
// (fail closed): the decision is refused and the approval stays open; a run
// that is already queued halts and gives its locks back.
func TestUnreadableActionStateFailsClosed(t *testing.T) {
	breakState := "ALTER TABLE saved_actions RENAME COLUMN state TO state_x"
	t.Run("approve", func(t *testing.T) {
		en := newEnv(t, nil)
		en.saveAction("act", part("a", action.Safe, "exit 0"))
		r := en.request("act", nil)
		en.execOn(breakState)
		err := en.approve(r.ID, ApprovalInput{})
		if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "could not be checked") {
			t.Fatalf("approve: %v, want a conflict that says the state could not be checked", err)
		}
		en.e.Wait()
		if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StatePendingApproval {
			t.Errorf("run %s, want pending_approval (the approval stays open)", got.State)
		}
		if calls := en.fake.Calls(); len(calls) != 0 {
			t.Fatalf("script ran: %v", calls)
		}
	})
	t.Run("queued run", func(t *testing.T) {
		en := newEnv(t, nil)
		en.cfg.Locks.WaitTimeout = action.Duration(time.Minute)
		en.saveAction("act", lockedPart("exit 0"))
		r := en.request("act", nil)
		en.holdLock()
		if err := en.approve(r.ID, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
		en.execOn(breakState)
		if err := en.st.Unlock(t.Context(), "holder"); err != nil {
			t.Fatal(err)
		}
		got := en.wait(r.ID)
		if got.State != store.StateHalted || !strings.Contains(got.Message, "could not check the state of action act") {
			t.Fatalf("run %s %q, want halted: could not check the state", got.State, got.Message)
		}
		if calls := en.fake.Calls(); len(calls) != 0 {
			t.Fatalf("script ran: %v", calls)
		}
		if !en.lockIsFree() {
			t.Error("the locks of the halted run are still held")
		}
	})
}

// A store that refuses the start itself: nothing runs and the locks are
// released (the run stays queued, as before).
func TestFailedStartUpdateRunsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		save func(en *env)
	}{
		{"saved action", func(en *env) { en.saveAction("act", lockedPart("exit 0")) }},
		{"yaml action", func(en *env) {
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{lockedPart("exit 0")}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, nil)
			tc.save(en)
			r := en.request("act", nil)
			injectFailure(t, en, "fail_start", "BEFORE UPDATE ON runs WHEN NEW.state = 'running'")
			if err := en.approve(r.ID, ApprovalInput{}); err != nil {
				t.Fatal(err)
			}
			en.e.Wait()
			if calls := en.fake.Calls(); len(calls) != 0 {
				t.Fatalf("script ran: %v", calls)
			}
			if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StateQueued {
				t.Errorf("run %s, want queued", got.State)
			}
			if !en.lockIsFree() {
				t.Error("the locks of the run that did not start are still held")
			}
		})
	}
}

// Opening the approval (CheckApproval) alone closes it when the action was
// locked since the request, and the close is complete: the event is sent and
// run.json shows the new state.
func TestCheckApprovalAloneClosesTheApprovalCompletely(t *testing.T) {
	for _, tc := range blockCases() {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, nil)
			block := tc.setup(en, part("a", action.Safe, "exit 0"))
			r := en.request("act", nil)
			ap, _ := en.st.ApprovalByRun(t.Context(), r.ID)
			log := en.events()
			block()
			if err := en.e.CheckApproval(t.Context(), ap.ID); err != nil && !errors.Is(err, ErrConflict) {
				t.Fatalf("CheckApproval: %v", err)
			}
			got, _ := en.st.GetRun(t.Context(), r.ID)
			if got.State != store.StateStale || !strings.Contains(got.Message, tc.want) {
				t.Fatalf("run %s %q, want stale (%s)", got.State, got.Message, tc.want)
			}
			if a, _ := en.st.ApprovalByRun(t.Context(), r.ID); a.State != store.StateStale {
				t.Errorf("approval %s, want stale", a.State)
			}
			evs := log.named(EventRunFinished)
			if len(evs) != 1 || evs[0].RunID != r.ID {
				t.Errorf("events %v, want one %s of the run", evs, EventRunFinished)
			}
			b, err := os.ReadFile(filepath.Join(got.ArchivePath, "run.json"))
			if err != nil || !strings.Contains(string(b), `"state": "stale"`) {
				t.Errorf("run.json does not show the stale state: %v\n%s", err, b)
			}
			if ev := en.auditEvents(r.ID); !slices.Contains(ev, "approval_stale") {
				t.Errorf("audit %v has no approval_stale", ev)
			}
		})
	}
}

// Disabling or deleting a saved action closes its open approvals at once, not
// when somebody opens one: they leave the inbox and the count of open requests.
// The approvals of other actions stay, and enabling the action again does not
// bring a closed one back.
func TestDisablingASavedActionClosesItsOpenApprovals(t *testing.T) {
	for _, state := range []string{store.SavedDisabled, store.SavedDeleted} {
		t.Run(state, func(t *testing.T) {
			en := newEnv(t, nil)
			en.saveAction("act", part("a", action.Safe, "exit 0"))
			en.saveAction("other", part("a", action.Safe, "exit 0"))
			r := en.request("act", nil)
			other := en.request("other", nil)
			log := en.events()
			// The other action is unavailable too (changed in the store only,
			// nothing closed its approval): disabling "act" must still look at
			// the approvals of "act" only.
			en.storeSaved("other", store.SavedDisabled)
			en.setSaved("act", state)

			got, _ := en.st.GetRun(t.Context(), r.ID)
			if got.State != store.StateStale || !strings.Contains(got.Message, state) {
				t.Fatalf("run %s %q, want stale (%s)", got.State, got.Message, state)
			}
			if ap, _ := en.st.ApprovalByRun(t.Context(), r.ID); ap.State != store.StateStale {
				t.Errorf("approval %s, want stale", ap.State)
			}
			if pending, _ := en.st.PendingApprovals(t.Context()); len(pending) != 1 || pending[0].RunID != other.ID {
				t.Errorf("open approvals %v, want only the one of the other action", pending)
			}
			if o, _ := en.st.GetRun(t.Context(), other.ID); o.State != store.StatePendingApproval {
				t.Errorf("the other action's run is %s", o.State)
			}
			if evs := log.named(EventRunFinished); len(evs) != 1 || evs[0].RunID != r.ID {
				t.Errorf("events %v, want one %s of the closed run", evs, EventRunFinished)
			}
			err := en.approve(r.ID, ApprovalInput{})
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), state) {
				t.Errorf("approve: %v, want a conflict that names the reason (%s)", err, state)
			}
			if state == store.SavedDisabled {
				en.setSaved("act", store.SavedActive)
				if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StateStale {
					t.Errorf("enabling the action brought the run back: %s", got.State)
				}
			}
		})
	}
}

// Enabling an action closes nothing.
func TestEnablingASavedActionClosesNothing(t *testing.T) {
	en := newEnv(t, nil)
	en.saveAction("act", part("a", action.Safe, "exit 0"))
	r := en.request("act", nil)
	en.setSaved("act", store.SavedActive)
	if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StatePendingApproval {
		t.Fatalf("run %s, want pending_approval", got.State)
	}
}

// After a restart the open approvals of actions that are unavailable by then
// are closed too (the start of the engine calls staleApprovals for all).
func TestStartClosesApprovalsOfUnavailableActions(t *testing.T) {
	en := newEnv(t, nil)
	en.saveAction("act", part("a", action.Safe, "exit 0"))
	en.saveAction("other", part("a", action.Safe, "exit 0"))
	r := en.request("act", nil)
	other := en.request("other", nil)
	en.storeSaved("act", store.SavedDisabled)
	en.e.staleApprovals(t.Context(), "")
	if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StateStale {
		t.Errorf("run %s, want stale", got.State)
	}
	if o, _ := en.st.GetRun(t.Context(), other.ID); o.State != store.StatePendingApproval {
		t.Errorf("the other action's run is %s", o.State)
	}
}
