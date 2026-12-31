package server

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

func anonymous(en *env) *caller {
	jar, _ := cookiejar.New(nil)
	return &caller{en: en, hc: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var inputRe = regexp.MustCompile(`<input name="totp"[^>]*>`)

// The field for the code must take recovery codes, which have letters, so a
// phone may not offer the digit keyboard only.
func TestLoginFormTakesRecoveryCodes(t *testing.T) {
	t.Parallel()
	_, page := anonymous(newEnv(t)).page("/login")
	field := inputRe.FindString(page)
	if strings.Contains(field, "inputmode") {
		t.Errorf("the code field sets an input mode: %s", field)
	}
	contains(t, field, `autocapitalize="none"`, `spellcheck="false"`, `autocomplete="one-time-code"`, `maxlength="24"`)
	account, err := os.ReadFile("templates/account.html")
	if err != nil {
		t.Fatal(err)
	}
	contains(t, string(account), `inputmode="numeric"`)
}

// A failed sign-in keeps the username, never the password or the code.
func TestLoginFormKeepsOnlyTheUsername(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	freshTOTP(t, en, "alice")
	const secret, badCode = "wrong-sentinel-pw", "918273"
	for _, c := range []struct {
		name, user, pw, code, shown string
	}{
		{"wrong password", `a"<b`, secret, badCode, `value="a&#34;&lt;b"`},
		{"wrong code", "alice", password, badCode, `value="alice"`},
	} {
		st, _, body := anonymous(en).form("/login", url.Values{"username": {c.user}, "password": {c.pw}, "totp": {c.code}})
		if st != http.StatusUnauthorized {
			t.Fatalf("%s: %d", c.name, st)
		}
		contains(t, body, `<input name="username" `+c.shown)
		lacks(t, body, c.pw, c.code)
	}
	// The throttled answer keeps it too.
	var st int
	var body string
	for i := 0; i < 20 && st != http.StatusTooManyRequests; i++ {
		st, _, body = anonymous(en).form("/login", url.Values{"username": {"victor"}, "password": {secret}})
	}
	if st != http.StatusTooManyRequests {
		t.Fatalf("not throttled: %d", st)
	}
	contains(t, body, `<input name="username" value="victor"`)
	lacks(t, body, secret)
}

func TestErrorPageHasHeadingAndWayBack(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	for _, c := range []struct {
		user, path, heading string
		status              int
	}{
		{"admin", "/runs/unknown", "Not Found", http.StatusNotFound},
		{"victor", "/admin", "Forbidden", http.StatusForbidden},
	} {
		st, page := webLogin(t, en, c.user).page(c.path)
		if st != c.status {
			t.Fatalf("%s: %d, want %d", c.path, st, c.status)
		}
		for _, m := range []string{"<h1", `class="error"`, `role="alert"`} {
			if n := strings.Count(page, m); n != 1 {
				t.Errorf("%s: %q %d times, want once", c.path, m, n)
			}
		}
		contains(t, page, "<title>"+c.heading+" · approk</title>")
		inOrder(t, page, "<h1>"+c.heading+"</h1>", `<p class="error" role="alert">`, `<a href="/">Back to the inbox</a>`)
	}
}

func TestFlashRolesOnPages(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	adm := webLogin(t, en, "admin")
	const flash = `</span>Saved.</p>`
	const status = `<p class="flash" role="status"><span class="mrib">`
	_, page := adm.page("/?msg=Saved.")
	contains(t, page, status, flash)
	_, page = anonymous(en).page("/login?msg=Saved.")
	contains(t, page, status, flash)

	_, _, page = anonymous(en).form("/login", url.Values{"username": {"admin"}, "password": {"wrong"}})
	contains(t, page, `<p class="error" role="alert">`)

	// The new token is not read out.
	st, _, page := adm.form("/admin/clients", url.Values{"confirm_password": {password}, "name": {"web"}})
	if st != 200 {
		t.Fatal(st)
	}
	contains(t, page, `<p class="flash token">`)

	// The run page, with an archive that cannot be read.
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d", st)
	}
	r, err := en.st.GetRun(t.Context(), rr.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(r.ArchivePath, "action.json")); err != nil {
		t.Fatal(err)
	}
	_, page = adm.page("/runs/" + rr.RunID)
	contains(t, page, `<p class="error" role="alert">`)
	// The second message of the run page needs a failing target check.
	run, err := os.ReadFile("templates/run.html")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(run), `<p class="error" role="alert">`); n != 2 {
		t.Errorf("run.html announces %d errors, want 2", n)
	}
}
