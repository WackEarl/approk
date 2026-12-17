package engine

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// loosePattern is a pattern that a release before the strict check let
// through for approval: none: it takes everything but ; (Vikunja #412).
const loosePattern = `^[^;]+$`

// storeVersion records a version of a saved action as an earlier release
// stored it: it passed Validate then and has not been looked at since, so it
// is inserted without the check of this release. With activate it is the
// active version, else a pending submission.
func (en *env) storeVersion(id, approval, pattern string, activate bool) *store.SavedVersion {
	en.t.Helper()
	a := action.Action{Kind: action.KindFixed, ID: id, Title: "saved " + id,
		Params: []action.Param{{Name: "x", Type: "string", Pattern: pattern}},
		Parts:  []action.Part{part("a", action.Safe, "exit 0")}}
	// Validate fills the defaults; the approval is set afterwards, because
	// this release refuses the combination.
	if _, err := action.Validate(&a, en.e.opts); err != nil {
		en.t.Fatal(err)
	}
	a.Approval = approval
	a.Version = action.Version(&a)
	def, err := json.Marshal(&a)
	if err != nil {
		en.t.Fatal(err)
	}
	v := &store.SavedVersion{ID: ulid.New(), ActionID: id, Definition: string(def), CodeHash: action.CodeHash(&a),
		Version: a.Version, ExpiresAt: time.Now().Add(time.Hour)}
	if err := en.st.CreateSavedVersion(en.t.Context(), v); err != nil {
		en.t.Fatal(err)
	}
	if activate {
		if err := en.st.ActivateSavedVersion(en.t.Context(), v.ID, "user:alice"); err != nil {
			en.t.Fatal(err)
		}
	}
	got, err := en.st.SavedVersionByID(en.t.Context(), v.ID)
	if err != nil {
		en.t.Fatal(err)
	}
	return got
}

func (en *env) countAudit(event string) int {
	n := 0
	for _, e := range en.auditEvents("") {
		if e == event {
			n++
		}
	}
	return n
}

func loadedErr(c *Catalog, id string) error {
	for _, l := range c.Loaded {
		if l.Path == "saved:"+id {
			return l.Err
		}
	}
	return errors.New("not loaded")
}

// A saved action with approval: none whose pattern the check of an earlier
// release accepted does not stay active after an upgrade: it is not offered,
// reported like a YAML file that does not validate, and audited. Saved actions
// that pass, and saved actions that need an approval, are not touched.
func TestSavedApprovalNoneIsCheckedAgainWhenLoaded(t *testing.T) {
	en := newEnv(t, nil)
	en.storeVersion("old-none", action.ApprovalNone, loosePattern, true)
	en.storeVersion("ok-none", action.ApprovalNone, `^[a-z]{1,8}$`, true)
	en.storeVersion("loose-required", action.ApprovalRequired, loosePattern, true)
	c, err := en.e.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Actions["old-none"]; ok {
		t.Fatal("saved action with approval: none and a refused pattern is in the catalog")
	}
	err = loadedErr(c, "old-none")
	if err == nil || !strings.Contains(err.Error(), "approval: none needs restricted parameters: x (pattern allows shell metacharacters") {
		t.Fatalf("approk validate would say: %v", err)
	}
	for _, id := range []string{"ok-none", "loose-required"} {
		if c.Actions[id] == nil || loadedErr(c, id) != nil {
			t.Errorf("%s: %v, in catalog: %v", id, loadedErr(c, id), c.Actions[id] != nil)
		}
	}
	if c.Saved["old-none"] == nil || c.Saved["old-none"].State != store.SavedActive {
		t.Fatalf("the stored state is not changed: %+v", c.Saved["old-none"])
	}

	// It cannot be requested, and the value that the pattern let through
	// does not run without anybody looking.
	if _, err := en.e.RequestFixed(t.Context(), bot, "old-none", map[string]any{"x": "a|b $(id)"}, "", "", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("request of the refused action: %v", err)
	}
	if len(en.fake.Calls()) != 0 {
		t.Fatalf("something ran: %v", en.fake.Calls())
	}
	// The others work as before: no approval for ok-none, one for the other.
	if r, err := en.e.RequestFixed(t.Context(), bot, "ok-none", map[string]any{"x": "abc"}, "", "", false); err != nil || r.Run.State == store.StatePendingApproval {
		t.Fatalf("ok-none: %v %+v", err, r)
	}
	if r, err := en.e.RequestFixed(t.Context(), bot, "loose-required", map[string]any{"x": "a|b"}, "", "", false); err != nil || r.Run.State != store.StatePendingApproval {
		t.Fatalf("loose-required: %v %+v", err, r)
	}

	// One audit entry for the change, not one per build of the catalog.
	if n := en.countAudit("saved_action_refused"); n != 1 {
		t.Fatalf("saved_action_refused written %d times after the first load, want 1", n)
	}
	for range 3 {
		if _, err := en.e.Reload(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := en.countAudit("saved_action_refused"); n != 1 {
		t.Fatalf("saved_action_refused written %d times after more builds, want 1", n)
	}
	// A start is a new process with no earlier catalog: the entry is written
	// again, so a log of the start shows it.
	en.reopen()
	if n := en.countAudit("saved_action_refused"); n != 2 {
		t.Fatalf("saved_action_refused written %d times after a restart, want 2", n)
	}
	if _, ok := en.e.Catalog().Actions["old-none"]; ok {
		t.Fatal("saved action is back after a restart")
	}
}

// The entry names the action and the version, with the reason. A second
// action that is refused for the same reason has its own entry.
func TestSavedApprovalNoneRefusalIsAudited(t *testing.T) {
	en := newEnv(t, nil)
	en.storeVersion("old-none", action.ApprovalNone, loosePattern, true)
	if _, err := en.e.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	en.storeVersion("old-none-too", action.ApprovalNone, loosePattern, true)
	if _, err := en.e.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := en.countAudit("saved_action_refused"); n != 2 {
		t.Fatalf("saved_action_refused written %d times for two actions, want 2", n)
	}
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.Event == "saved_action_refused" && e.ActionID == "old-none" {
			if e.Actor != "system" || !strings.Contains(e.Details, "version 1: validation failed: approval: none needs restricted parameters: x") {
				t.Fatalf("entry: %+v", e)
			}
			return
		}
	}
	t.Fatal("no saved_action_refused entry")
}

// A disabled saved action is not audited, and nobody can start it anyway; when
// it is enabled again the check applies.
func TestSavedApprovalNoneDisabledIsCheckedWhenEnabled(t *testing.T) {
	en := newEnv(t, nil)
	en.storeVersion("old-none", action.ApprovalNone, loosePattern, true)
	if err := en.e.SetSavedState(t.Context(), "old-none", store.SavedDisabled, approver); err != nil {
		t.Fatal(err)
	}
	before := en.countAudit("saved_action_refused")
	if err := loadedErr(en.e.Catalog(), "old-none"); err != nil {
		t.Fatalf("disabled action reported: %v", err)
	}
	if err := en.e.SetSavedState(t.Context(), "old-none", store.SavedActive, approver); err != nil {
		t.Fatal(err)
	}
	if _, ok := en.e.Catalog().Actions["old-none"]; ok || loadedErr(en.e.Catalog(), "old-none") == nil {
		t.Fatal("enabling brought a refused version back")
	}
	if n := en.countAudit("saved_action_refused"); n != before+1 {
		t.Fatalf("audit entries %d, want %d", n, before+1)
	}
}

// A run that waits for its turn when the upgrade happens does not start on a
// version that is refused now. The audit entry is not hash_mismatch.
func TestSavedApprovalNoneIsCheckedAgainBeforeARunStarts(t *testing.T) {
	en := newEnv(t, nil)
	old := en.storeVersion("old-none", action.ApprovalNone, loosePattern, true)
	ok := en.storeVersion("ok-none", action.ApprovalNone, `^[a-z]{1,8}$`, true)
	loose := en.storeVersion("loose-required", action.ApprovalRequired, loosePattern, true)
	err := en.e.checkSavedPin(t.Context(), "old-none", old.VersionNo, old.CodeHash, old.Version, true)
	if _, isValidation := errors.AsType[*action.ValidationError](err); !isValidation || pinEvent(err) != "saved_action_refused" {
		t.Fatalf("refused version: %v (%s)", err, pinEvent(err))
	}
	// The same for a pinned run of that version (requireActive false).
	if err := en.e.checkSavedPin(t.Context(), "old-none", old.VersionNo, old.CodeHash, old.Version, false); err == nil {
		t.Fatal("a pinned run of the refused version may start")
	}
	for _, v := range []*store.SavedVersion{ok, loose} {
		if err := en.e.checkSavedPin(t.Context(), v.ActionID, v.VersionNo, v.CodeHash, v.Version, true); err != nil {
			t.Errorf("%s: %v", v.ActionID, err)
		}
	}
	if pinEvent(errors.New("code hash differs from the reviewed version")) != "hash_mismatch" {
		t.Fatal("a real hash mismatch is not hash_mismatch any more")
	}
}

// A submission that was waiting for review when the upgrade happened cannot be
// approved: it would be active and not offered at once.
func TestApproveSubmissionRefusesWhatTheCheckRefusesNow(t *testing.T) {
	en := newEnv(t, nil)
	v := en.storeVersion("old-none", action.ApprovalNone, loosePattern, false)
	err := en.e.ApproveSubmission(t.Context(), v.ID, approver, "")
	if _, isValidation := errors.AsType[*action.ValidationError](err); !isValidation || !strings.Contains(err.Error(), "approval: none needs restricted parameters") {
		t.Fatalf("approve: %v", err)
	}
	if got, _ := en.st.SavedVersionByID(t.Context(), v.ID); got.State != store.VersionPending {
		t.Fatalf("the version is %s, want it still pending", got.State)
	}
	if _, ok := en.e.Catalog().Actions["old-none"]; ok {
		t.Fatal("refused submission is in the catalog")
	}
	if n := en.countAudit("validation_failed"); n != 1 {
		t.Fatalf("validation_failed written %d times, want 1", n)
	}
	// The same version with the approval that it needs is approved as before.
	w := en.storeVersion("old-req", action.ApprovalRequired, loosePattern, false)
	if err := en.e.ApproveSubmission(t.Context(), w.ID, approver, ""); err != nil {
		t.Fatalf("approval: required: %v", err)
	}
}

// The way out: a new version with a restricted pattern, stored and reviewed as
// usual, brings the action back.
func TestSavedApprovalNoneComesBackWithATightenedVersion(t *testing.T) {
	en := newEnv(t, nil)
	en.storeVersion("old-none", action.ApprovalNone, loosePattern, true)
	if _, err := en.e.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	fixed := []byte(`id: old-none
title: Old
approval: none
params:
  - name: x
    type: string
    pattern: "^[a-z]{1,8}$"
parts:
  - id: a
    title: a
    purpose: p
    category: safe
    executor: fake
    language: bash
    code: "# --- a ---\necho a"
    test: { run: "true" }
`)
	v, _, err := en.e.SubmitAction(t.Context(), bot, fixed)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	c := en.e.Catalog()
	if a := c.Actions["old-none"]; a == nil || a.VersionNo != 2 || loadedErr(c, "old-none") != nil {
		t.Fatalf("after the new version: %+v, %v", c.Actions["old-none"], loadedErr(c, "old-none"))
	}
	if r, err := en.e.RequestFixed(t.Context(), bot, "old-none", map[string]any{"x": "abc"}, "", "", false); err != nil || r.Run.State == store.StatePendingApproval {
		t.Fatalf("request: %v %+v", err, r)
	}
}
