package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/lint"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

const looseSavedPattern = `^[^;]+$` // let through by the check of 1.1.0 for approval: none

// storeSaved records an active saved action in the database of the
// configuration, the way an earlier release stored it: it passed Validate
// then, and has not been looked at since. With disabled the action is
// stored as disabled.
func storeSaved(t *testing.T, cfgPath, id, approval, pattern string, disabled bool) {
	t.Helper()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	a := action.Action{Kind: action.KindFixed, ID: id, Title: "saved " + id,
		Params: []action.Param{{Name: "x", Type: "string", Pattern: pattern}},
		Parts: []action.Part{{ID: "a", Title: "a", Purpose: "test a", Category: action.Safe, Executor: "local", Language: "bash",
			Code: "# --- a ---\nexit 0", Test: &action.Script{Run: "exit 0", Retries: 1, Interval: action.Duration(10 * time.Millisecond), Timeout: action.Duration(5 * time.Second)},
			Timeout: action.Duration(5 * time.Second)}}}
	// Validate fills the defaults; the approval is set afterwards, because
	// this release refuses the combination.
	if _, err := action.Validate(&a, cfg.ValidateOptions(lint.Local{})); err != nil {
		t.Fatal(err)
	}
	a.Approval = approval
	a.Version = action.Version(&a)
	def, err := json.Marshal(&a)
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	v := &store.SavedVersion{ID: ulid.New(), ActionID: id, Definition: string(def), CodeHash: action.CodeHash(&a),
		Version: a.Version, ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.CreateSavedVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if err := st.ActivateSavedVersion(t.Context(), v.ID, "user:alice"); err != nil {
		t.Fatal(err)
	}
	if disabled {
		if err := st.SetSavedState(t.Context(), id, store.SavedDisabled); err != nil {
			t.Fatal(err)
		}
	}
}

// dataFiles maps every file below dir to its content.
func dataFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A saved action with approval: none that the check of this release refuses is
// reported by validate like a YAML file that does not validate: FAIL
// saved:<id> and exit 1. An action that passes, an action that needs an
// approval and a disabled action are not. validate reads the database of the
// service and changes nothing in it (Vikunja #412, review of #144).
func TestValidateReportsARefusedSavedAction(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	storeSaved(t, cfg, "old-none", action.ApprovalNone, looseSavedPattern, false)
	storeSaved(t, cfg, "ok-none", action.ApprovalNone, `^[a-z]{1,8}$`, false)
	storeSaved(t, cfg, "loose-required", action.ApprovalRequired, looseSavedPattern, false)
	storeSaved(t, cfg, "off-none", action.ApprovalNone, looseSavedPattern, true)
	before := dataFiles(t, filepath.Join(dir, "data"))

	code, out, e := cli(t, "", "-config", cfg, "validate")
	if code != 1 {
		t.Errorf("validate: exit %d, want 1; stdout %q, stderr %q", code, out, e)
	}
	if !strings.Contains(out, "FAIL saved:old-none: validation failed: approval: none needs restricted parameters: x (pattern allows shell metacharacters") {
		t.Errorf("stdout %q: want FAIL saved:old-none with the reason", out)
	}
	if !strings.Contains(e, "1 action(s) failed validation") {
		t.Errorf("stderr %q: want the count of failed actions", e)
	}
	for _, id := range []string{"ok-none", "loose-required", "off-none"} {
		if !strings.Contains(out, "ok   saved:"+id+" ("+id+")") || strings.Contains(out, "FAIL saved:"+id) {
			t.Errorf("stdout %q: want ok for saved:%s", out, id)
		}
	}
	if strings.Contains(out, "no database") {
		t.Errorf("stdout %q: says there is no database", out)
	}

	// The database of the service is as it was: same files, same bytes, no
	// audit entry, no migration.
	after := dataFiles(t, filepath.Join(dir, "data"))
	if len(after) != len(before) {
		t.Errorf("files of the data directory: %d before, %d after validate", len(before), len(after))
	}
	for p, b := range before {
		if after[p] != b {
			t.Errorf("%s changed by validate", p)
		}
	}
	st, err := store.OpenReadOnly(t.Context(), filepath.Join(dir, "data", "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if es, err := st.SearchAudit(t.Context(), store.AuditFilter{Limit: 10}); err != nil || len(es) != 0 {
		t.Errorf("audit entries after validate: %v %v", es, err)
	}
}

// Without a database (a configuration that is checked before the first start,
// or on another machine) validate says that the saved actions were not
// looked at, and does not create a database or the data directory.
func TestValidateWithoutADatabaseSaysSavedActionsWereNotChecked(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	code, out, e := cli(t, "", "-config", cfg, "validate")
	if code != 0 || !strings.Contains(out, "note: no database at "+filepath.Join(dir, "data", "approk.db")+", saved actions were not checked") {
		t.Errorf("validate: exit %d, stdout %q, stderr %q", code, out, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); !os.IsNotExist(err) {
		t.Errorf("validate created the data directory: %v", err)
	}
}

// A YAML file whose id belongs to a saved action is refused when the service
// loads it; validate says so too, because it reads the same database.
func TestValidateReportsAYamlIdThatBelongsToASavedAction(t *testing.T) {
	cfg, dir := writeConfig(t, "127.0.0.1:0")
	storeSaved(t, cfg, "taken", action.ApprovalRequired, `^[a-z]{1,8}$`, false)
	yml := "id: taken\ntitle: Taken\nparts:\n  - id: a\n    title: a\n    purpose: p\n    category: safe\n    executor: local\n    language: bash\n    code: \"# --- a ---\\nexit 0\"\n    test: { run: \"true\" }\n"
	if err := os.WriteFile(filepath.Join(dir, "actions", "taken.yaml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, e := cli(t, "", "-config", cfg, "validate")
	if code != 1 || !strings.Contains(out, "belongs to a saved action") {
		t.Errorf("validate: exit %d, stdout %q, stderr %q", code, out, e)
	}
}

// validate runs while the service has the database open (docker exec into the
// running container): it sees the saved actions, the service goes on, and the
// files that the service owns stay.
func TestValidateWhileTheServiceHasTheDatabaseOpen(t *testing.T) {
	cfgPath, dir := writeConfig(t, "127.0.0.1:0")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	live, err := openStore(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	storeSaved(t, cfgPath, "old-none", action.ApprovalNone, looseSavedPattern, false)
	db := filepath.Join(dir, "data", "approk.db")
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(db + suffix); err != nil {
			t.Fatalf("the open database has no %s file: %v", suffix, err)
		}
	}
	code, out, e := cli(t, "", "-config", cfgPath, "validate")
	if code != 1 || !strings.Contains(out, "FAIL saved:old-none") {
		t.Errorf("validate: exit %d, stdout %q, stderr %q", code, out, e)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(db + suffix); err != nil {
			t.Errorf("validate removed %s of the open database: %v", suffix, err)
		}
	}
	if err := live.Audit(t.Context(), "system", "after_validate", "", "", ""); err != nil {
		t.Errorf("the service cannot write after validate: %v", err)
	}
}
