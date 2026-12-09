package admin

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

func TestUsersAndClients(t *testing.T) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, c := range []struct{ name, pw, role string }{
		{"bad name!", "long enough pw", "admin"},
		{"bob", "short", "admin"},
		{"bob", "long enough pw", "root"},
	} {
		if _, err := CreateUser(t.Context(), st, "t", c.name, c.pw, c.role); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	u, err := CreateUser(t.Context(), st, "t", "bob", "long enough pw", auth.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateUser(t.Context(), st, "t", "bob", "long enough pw", auth.RoleViewer); err == nil {
		t.Fatal("duplicate user")
	}
	if err := ResetPassword(t.Context(), st, "t", "bob", "another long pw"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.UserByID(t.Context(), u.ID)
	if !auth.CheckPassword(got.PasswordHash, "another long pw") {
		t.Fatal("password not changed")
	}

	c, tok, err := CreateClient(t.Context(), st, "t", "bot", store.Permissions{Actions: []string{"x"}})
	if err != nil || !auth.TokenMatches(tok, c.TokenHash) {
		t.Fatal(err)
	}
	if _, _, err := CreateClient(t.Context(), st, "t", "bot", store.Permissions{}); err == nil {
		t.Fatal("duplicate client")
	}
	if f, err := FindClient(t.Context(), st, "bot"); err != nil || f.ID != c.ID {
		t.Fatal(err)
	}
	tok2, err := RotateClient(t.Context(), st, "t", c.ID)
	if err != nil || tok2 == tok {
		t.Fatal(err)
	}
	if err := RevokeClient(t.Context(), st, "t", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateClient(t.Context(), st, "t", "bot", store.Permissions{}); err == nil {
		t.Fatal("name of a revoked client reused")
	}
	es, _ := st.SearchAudit(t.Context(), store.AuditFilter{Limit: 50})
	if len(es) < 5 {
		t.Fatalf("audit entries %d", len(es))
	}
}

func TestAuditFailureIsLoggedNotFatal(t *testing.T) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	audit(t.Context(), st, "tester", "user_created", "bob")

	if !strings.Contains(buf.String(), "audit write failed") || !strings.Contains(buf.String(), "user_created") {
		t.Fatalf("failed audit write was not logged: %q", buf.String())
	}
}

// The audit entry of a change that is made survives a cancelled context.
func TestAuditSurvivesCancelledContext(t *testing.T) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	audit(ctx, st, "t", "user_created", "bob")
	es, err := st.SearchAudit(t.Context(), store.AuditFilter{Limit: 10})
	if err != nil || len(es) != 1 || es[0].Event != "user_created" {
		t.Fatalf("audit %v, %v", es, err)
	}
}
