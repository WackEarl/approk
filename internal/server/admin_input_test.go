package server

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/auth"
)

func TestPasswordTooLongIsAnInputError(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	create := func(name, pw string) int {
		var out map[string]any
		return adm.do("POST", "/api/v1/admin/users", map[string]string{"confirm_password": password, "username": name, "password": pw, "role": "viewer"}, &out)
	}
	if st := create("long", strings.Repeat("x", auth.MaxPasswordLen+1)); st != 400 {
		t.Errorf("1025 bytes: %d, want 400", st)
	}
	if st := create("limit", strings.Repeat("x", auth.MaxPasswordLen)); st != 201 {
		t.Errorf("1024 bytes: %d, want 201", st)
	}
}

func TestCreateClientActionsAreChecked(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	for _, tc := range []struct {
		name    string
		actions []string
		want    string
	}{
		{"empty", []string{"a", " "}, "actions: contains an empty entry"},
		{"twice", []string{"a", " a "}, `actions: "a" is listed twice`},
	} {
		var out map[string]any
		st := adm.do("POST", "/api/v1/admin/clients", map[string]any{"confirm_password": password, "name": "bot", "permissions": map[string]any{"actions": tc.actions}}, &out)
		if msg := fmt.Sprint(out["details"]); st != 400 || msg != "["+tc.want+"]" {
			t.Errorf("%s: %d %v, want 400 with %q", tc.name, st, out, tc.want)
		}
	}
	if st, _, body := adm.form("/admin/clients", url.Values{"confirm_password": {password}, "name": {"web"}, "actions": {"a, a"}}); st != 400 || !strings.Contains(body, "listed twice") {
		t.Errorf("web form with a duplicate: %d, want 400", st)
	}
	var out struct {
		Client struct {
			Permissions struct {
				Actions []string `json:"actions"`
			} `json:"permissions"`
		} `json:"client"`
	}
	if st := adm.do("POST", "/api/v1/admin/clients", map[string]any{"confirm_password": password, "name": "bot", "permissions": map[string]any{"actions": []string{" a ", "group:g\t"}}}, &out); st != 201 {
		t.Fatal(st)
	}
	if got := out.Client.Permissions.Actions; !slices.Equal(got, []string{"a", "group:g"}) {
		t.Errorf("actions %q, want the trimmed list", got)
	}
}
