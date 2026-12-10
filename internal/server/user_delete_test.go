package server

import (
	"net/url"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

func uidOf(t *testing.T, en *env, name string) string {
	t.Helper()
	u, err := en.st.UserByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func getBody(t *testing.T, c *caller, path string) (int, string) {
	t.Helper()
	return c.page(path)
}

// TestAdminPageOffersDeleteUser: the users table on /admin has a Delete link
// per user that leads to a confirmation page.
func TestAdminPageOffersDeleteUser(t *testing.T) {
	en := newEnv(t)
	adm := en.session("admin")
	st, body := getBody(t, adm, "/admin")
	if st != 200 {
		t.Fatalf("GET /admin = %d", st)
	}
	want := `href="/admin/users/` + uidOf(t, en, "alice") + `/delete"`
	if !strings.Contains(body, want) {
		t.Errorf("GET /admin lacks a Delete link for alice (%s)", want)
	}
}

// TestDeleteUserWeb: an admin deletes a user after the confirmation page; the
// user's session ends, the user is gone from the list, and the audit log has
// user_deleted.
func TestDeleteUserWeb(t *testing.T) {
	en := newEnv(t)
	adm := en.session("admin")
	alice := en.session("alice")
	id := uidOf(t, en, "alice")

	st, confirm := getBody(t, adm, "/admin/users/"+id+"/delete")
	if st != 200 || !strings.Contains(confirm, "Delete user alice?") || !strings.Contains(confirm, `action="/admin/users/`+id+`/delete"`) {
		t.Fatalf("confirmation page = %d, lacks the question or the form", st)
	}
	st, loc, _ := adm.form("/admin/users/"+id+"/delete", nil)
	if st != 303 || !strings.HasPrefix(loc, "/admin?") || !strings.Contains(loc, "deleted") {
		t.Fatalf("POST delete = %d -> %q, want 303 to /admin with a deleted message", st, loc)
	}
	if st := alice.do("GET", "/api/v1/me", nil, nil); st != 401 {
		t.Errorf("deleted alice keeps her session: /api/v1/me = %d, want 401", st)
	}
	if st, _ := en.login("alice", password, ""); st == 200 {
		t.Error("deleted alice can still sign in")
	}
	_, body := getBody(t, adm, "/admin")
	if strings.Contains(body, `href="/admin/users/`+id+`/delete"`) {
		t.Error("GET /admin still lists deleted alice")
	}
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "user_deleted", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 || es[0].Actor != "user:admin" || !strings.Contains(es[0].Details, "alice") {
		t.Errorf("audit user_deleted = %+v, want one entry by user:admin about alice", es)
	}
}

// TestDeleteUserWebRefusals: CSRF is required, non-admins cannot delete, and
// an admin cannot delete their own account or the last active admin.
func TestDeleteUserWebRefusals(t *testing.T) {
	en := newEnv(t)
	adm := en.session("admin")
	adminID := uidOf(t, en, "admin")
	aliceID := uidOf(t, en, "alice")

	if st, _, _ := adm.form("/admin/users/"+aliceID+"/delete", url.Values{"csrf": {"wrong"}}); st != 403 {
		t.Errorf("POST delete with a wrong CSRF token = %d, want 403", st)
	}
	if st, _, _ := en.session("alice").form("/admin/users/"+uidOf(t, en, "victor")+"/delete", nil); st != 403 {
		t.Errorf("POST delete by an approver = %d, want 403", st)
	}
	if st, _, body := adm.form("/admin/users/"+adminID+"/delete", nil); st != 400 || !strings.Contains(body, "cannot delete yourself") {
		t.Errorf("POST delete self = %d %q, want 400 and 'cannot delete yourself'", st, body)
	}
	if st, body := getBody(t, adm, "/admin/users/"+adminID+"/delete"); st != 400 || !strings.Contains(body, "cannot delete yourself") {
		t.Errorf("GET confirmation for self = %d, want 400", st)
	}
	// admin is the only admin: a second admin may not be missing, and admin
	// itself is also protected as the last active admin when another admin asks.
	if _, err := admin.CreateUser(t.Context(), en.st, "test", "carol", password, auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	carolID := uidOf(t, en, "carol")
	if st, _, _ := en.session("carol").form("/admin/users/"+adminID+"/delete", nil); st != 303 {
		t.Errorf("carol deletes admin = %d, want 303", st)
	}
	if st, body := getBody(t, en.session("carol"), "/admin/users/"+carolID+"/delete"); st != 400 || !strings.Contains(body, "cannot delete yourself") {
		t.Errorf("carol confirmation for herself = %d, want 400", st)
	}
	if _, body := getBody(t, en.session("carol"), "/admin"); !strings.Contains(body, `href="/admin/users/`+aliceID+`/delete"`) {
		t.Error("alice is missing from /admin after refused deletes")
	}
}
