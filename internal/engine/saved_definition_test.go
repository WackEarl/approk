package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
	"gopkg.in/yaml.v3"
)

const secretDefault = "hunter2hunter2"

func withSecretDefault(a *action.Action) {
	a.Params = []action.Param{{Name: "token", Type: "string", Secret: true, Default: secretDefault}}
}

// auditText is every audit entry about an action.
func (en *env) auditText(id string) string {
	en.t.Helper()
	list, err := en.st.SearchAudit(en.t.Context(), store.AuditFilter{ActionID: id, Limit: 100})
	if err != nil {
		en.t.Fatal(err)
	}
	var b strings.Builder
	for _, x := range list {
		b.WriteString(x.Event + " " + x.Details + "\n")
	}
	return b.String()
}

func wantSecretDefaultRefused(t *testing.T, en *env, id string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), `parameter "token": a secret parameter of a submitted action must not have a default`) {
		t.Fatalf("not refused: %v", err)
	}
	audit := en.auditText(id)
	if !strings.Contains(audit, `validation_failed validation failed: parameter "token"`) {
		t.Errorf("the refusal is not in the audit log: %q", audit)
	}
	if strings.Contains(err.Error()+audit, secretDefault) {
		t.Errorf("the value is in a message: %v\n%s", err, audit)
	}
}

// A submission with a default for a secret parameter is refused.
func TestSecretDefaultIsRefusedInASubmission(t *testing.T) {
	en := newEnv(t, nil)
	a := action.Action{ID: "sec", Title: "sec", Parts: []action.Part{part("a", action.Safe, "echo x")}}
	withSecretDefault(&a)
	b, err := yaml.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = en.e.SubmitAction(t.Context(), bot, b)
	wantSecretDefaultRefused(t, en, "sec", err)
	if _, err := en.st.PendingSavedVersion(t.Context(), "sec"); err == nil {
		t.Error("the refused submission is recorded")
	}
}

// An open submission from before the check cannot be approved.
func TestSecretDefaultIsRefusedOnApprove(t *testing.T) {
	en := newEnv(t, nil)
	v := en.storeHiddenVersion("old", action.ApprovalRequired, withSecretDefault, false)
	wantSecretDefaultRefused(t, en, "old", en.e.ApproveSubmission(t.Context(), v.ID, approver, ""))
	if got, err := en.st.SavedVersionByID(t.Context(), v.ID); err != nil || got.State != store.VersionPending {
		t.Errorf("state after the refusal: %+v %v", got, err)
	}
}

// A version that was approved before the check stays offered, can be disabled
// and enabled, and runs.
func TestSecretDefaultOfAnActiveVersionStaysOffered(t *testing.T) {
	en := newEnv(t, nil)
	en.storeHiddenVersion("active", action.ApprovalRequired, withSecretDefault, true)
	if _, err := en.e.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{store.SavedDisabled, store.SavedActive} {
		if err := en.e.SetSavedState(t.Context(), "active", state, approver); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
	}
	if en.e.Catalog().Actions["active"] == nil {
		t.Fatalf("not offered: %v", loadedErr(en.e.Catalog(), "active"))
	}
	r := en.request("active", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatal(r.State, r.Message)
	}
}

// A YAML action of the operator loads, with a warning.
func TestSecretDefaultOfAYAMLActionLoads(t *testing.T) {
	en := newEnv(t, nil)
	a := action.Action{ID: "file", Title: "file", Parts: []action.Part{part("a", action.Safe, "echo x")}}
	withSecretDefault(&a)
	b, err := yaml.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(en.cfg.Paths.Actions, "file.yaml"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := en.e.Reload(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if c.Actions["file"] == nil {
		t.Fatalf("not offered: %v", loadedErr(c, "file"))
	}
	r := en.request("file", nil)
	if !slices.Contains(r.Warnings, `parameter "token": secret with a default, the value is not shown`) {
		t.Errorf("warnings %q", r.Warnings)
	}
}

// Several env values with a hidden character give one audit entry, not one per
// catalog build: the message is the same every time.
func TestHiddenEnvValuesAreRecordedOnce(t *testing.T) {
	en := newEnv(t, nil)
	en.storeHiddenVersion("env", action.ApprovalNone, func(a *action.Action) {
		a.Env = map[string]string{}
		for _, n := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
			a.Env[n] = "x\u200b"
		}
	}, true)
	for range 10 {
		if _, err := en.e.Reload(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if n := en.countAudit("saved_action_refused"); n != 1 {
		t.Fatalf("saved_action_refused written %d times, want 1", n)
	}
}
