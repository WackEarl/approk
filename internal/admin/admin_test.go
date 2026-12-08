package admin

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

func TestUsersAndClients(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, c := range []struct{ name, pw, role string }{
		{"bad name!", "long enough pw", "admin"},
		{"bob", "short", "admin"},
		{"bob", "long enough pw", "root"},
	} {
		if _, err := CreateUser(st, "t", c.name, c.pw, c.role); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	u, err := CreateUser(st, "t", "bob", "long enough pw", auth.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateUser(st, "t", "bob", "long enough pw", auth.RoleViewer); err == nil {
		t.Fatal("duplicate user")
	}
	if err := ResetPassword(st, "t", "bob", "another long pw"); err != nil {
		t.Fatal(err)
	}
	got, _ := st.UserByID(u.ID)
	if !auth.CheckPassword(got.PasswordHash, "another long pw") {
		t.Fatal("password not changed")
	}

	c, tok, err := CreateClient(st, "t", "bot", store.Permissions{Actions: []string{"x"}})
	if err != nil || !auth.TokenMatches(tok, c.TokenHash) {
		t.Fatal(err)
	}
	if _, _, err := CreateClient(st, "t", "bot", store.Permissions{}); err == nil {
		t.Fatal("duplicate client")
	}
	if f, err := FindClient(st, "bot"); err != nil || f.ID != c.ID {
		t.Fatal(err)
	}
	tok2, err := RotateClient(st, "t", c.ID)
	if err != nil || tok2 == tok {
		t.Fatal(err)
	}
	if err := RevokeClient(st, "t", c.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateClient(st, "t", "bot", store.Permissions{}); err == nil {
		t.Fatal("name of a revoked client reused")
	}
	es, _ := st.SearchAudit(store.AuditFilter{Limit: 50})
	if len(es) < 5 {
		t.Fatalf("audit entries %d", len(es))
	}
}

func TestAuditFailureIsLoggedNotFatal(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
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

	audit(st, "tester", "user_created", "bob")

	if !strings.Contains(buf.String(), "audit write failed") || !strings.Contains(buf.String(), "user_created") {
		t.Fatalf("failed audit write was not logged: %q", buf.String())
	}
}
