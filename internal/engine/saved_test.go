package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
	"gopkg.in/yaml.v3"
)

func def(t *testing.T, id, code string) []byte {
	t.Helper()
	b, err := yaml.Marshal(action.Action{ID: id, Title: "saved " + id, Parts: []action.Part{part("a", action.Safe, code)}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSavedActionLifecycle(t *testing.T) {
	en := newEnv(t, nil)
	v1, dedup, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo v1"))
	if err != nil || dedup || v1.VersionNo != 1 || v1.State != store.VersionPending {
		t.Fatalf("%v %v %+v", err, dedup, v1)
	}
	if _, err := en.e.RequestFixed(t.Context(), bot, "saved-one", nil, "", "", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pending submission startable: %v", err)
	}
	again, dedup, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo v1"))
	if err != nil || !dedup || again.ID != v1.ID {
		t.Fatalf("dedup: %v %v", err, dedup)
	}
	if _, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo other")); !errors.Is(err, ErrConflict) {
		t.Fatalf("second open submission: %v", err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v1.ID, viewer, ""); !errors.Is(err, ErrForbidden) {
		t.Fatal("viewer approved submission")
	}
	if err := en.e.ApproveSubmission(t.Context(), v1.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	a := en.e.Catalog().Actions["saved-one"]
	if a == nil || a.Source != action.SourceSaved || a.VersionNo != 1 {
		t.Fatalf("catalog %+v", a)
	}
	r := en.request("saved-one", nil)
	en.approve(r.ID, ApprovalInput{})
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatal(r.State, r.Message)
	}

	// New version: old one stays active until the new one is approved.
	v2, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo v2"))
	if err != nil || v2.VersionNo != 2 {
		t.Fatalf("%v %+v", err, v2)
	}
	if en.e.Catalog().Saved["saved-one"].Pending == nil || en.e.Catalog().Actions["saved-one"].VersionNo != 1 {
		t.Fatal("pending hint or active version wrong")
	}
	if err := en.e.DenySubmission(t.Context(), v2.ID, approver, "nope"); err != nil {
		t.Fatal(err)
	}
	if en.e.Catalog().Actions["saved-one"].VersionNo != 1 {
		t.Fatal("denied version replaced the active one")
	}
	en.cfg.Approvals.TTL = action.Duration(time.Millisecond)
	v3, _, _ := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo v3"))
	time.Sleep(5 * time.Millisecond)
	en.e.ExpireApprovals(t.Context())
	if got, _ := en.st.SavedVersionByID(t.Context(), v3.ID); got.State != store.VersionExpired {
		t.Fatalf("v3 %s", got.State)
	}
	en.cfg.Approvals.TTL = action.Duration(time.Hour)
	v4, _, _ := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo v4"))
	if err := en.e.ApproveSubmission(t.Context(), v4.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	if got := en.e.Catalog().Actions["saved-one"]; got.VersionNo != 4 {
		t.Fatalf("active version %d", got.VersionNo)
	}
	if old, _ := en.st.SavedVersionByID(t.Context(), v1.ID); old.State != store.VersionSuperseded {
		t.Fatalf("v1 %s", old.State)
	}

	// Disable, enable, delete: humans only.
	if err := en.e.SetSavedState(t.Context(), "saved-one", store.SavedDisabled, nil); !errors.Is(err, ErrForbidden) {
		t.Fatal("client disabled a saved action")
	}
	en.e.SetSavedState(t.Context(), "saved-one", store.SavedDisabled, approver)
	if _, err := en.e.RequestFixed(t.Context(), bot, "saved-one", nil, "", "", false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("disabled action startable: %v", err)
	}
	v5, _, _ := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo v5"))
	en.e.ApproveSubmission(t.Context(), v5.ID, approver, "")
	if en.e.Catalog().Saved["saved-one"].State != store.SavedDisabled {
		t.Fatal("new version changed the disabled state")
	}
	en.e.SetSavedState(t.Context(), "saved-one", store.SavedActive, approver)
	en.e.SetSavedState(t.Context(), "saved-one", store.SavedDeleted, approver)
	if _, ok := en.e.Catalog().Actions["saved-one"]; ok {
		t.Fatal("deleted action still listed")
	}
	v6, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-one", "echo v6"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := en.e.Catalog().Actions["saved-one"]; ok {
		t.Fatal("resubmitted deleted action active before review")
	}
	en.e.ApproveSubmission(t.Context(), v6.ID, approver, "")
	if en.e.Catalog().Saved["saved-one"].State != store.SavedActive {
		t.Fatal("reviewed resubmission not active")
	}
	ev := en.auditEvents("")
	for _, want := range []string{"action_submitted", "action_submission_approved", "action_submission_denied", "action_submission_expired", "saved_action_disabled", "saved_action_enabled", "saved_action_deleted"} {
		if !slices.Contains(ev, want) {
			t.Errorf("audit lacks %s", want)
		}
	}
}

func TestSavedActionIDsAreUnique(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "from-yaml", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	if _, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "from-yaml", "echo x")); !errors.Is(err, ErrConflict) {
		t.Fatalf("YAML id accepted: %v", err)
	}
	v, _, _ := en.e.SubmitAction(t.Context(), bot, def(t, "mine", "echo x"))
	en.e.ApproveSubmission(t.Context(), v.ID, approver, "")
	// A YAML file created later with the same id is disabled.
	b, _ := yaml.Marshal(action.Action{ID: "mine", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 9")}})
	os.WriteFile(filepath.Join(en.cfg.Paths.Actions, "mine.yaml"), b, 0o600)
	c, _ := en.e.Reload(t.Context())
	if c.Actions["mine"].Source != action.SourceSaved {
		t.Fatal("YAML file replaced the saved action")
	}
	found := false
	for _, l := range c.Loaded {
		if l.Path == "mine.yaml" && l.Err != nil {
			found = true
		}
	}
	if !found {
		t.Fatal("conflicting YAML file not reported")
	}
}

func TestSavedActionTamperedVersionDoesNotStart(t *testing.T) {
	en := newEnv(t, nil)
	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "pinned", "echo x"))
	if err != nil {
		t.Fatal(err)
	}
	en.e.ApproveSubmission(t.Context(), v.ID, approver, "")
	r := en.request("pinned", nil)
	// Tamper with the stored definition after the review.
	stored, _ := en.st.SavedVersionByID(t.Context(), v.ID)
	var a action.Action
	json.Unmarshal([]byte(stored.Definition), &a)
	a.Parts[0].Code = "# --- a ---\necho evil"
	evil, _ := json.Marshal(a)
	if err := en.st.TamperDefinitionForTest(t.Context(), v.ID, string(evil)); err != nil {
		t.Fatal(err)
	}
	en.approve(r.ID, ApprovalInput{})
	r = en.wait(r.ID)
	if r.State != store.StateHalted || len(en.fake.Calls()) != 0 {
		t.Fatalf("tampered version ran: %s %v", r.State, en.fake.Calls())
	}
	if _, err := en.e.RequestFixed(t.Context(), bot, "pinned", nil, "x", "", false); err == nil {
		t.Fatal("tampered version startable")
	}
	if ev := en.auditEvents(""); !slices.Contains(ev, "hash_mismatch") {
		t.Fatal(ev)
	}
}

func TestSavedSubmissionsSurviveRestart(t *testing.T) {
	en := newEnv(t, nil)
	v, _, _ := en.e.SubmitAction(t.Context(), bot, def(t, "later", "echo x"))
	en.close()
	en.open()
	got, err := en.st.SavedVersionByID(t.Context(), v.ID)
	if err != nil || got.State != store.VersionPending {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
}

func TestSavedApprovalNoneNeedsRestrictedParams(t *testing.T) {
	en := newEnv(t, nil)
	free, _ := yaml.Marshal(action.Action{ID: "auto", Title: "t", Approval: "none",
		Params: []action.Param{{Name: "x", Type: "string"}}, Parts: []action.Part{part("a", action.Irreversible, "exit 0")}})
	if _, _, err := en.e.SubmitAction(t.Context(), bot, free); err == nil {
		t.Fatal("approval none with free text accepted")
	}
	ok, _ := yaml.Marshal(action.Action{ID: "auto", Title: "t", Approval: "none",
		Params: []action.Param{{Name: "x", Type: "choice", Values: []string{"a"}}}, Parts: []action.Part{part("a", action.Irreversible, "exit 0")}})
	v, _, err := en.e.SubmitAction(t.Context(), bot, ok)
	if err != nil {
		t.Fatal(err)
	}
	en.e.ApproveSubmission(t.Context(), v.ID, approver, "")
	c, err := en.e.RequestFixed(t.Context(), bot, "auto", map[string]any{"x": "a"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if r := en.wait(c.Run.ID); r.State != store.StateSucceeded {
		t.Fatal(r.State)
	}
}

func TestSubmitAcceptsJSON(t *testing.T) {
	en := newEnv(t, nil)
	body := `{"id":"json-one","title":"t","parts":[{"id":"a","title":"a","purpose":"p","category":"safe","executor":"fake","language":"bash","code":"echo x"}]}`
	if _, _, err := en.e.SubmitAction(t.Context(), bot, []byte(body)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := en.e.SubmitAction(t.Context(), bot, []byte(`{"id":"x","title":"t","source":"yaml","parts":[]}`)); err == nil {
		t.Fatal("server-only field accepted")
	}
}
