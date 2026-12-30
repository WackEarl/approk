package server

import (
	"net/url"
	"regexp"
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
	t.Parallel()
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

// The "New user" form on /admin tells password managers that it creates an
// account: the username field is a username and the password a new one.
func TestAdminNewUserFormAutocomplete(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	st, body := getBody(t, en.session("admin"), "/admin")
	if st != 200 {
		t.Fatalf("GET /admin = %d", st)
	}
	for _, want := range []string{
		`<input name="username" autocomplete="username" required>`,
		`<input name="password" type="password" autocomplete="new-password" required>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /admin: New user form lacks %s", want)
		}
	}
}

// TestDeleteUserWeb: an admin deletes a user after the confirmation page; the
// user's session ends, the user is gone from the list, and the audit log has
// user_deleted.
func TestDeleteUserWeb(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	alice := en.session("alice")
	id := uidOf(t, en, "alice")

	st, confirm := getBody(t, adm, "/admin/users/"+id+"/delete")
	if st != 200 || !strings.Contains(confirm, "Delete user alice?") || !strings.Contains(confirm, `action="/admin/users/`+id+`/delete"`) {
		t.Fatalf("confirmation page = %d, lacks the question or the form", st)
	}
	st, loc, _ := adm.form("/admin/users/"+id+"/delete", url.Values{"confirm_password": {password}})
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
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	adminID := uidOf(t, en, "admin")
	aliceID := uidOf(t, en, "alice")

	if st, _, _ := adm.form("/admin/users/"+aliceID+"/delete", url.Values{"confirm_password": {password}, "csrf": {"wrong"}}); st != 403 {
		t.Errorf("POST delete with a wrong CSRF token = %d, want 403", st)
	}
	if st, _, _ := en.session("alice").form("/admin/users/"+uidOf(t, en, "victor")+"/delete", url.Values{"confirm_password": {password}}); st != 403 {
		t.Errorf("POST delete by an approver = %d, want 403", st)
	}
	if st, _, body := adm.form("/admin/users/"+adminID+"/delete", url.Values{"confirm_password": {password}}); st != 400 || !strings.Contains(body, "cannot delete yourself") {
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
	if st, _, _ := en.session("carol").form("/admin/users/"+adminID+"/delete", url.Values{"confirm_password": {password}}); st != 303 {
		t.Errorf("carol deletes admin = %d, want 303", st)
	}
	if st, body := getBody(t, en.session("carol"), "/admin/users/"+carolID+"/delete"); st != 400 || !strings.Contains(body, "cannot delete yourself") {
		t.Errorf("carol confirmation for herself = %d, want 400", st)
	}
	if _, body := getBody(t, en.session("carol"), "/admin"); !strings.Contains(body, `href="/admin/users/`+aliceID+`/delete"`) {
		t.Error("alice is missing from /admin after refused deletes")
	}
}

// userRow returns the users-table row of the user name on /admin.
func userRow(t *testing.T, body, name string) string {
	t.Helper()
	table := regexp.MustCompile(`(?s)<table class="users">.*?</table>`).FindString(body)
	for row := range strings.SplitSeq(table, "<tr>") {
		if strings.Contains(row, `<td class="user-name">`+name+`</td>`) {
			return row
		}
	}
	t.Fatalf("/admin has no users-table row for %q", name)
	return ""
}

// TestUserActionButtonStyles: in the users table the harmless Disable and
// Enable buttons are neutral (the default button style, no danger class) and
// Delete is red (danger). On the delete confirmation page "Delete user" is
// the red primary action and Cancel is neutral.
func TestUserActionButtonStyles(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	if err := en.st.SetUserDisabled(t.Context(), uidOf(t, en, "victor"), true); err != nil {
		t.Fatal(err)
	}
	st, body := adm.page("/admin")
	if st != 200 {
		t.Fatalf("GET /admin = %d", st)
	}
	button := func(row, label string) string {
		re := regexp.MustCompile(`<(?:button|a)\b[^>]*>` + regexp.QuoteMeta(label))
		return re.FindString(row)
	}
	alice := userRow(t, body, "alice")
	for _, c := range []struct{ label, tag string }{{"Disable", button(alice, "Disable")}, {"Delete", button(alice, "Delete")}} {
		if c.tag == "" {
			t.Fatalf("alice's row has no %s action: %s", c.label, alice)
		}
	}
	if tag := button(alice, "Disable"); strings.Contains(tag, "danger") || strings.Contains(tag, "primary") {
		t.Errorf("Disable button is not neutral: %s", tag)
	}
	if tag := button(alice, "Delete"); !regexp.MustCompile(`class="[^"]*\bdanger\b`).MatchString(tag) {
		t.Errorf("Delete action is not red (class danger): %s", tag)
	}
	victor := userRow(t, body, "victor")
	if tag := button(victor, "Enable"); tag == "" || strings.Contains(tag, "danger") || strings.Contains(tag, "primary") {
		t.Errorf("Enable button is not neutral: %q", tag)
	}

	st, confirm := adm.page("/admin/users/" + uidOf(t, en, "alice") + "/delete")
	if st != 200 {
		t.Fatalf("GET delete confirmation = %d", st)
	}
	if tag := button(confirm, "Delete user"); !regexp.MustCompile(`<button[^>]*class="[^"]*\bdanger\b`).MatchString(tag) {
		t.Errorf("confirmation 'Delete user' is not red (class danger): %q", tag)
	}
	if tag := button(confirm, "Cancel"); tag == "" || strings.Contains(tag, "danger") || strings.Contains(tag, "primary") {
		t.Errorf("confirmation Cancel is not neutral: %q", tag)
	}

	// The danger style also applies to links styled as buttons (a.button.danger).
	css := readFile(t, "static/style.css")
	if !regexp.MustCompile(`(?m)^button\.danger, \.button\.danger \{`).MatchString(css) {
		t.Error("style.css: the danger style does not cover a.button.danger")
	}
}
