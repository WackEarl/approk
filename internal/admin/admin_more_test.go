package admin

import (
	"errors"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func auditEvents(t *testing.T, st *store.Store) []string {
	t.Helper()
	es, err := st.SearchAudit(t.Context(), store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Event+":"+e.Details)
	}
	return out
}

func TestCreateUserRefusals(t *testing.T) {
	st := openStore(t)
	tests := []struct {
		name, user, pw, role, want string
	}{
		{"bad characters", "bad name!", "long enough pw", auth.RoleAdmin, "username"},
		{"starts with a dot", ".hidden", "long enough pw", auth.RoleAdmin, "username"},
		{"too long", strings.Repeat("a", 65), "long enough pw", auth.RoleAdmin, "username"},
		{"unknown role", "bob", "long enough pw", "root", "role"},
		{"short password", "bob", "short", auth.RoleAdmin, "at least"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CreateUser(t.Context(), st, "t", tc.user, tc.pw, tc.role)
			var ve *action.ValidationError
			if !errors.As(err, &ve) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("CreateUser(%q, %q) = %v, want a validation error mentioning %q", tc.user, tc.role, err, tc.want)
			}
		})
	}
	if n, _ := st.CountUsers(t.Context()); n != 0 {
		t.Errorf("refused users left %d rows behind", n)
	}
}

func TestSetUserDisabledAuditsAndEndsSessions(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	u, err := CreateUser(ctx, st, "t", "bob", "long enough pw", auth.RoleApprover)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetUserDisabled(ctx, st, "admin1", u.ID, true); err != nil {
		t.Fatalf("SetUserDisabled(true) = %v", err)
	}
	if got, _ := st.UserByID(ctx, u.ID); !got.Disabled {
		t.Error("user is not disabled")
	}
	if err := SetUserDisabled(ctx, st, "admin1", u.ID, false); err != nil {
		t.Fatalf("SetUserDisabled(false) = %v", err)
	}
	events := strings.Join(auditEvents(t, st), "\n")
	for _, want := range []string{"user_disabled:bob", "user_enabled:bob"} {
		if !strings.Contains(events, want) {
			t.Errorf("audit log lacks %q:\n%s", want, events)
		}
	}
	if err := SetUserDisabled(ctx, st, "admin1", "nobody", true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetUserDisabled(unknown) = %v, want ErrNotFound", err)
	}
}

func TestDeleteUserRules(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	root, err := CreateUser(ctx, st, "t", "root", "long enough pw", auth.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	other, err := CreateUser(ctx, st, "t", "other", "long enough pw", auth.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := DeleteUser(ctx, st, "web", root.ID, root.ID); !errors.Is(err, store.ErrUserSelf) {
		t.Errorf("DeleteUser(yourself) = %v, want ErrUserSelf", err)
	}
	if err := DeleteUser(ctx, st, "cli", "", root.ID); !errors.Is(err, store.ErrLastAdmin) {
		t.Errorf("DeleteUser(the last admin) = %v, want ErrLastAdmin", err)
	}
	if err := DeleteUser(ctx, st, "web", root.ID, other.ID); err != nil {
		t.Fatalf("DeleteUser(viewer) = %v", err)
	}
	if events := strings.Join(auditEvents(t, st), "\n"); !strings.Contains(events, "user_deleted:other") {
		t.Errorf("audit log lacks the deletion:\n%s", events)
	}
	// A deleted user cannot be changed any more.
	if err := ResetPassword(ctx, st, "t", "other", "another long pw"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ResetPassword(deleted user) = %v, want ErrNotFound", err)
	}
	if err := SetUserDisabled(ctx, st, "t", other.ID, true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetUserDisabled(deleted user) = %v, want ErrNotFound", err)
	}
}

func TestResetPasswordRefusals(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	if err := ResetPassword(ctx, st, "t", "nobody", "long enough pw"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ResetPassword(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := CreateUser(ctx, st, "t", "bob", "long enough pw", auth.RoleViewer); err != nil {
		t.Fatal(err)
	}
	if err := ResetPassword(ctx, st, "t", "bob", "short"); err == nil {
		t.Error("ResetPassword(short) = nil, want an error")
	}
	if u, _ := st.UserByName(ctx, "bob"); !auth.CheckPassword(u.PasswordHash, "long enough pw") {
		t.Error("a refused reset changed the password")
	}
}

func TestClientRefusals(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	for _, name := range []string{"bad name", "", "-lead", strings.Repeat("c", 65)} {
		if _, _, err := CreateClient(ctx, st, "t", name, store.Permissions{}); err == nil {
			t.Errorf("CreateClient(%q) = nil, want an error", name)
		}
	}
	if _, err := FindClient(ctx, st, "nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("FindClient(unknown) = %v, want ErrNotFound", err)
	}
	if _, err := RotateClient(ctx, st, "t", "nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RotateClient(unknown) = %v, want ErrNotFound", err)
	}
	if err := RevokeClient(ctx, st, "t", "nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RevokeClient(unknown) = %v, want ErrNotFound", err)
	}
}

// Rotating swaps the token at once; a revoked client cannot be rotated.
func TestRotateReplacesTheTokenAndRevokedClientsStayRevoked(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	c, oldTok, err := CreateClient(ctx, st, "t", "bot", store.Permissions{Actions: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	newTok, err := RotateClient(ctx, st, "t", c.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.ClientByID(ctx, c.ID)
	if auth.TokenMatches(oldTok, got.TokenHash) || !auth.TokenMatches(newTok, got.TokenHash) {
		t.Error("after a rotation only the new token must match")
	}
	if byID, err := FindClient(ctx, st, c.ID); err != nil || byID.Name != "bot" {
		t.Errorf("FindClient(by ID) = %+v, %v", byID, err)
	}
	if err := RevokeClient(ctx, st, "t", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := RotateClient(ctx, st, "t", c.ID); err == nil {
		t.Error("RotateClient(revoked) = nil, want an error")
	}
	if err := RevokeClient(ctx, st, "t", c.ID); err == nil {
		t.Error("RevokeClient(twice) = nil, want an error")
	}
	events := strings.Join(auditEvents(t, st), "\n")
	for _, want := range []string{"token_created:bot", "token_rotated:bot", "token_revoked:bot"} {
		if !strings.Contains(events, want) {
			t.Errorf("audit log lacks %q:\n%s", want, events)
		}
	}
}

func TestCreateClientWithToken(t *testing.T) {
	st := openStore(t)
	ctx := t.Context()
	tok := "apk_01234567_" + strings.Repeat("ab12", 12)
	c, err := CreateClientWithToken(ctx, st, "provision", "callback", tok, store.Permissions{ReadAllRuns: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.ClientByPrefix(ctx, "01234567")
	if err != nil || got.ID != c.ID || !auth.TokenMatches(tok, got.TokenHash) || !got.Permissions.ReadAllRuns {
		t.Fatalf("stored client %+v, %v", got, err)
	}
	if strings.Contains(got.TokenHash, tok) {
		t.Error("the token is stored, not its hash")
	}
	events := auditEvents(t, st)
	if len(events) != 1 || events[0] != "token_created:callback" {
		t.Errorf("audit %v", events)
	}
	for _, e := range events {
		if strings.Contains(e, tok) {
			t.Error("the audit entry has the token")
		}
	}

	for name, tc := range map[string]struct{ name, token string }{
		"name taken":      {"callback", "apk_89abcdef_" + strings.Repeat("cd34", 12)},
		"prefix taken":    {"other", "apk_01234567_" + strings.Repeat("cd34", 12)},
		"bad name":        {"bad name", "apk_89abcdef_" + strings.Repeat("cd34", 12)},
		"malformed token": {"other", "not-a-token"},
	} {
		if _, err := CreateClientWithToken(ctx, st, "provision", tc.name, tc.token, store.Permissions{}); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), tc.token) {
			t.Errorf("%s: the error has the token: %v", name, err)
		}
	}
	// A revoked client keeps its name.
	if err := RevokeClient(ctx, st, "t", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateClientWithToken(ctx, st, "provision", "callback", "apk_89abcdef_"+strings.Repeat("cd34", 12), store.Permissions{}); err == nil {
		t.Error("the name of a revoked client was reused")
	}
	if n := len(auditEvents(t, st)); n != 2 {
		t.Errorf("%d audit entries; refused calls must not write any", n)
	}
}
