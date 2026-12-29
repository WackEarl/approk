package admin

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

func rightsStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func rightsAudit(t *testing.T, st *store.Store) []store.AuditEntry {
	t.Helper()
	es, err := st.SearchAudit(t.Context(), store.AuditFilter{Event: RightsEvent, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func setRights(c RightsChange) func(*store.Permissions) error { return c.Apply }

// The rights change; token, callback, name and dates do not; the audit has
// one entry with the actor and the changes.
func TestUpdateClientPermissions(t *testing.T) {
	st := rightsStore(t)
	ctx := t.Context()
	c, tok, err := CreateClient(ctx, st, "t", "bot", store.Permissions{Actions: []string{"x", "y"}, Cancel: true, AskDecision: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetClientCallback(ctx, c.ID, "https://hooks.example/a", "sealed-secret"); err != nil {
		t.Fatal(err)
	}
	before, _ := st.ClientByID(ctx, c.ID)
	secretBefore, _ := st.ClientCallbackSecret(ctx, c.ID)

	actions := []string{"x", "z"}
	got, changes, err := UpdateClientPermissions(ctx, st, "user:alice", c.ID, setRights(RightsChange{
		Flags: map[string]bool{"ask_decision": false, "review": true, "cancel": true}, Actions: &actions}))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-ask_decision", "+review", "actions+=z", "actions-=y"}
	if !reflect.DeepEqual(changes, want) {
		t.Errorf("changes = %v, want %v", changes, want)
	}
	if !reflect.DeepEqual(got.Permissions, store.Permissions{Actions: []string{"x", "z"}, Cancel: true, Review: true}) {
		t.Errorf("rights now %+v", got.Permissions)
	}

	// Unchanged: token, callback, name and dates.
	after, _ := st.ClientByID(ctx, c.ID)
	secretAfter, _ := st.ClientCallbackSecret(ctx, c.ID)
	if after.TokenPrefix != before.TokenPrefix || after.TokenHash != before.TokenHash || after.CallbackURL != before.CallbackURL || secretAfter != secretBefore ||
		!after.CreatedAt.Equal(before.CreatedAt) || !after.RevokedAt.Equal(before.RevokedAt) || after.Name != before.Name || after.ID != before.ID {
		t.Errorf("client changed beyond its rights:\n%+v\n%+v", before, after)
	}
	if f, err := FindClient(ctx, st, "bot"); err != nil || f.TokenHash != before.TokenHash || tok == "" {
		t.Errorf("the token changed: %v", err)
	}

	// One audit entry, with the actor and the format of the spec.
	es := rightsAudit(t, st)
	if len(es) != 1 || es[0].Actor != "user:alice" || es[0].Details != "client=bot -ask_decision +review actions+=z actions-=y" {
		t.Fatalf("audit %+v", es)
	}
	for _, secret := range []string{tok, before.TokenHash, before.TokenPrefix, "sealed-secret"} {
		if strings.Contains(es[0].Details, secret) {
			t.Errorf("the audit details contain %q", secret)
		}
	}

	// The same change again: nothing changes, nothing is written.
	_, changes, err = UpdateClientPermissions(ctx, st, "user:alice", c.ID, setRights(RightsChange{Flags: map[string]bool{"review": true}}))
	if err != nil || len(changes) != 0 || len(rightsAudit(t, st)) != 1 {
		t.Errorf("unchanged: %v, %v, %d audit entries", changes, err, len(rightsAudit(t, st)))
	}
}

func TestUpdateClientPermissionsRefusals(t *testing.T) {
	st := rightsStore(t)
	ctx := t.Context()
	c, _, _ := CreateClient(ctx, st, "t", "bot", store.Permissions{Actions: []string{"x"}})
	r, _, _ := CreateClient(ctx, st, "t", "gone", store.Permissions{Actions: []string{"x"}})
	if err := RevokeClient(ctx, st, "t", r.ID); err != nil {
		t.Fatal(err)
	}
	auditBefore, _ := st.SearchAudit(ctx, store.AuditFilter{Limit: 100})

	// A revoked client: an error and no change.
	if _, _, err := UpdateClientPermissions(ctx, st, "cli", r.ID, setRights(RightsChange{Flags: map[string]bool{"cancel": true}})); !errors.Is(err, store.ErrClientRevoked) {
		t.Errorf("revoked: %v, want ErrClientRevoked", err)
	}
	if got, _ := st.ClientByID(ctx, r.ID); got.Permissions.Cancel {
		t.Error("the rights of a revoked client changed")
	}
	if _, _, err := UpdateClientPermissions(ctx, st, "cli", "nobody", setRights(RightsChange{Flags: map[string]bool{"cancel": true}})); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown: %v, want ErrNotFound", err)
	}

	for name, ch := range map[string]RightsChange{
		"empty entry":    {Actions: &[]string{"a", " "}},
		"duplicate":      {Actions: &[]string{"a", "b", "a"}},
		"duplicate trim": {Actions: &[]string{"a", " a "}},
		"empty add":      {AddActions: []string{""}},
		"empty remove":   {RemoveActions: []string{""}},
		"unknown right":  {Flags: map[string]bool{"admin": true}},
	} {
		_, _, err := UpdateClientPermissions(ctx, st, "cli", c.ID, setRights(ch))
		if _, ok := errors.AsType[*action.ValidationError](err); !ok {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}
	if got, _ := st.ClientByID(ctx, c.ID); !reflect.DeepEqual(got.Permissions, store.Permissions{Actions: []string{"x"}}) {
		t.Errorf("a refused change wrote: %+v", got.Permissions)
	}
	if auditAfter, _ := st.SearchAudit(ctx, store.AuditFilter{Limit: 100}); len(auditAfter) != len(auditBefore) {
		t.Errorf("a refused change wrote %d audit entries", len(auditAfter)-len(auditBefore))
	}
}

// --add-actions and --remove-actions change single patterns only.
func TestRightsChangeAddAndRemoveActions(t *testing.T) {
	p := store.Permissions{Actions: []string{"x", "y"}, Cancel: true}
	ch := RightsChange{AddActions: []string{"z", "x"}, RemoveActions: []string{"y", "nothere"}}
	if err := ch.Apply(&p); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Actions, []string{"x", "z"}) || !p.Cancel {
		t.Errorf("%+v", p)
	}
	// replacing with an empty list clears it
	empty := []string{}
	if err := (RightsChange{Actions: &empty}).Apply(&p); err != nil || len(p.Actions) != 0 {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestDiffPermissionsSortedAndTruncated(t *testing.T) {
	old := store.Permissions{Actions: []string{"b", "a"}, Cancel: true, SubmitAdhoc: true}
	now := store.Permissions{Actions: []string{"d", "c", "a"}, Review: true, SubmitAdhoc: true, AskDecision: true}
	got := DiffPermissions(old, now)
	if want := []string{"+ask_decision", "-cancel", "+review", "actions+=c,d", "actions-=b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("diff = %v, want %v", got, want)
	}
	if d := DiffPermissions(old, old); len(d) != 0 {
		t.Errorf("no change = %v", d)
	}

	var many []string
	for i := range 200 {
		many = append(many, strings.Repeat("ä", 3)+string(rune('a'+i%26))+strings.Repeat("x", i%7))
	}
	long := RightsDetails("bot", DiffPermissions(store.Permissions{}, store.Permissions{Actions: many}))
	if len(long) > 500 || !strings.HasSuffix(long, "…") || !strings.HasPrefix(long, "client=bot actions+=") {
		t.Errorf("long details: %d bytes, %q", len(long), long[max(0, len(long)-20):])
	}
	if short := RightsDetails("bot", []string{"+cancel"}); short != "client=bot +cancel" {
		t.Errorf("short details = %q", short)
	}
}

func TestParseRightsJSON(t *testing.T) {
	parse := func(s string) (RightsChange, error) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return ParseRightsJSON(m)
	}
	ch, err := parse(`{"ask_decision": false, "actions": ["a"]}`)
	if err != nil || ch.Flags["ask_decision"] || len(ch.Flags) != 1 || ch.Actions == nil || len(*ch.Actions) != 1 {
		t.Errorf("%+v, %v", ch, err)
	}
	for _, bad := range []string{`{}`, `{"nope": true}`, `{"cancel": "yes"}`, `{"cancel": null}`, `{"actions": "a"}`, `{"actions": null}`, `{"name": true}`} {
		if _, err := parse(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// read_all_decisions is off until it is given, for a new client too.
func TestReadAllDecisionsRight(t *testing.T) {
	st := rightsStore(t)
	ctx := t.Context()
	c, _, err := CreateClient(ctx, st, "t", "bot", store.Permissions{AskDecision: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := st.ClientByID(ctx, c.ID); got.Permissions.ReadAllDecisions {
		t.Error("a new client has read_all_decisions")
	}
	for _, on := range []bool{true, false} {
		got, _, err := UpdateClientPermissions(ctx, st, "user:admin", c.ID, setRights(RightsChange{Flags: map[string]bool{"read_all_decisions": on}}))
		if err != nil || got.Permissions.ReadAllDecisions != on || !got.Permissions.AskDecision {
			t.Fatalf("set to %v: %+v, %v", on, got, err)
		}
	}
	es := rightsAudit(t, st)
	if len(es) != 2 || es[1].Details != "client=bot +read_all_decisions" || es[0].Details != "client=bot -read_all_decisions" {
		t.Errorf("audit %+v", es)
	}
}
