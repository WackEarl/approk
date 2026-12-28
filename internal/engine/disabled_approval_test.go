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
	"gopkg.in/yaml.v3"
)

// lockedPart is a part that takes the lock "container:web".
func lockedPart(code string) action.Part {
	p := part("a", action.Safe, code)
	p.Targets = []string{"container:web"}
	return p
}

// blockCase makes an action unavailable after a run of it was requested.
type blockCase struct {
	name string
	// setup creates the action id "act" and returns what makes it unavailable.
	setup func(en *env, p action.Part) (block func())
	want  string // text of the refusal
}

func blockCases() []blockCase {
	return []blockCase{
		{"saved action disabled", func(en *env, p action.Part) func() {
			en.saveAction("act", p)
			return func() { en.setSaved("act", store.SavedDisabled) }
		}, "disabled"},
		{"saved action deleted", func(en *env, p action.Part) func() {
			en.saveAction("act", p)
			return func() { en.setSaved("act", store.SavedDeleted) }
		}, "deleted"},
		// The state is changed in the store only, as another process or a
		// competing request does: nothing closes the open approvals, so the
		// checks before approve, open, dry run and start are what stops it.
		{"saved action disabled in the store only", func(en *env, p action.Part) func() {
			en.saveAction("act", p)
			return func() { en.storeSaved("act", store.SavedDisabled) }
		}, "disabled"},
		{"saved action deleted in the store only", func(en *env, p action.Part) func() {
			en.saveAction("act", p)
			return func() { en.storeSaved("act", store.SavedDeleted) }
		}, "deleted"},
		{"yaml action approval disabled", func(en *env, p action.Part) func() {
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
			return func() {
				en.addAction(action.Action{ID: "act", Title: "t", Approval: action.ApprovalDisabled, Parts: []action.Part{p}})
			}
		}, "disabled"},
		{"yaml action file deleted", func(en *env, p action.Part) func() {
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
			return func() { en.removeAction("act") }
		}, "was removed"},
	}
}

// removeAction deletes the YAML file of an action and reloads the catalog.
func (en *env) removeAction(id string) {
	en.t.Helper()
	if err := os.Remove(en.actionFile(id)); err != nil {
		en.t.Fatal(err)
	}
	en.reload()
}

// breakAction makes the YAML file of an action invalid and reloads.
func (en *env) breakAction(id string) {
	en.t.Helper()
	if err := os.WriteFile(en.actionFile(id), []byte("id: ["), 0o600); err != nil {
		en.t.Fatal(err)
	}
	en.reload()
}

func (en *env) actionFile(id string) string {
	return filepath.Join(en.cfg.Paths.Actions, id+".yaml")
}

func (en *env) reload() {
	en.t.Helper()
	if _, err := en.e.Reload(en.t.Context()); err != nil {
		en.t.Fatal(err)
	}
}

// requireStaleRemoved checks that the decision on r was refused because its
// action is gone: run and approval are stale and no script ran.
func requireStaleRemoved(t *testing.T, en *env, runID string, err error) {
	t.Helper()
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "was removed") {
		t.Fatalf("%v, want a conflict that says the action was removed", err)
	}
	en.e.Wait()
	if got, _ := en.st.GetRun(t.Context(), runID); got.State != store.StateStale || !strings.Contains(got.Message, "was removed") {
		t.Errorf("run %s %q, want stale", got.State, got.Message)
	}
	if ap, _ := en.st.ApprovalByRun(t.Context(), runID); ap.State != store.StateStale {
		t.Errorf("approval %s, want stale", ap.State)
	}
	if calls := en.fake.Calls(); len(calls) != 0 {
		t.Fatalf("script ran: %v", calls)
	}
}

// A pending approval of a YAML action whose file is deleted or no longer
// valid cannot be given.
func TestRemovedYAMLActionIsNotApproved(t *testing.T) {
	for name, remove := range map[string]func(*env, string){
		"file deleted": (*env).removeAction,
		"file invalid": (*env).breakAction,
	} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, nil)
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
			r := en.request("act", nil)
			remove(en, "act")
			requireStaleRemoved(t, en, r.ID, en.approve(r.ID, ApprovalInput{}))
		})
	}
}

// The start of approk closes the open approval of a removed action.
func TestRemovedYAMLActionClosedAtStart(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	if err := os.Remove(en.actionFile("act")); err != nil {
		t.Fatal(err)
	}
	en.close()
	en.open()
	if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != store.StateStale || !strings.Contains(got.Message, "was removed") {
		t.Errorf("run %s %q, want stale", got.State, got.Message)
	}
}

// A reload alone closes nothing: a file that is back before the decision
// leaves the request approvable.
func TestRemovedYAMLActionRestoredBeforeDecision(t *testing.T) {
	en := newEnv(t, nil)
	a := action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}}
	en.addAction(a)
	r := en.request("act", nil)
	en.removeAction("act")
	en.addAction(a)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(r.ID); got.State != store.StateSucceeded {
		t.Fatalf("run %s %q", got.State, got.Message)
	}
}

// A saved action that takes the ID of a removed YAML action does not revive
// the approval of the YAML action.
func TestRemovedYAMLActionReplacedBySaved(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	en.removeAction("act")
	en.saveAction("act", part("a", action.Safe, "exit 0"))
	if c := en.e.Catalog().Actions["act"]; c == nil || c.Source != action.SourceSaved {
		t.Fatalf("catalog entry %+v, want the saved action", c)
	}
	requireStaleRemoved(t, en, r.ID, en.approve(r.ID, ApprovalInput{}))
}

// An approved run that still waits halts when its action is removed.
func TestRemovedYAMLActionQueuedRunHalts(t *testing.T) {
	en := newEnv(t, nil)
	en.cfg.Locks.WaitTimeout = action.Duration(time.Minute)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{lockedPart("exit 0")}})
	r := en.request("act", nil)
	if holder, err := en.st.TryLock(t.Context(), "holder", []string{"container:web"}); err != nil || holder != "" {
		t.Fatal(holder, err)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.removeAction("act")
	if err := en.st.Unlock(t.Context(), "holder"); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(r.ID); got.State != store.StateHalted || !strings.Contains(got.Message, "was removed") {
		t.Fatalf("run %s %q, want halted", got.State, got.Message)
	}
	if calls := en.fake.Calls(); len(calls) != 0 {
		t.Fatalf("script ran: %v", calls)
	}
}

// An ad-hoc run has no catalog entry and is not affected.
func TestRemovedYAMLActionLeavesAdhocRunsAlone(t *testing.T) {
	en := newEnv(t, nil)
	c, err := en.e.SubmitAdhoc(t.Context(), bot, &action.Submission{Title: "x", Reason: "r", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(c.Run.ID); got.State != store.StateSucceeded {
		t.Fatalf("ad-hoc: run %s %q", got.State, got.Message)
	}
}

// saveAction stores and activates a saved action with one part.
func (en *env) saveAction(id string, p action.Part) {
	en.t.Helper()
	b, err := yaml.Marshal(action.Action{ID: id, Title: "saved " + id, Parts: []action.Part{p}})
	if err != nil {
		en.t.Fatal(err)
	}
	v, _, err := en.e.SubmitAction(en.t.Context(), bot, b)
	if err != nil {
		en.t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(en.t.Context(), v.ID, approver, ""); err != nil {
		en.t.Fatal(err)
	}
}

func (en *env) setSaved(id, state string) {
	en.t.Helper()
	if err := en.e.SetSavedState(en.t.Context(), id, state, approver); err != nil {
		en.t.Fatal(err)
	}
}

// A1: an action that is disabled or deleted while a run of it waits for the
// decision must not start when a human approves it afterwards.
func TestApproveRefusedWhenActionWasDisabledSinceTheRequest(t *testing.T) {
	for _, tc := range blockCases() {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, nil)
			block := tc.setup(en, part("a", action.Safe, "exit 0"))
			r := en.request("act", nil)
			if r.State != store.StatePendingApproval {
				t.Fatalf("state %s", r.State)
			}
			block()
			err := en.approve(r.ID, ApprovalInput{})
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("approve: %v, want a conflict that says %q", err, tc.want)
			}
			en.e.Wait()
			got, _ := en.st.GetRun(t.Context(), r.ID)
			if got.State != store.StateStale || !strings.Contains(got.Message, tc.want) {
				t.Errorf("run %s %q, want stale", got.State, got.Message)
			}
			if ap, _ := en.st.ApprovalByRun(t.Context(), r.ID); ap.State != store.StateStale {
				t.Errorf("approval %s, want stale", ap.State)
			}
			if calls := en.fake.Calls(); len(calls) != 0 {
				t.Fatalf("script ran: %v", calls)
			}
			if ev := en.auditEvents(r.ID); !slices.Contains(ev, "approval_stale") || slices.Contains(ev, "approved") {
				t.Errorf("audit %v", ev)
			}
		})
	}
}

// A1: opening the approval (CheckApproval) and starting a manual dry run
// refuse an action that was disabled or deleted since the request.
func TestCheckApprovalAndDryRunRefuseUnavailableAction(t *testing.T) {
	for _, tc := range blockCases() {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, nil)
			block := tc.setup(en, dryPart("a", action.Safe, "exit 0"))
			dry := en.request("act", map[string]any{})
			ap, _ := en.st.ApprovalByRun(t.Context(), dry.ID)
			if err := en.e.CheckApproval(t.Context(), ap.ID); err != nil {
				t.Fatalf("enabled action: %v", err)
			}
			block()
			err := en.e.StartDryRun(t.Context(), dry.ID, approver)
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("dry run: %v", err)
			}
			en.e.Wait()
			if calls := en.fake.Calls(); len(calls) != 0 {
				t.Fatalf("script ran: %v", calls)
			}
			if got, _ := en.st.GetRun(t.Context(), dry.ID); got.State != store.StateStale || got.DryRunState != "" {
				t.Errorf("run %s, dry run %q", got.State, got.DryRunState)
			}
			if err := en.e.CheckApproval(t.Context(), ap.ID); err != nil {
				t.Errorf("closed approval: %v", err)
			}
		})
	}
}

// A1: a run that was approved and waits for a slot or a lock stops when its
// action is disabled or deleted before it starts, and gives its locks back.
func TestQueuedRunStopsWhenActionWasDisabledBeforeItStarts(t *testing.T) {
	for _, tc := range blockCases() {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, nil)
			en.cfg.Locks.WaitTimeout = action.Duration(time.Minute)
			block := tc.setup(en, lockedPart("exit 0"))
			r := en.request("act", nil)
			if holder, err := en.st.TryLock(t.Context(), "holder", []string{"container:web"}); err != nil || holder != "" {
				t.Fatal(holder, err)
			}
			if err := en.approve(r.ID, ApprovalInput{}); err != nil {
				t.Fatal(err)
			}
			block()
			if err := en.st.Unlock(t.Context(), "holder"); err != nil {
				t.Fatal(err)
			}
			got := en.wait(r.ID)
			if got.State != store.StateHalted || !strings.Contains(got.Message, tc.want) {
				t.Fatalf("run %s %q, want halted (%s)", got.State, got.Message, tc.want)
			}
			if calls := en.fake.Calls(); len(calls) != 0 {
				t.Fatalf("script ran: %v", calls)
			}
			if holder, err := en.st.TryLock(t.Context(), "next", []string{"container:web"}); err != nil || holder != "" {
				t.Fatalf("lock still held: %q %v", holder, err)
			}
		})
	}
}

// An action that is still enabled, and an ad-hoc script, are not affected.
func TestEnabledAndAdhocApprovalsStillRun(t *testing.T) {
	en := newEnv(t, nil)
	en.saveAction("act", part("a", action.Safe, "exit 0"))
	en.setSaved("act", store.SavedDisabled)
	en.setSaved("act", store.SavedActive)
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(r.ID); got.State != store.StateSucceeded {
		t.Fatalf("saved action: run %s %q", got.State, got.Message)
	}
	// An ad-hoc run never has a catalog entry; disabled actions do not matter to it.
	en.setSaved("act", store.SavedDisabled)
	c, err := en.e.SubmitAdhoc(t.Context(), bot, &action.Submission{Title: "x", Reason: "r", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(c.Run.ID); got.State != store.StateSucceeded {
		t.Fatalf("ad-hoc: run %s %q", got.State, got.Message)
	}
}

// A revert undoes a finished run: it stays possible when the action was
// disabled afterwards.
func TestRevertOfADisabledActionStillRuns(t *testing.T) {
	en := newEnv(t, nil)
	en.addRevertableAction()
	orig := en.succeededRun()
	en.addAction(action.Action{ID: "act", Title: "Deploy", Approval: action.ApprovalDisabled, Params: []action.Param{
		{Name: "host", Type: "string", Default: "h1"}, {Name: "token", Type: "string", Secret: true, Default: "s3cret-value"},
	}, Parts: revertParts()})
	c, err := en.requestRevert(orig.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.approve(c.Run.ID, ApprovalInput{DoubleConfirm: true}); err != nil {
		t.Fatal(err)
	}
	if got := en.wait(c.Run.ID); got.State != store.StateSucceeded {
		t.Fatalf("revert run %s %q", got.State, got.Message)
	}
}
