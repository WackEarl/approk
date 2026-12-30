package server

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAccountPage: the name with its initial and role as the heading, and the
// cards Security and Notifications, in every state of TOTP.
func TestAccountPage(t *testing.T) {
	t.Parallel()
	const off, on = `<span class="state cancelled">Off</span>`, `<span class="state succeeded">On</span>`
	en := newEnv(t)
	alice := en.session("alice")
	page := func(c *caller) string {
		t.Helper()
		st, body := c.page("/account")
		if st != 200 {
			t.Fatalf("/account: %d", st)
		}
		return between(body, `<main`, `</main>`)
	}

	body := page(alice)
	contains(t, body, `<span class="ava" aria-hidden="true">A</span><span class="uname">alice</span> <span class="chip">`,
		`>Security</h2>`, `<strong>Two-factor authentication</strong>`+off, `name="password" type="password" autocomplete="current-password" required`,
		`>Set up</button>`, "An administrator resets forgotten passwords on the server.", `<h2 id="notifications">Notifications</h2>`)

	// A setup in progress, then the recovery codes, shown once.
	st, _, body := alice.form("/account/totp", url.Values{"password": {password}})
	if st != 200 {
		t.Fatalf("setup: %d", st)
	}
	contains(t, body, off, `alt="TOTP QR code"`, `action="/account/totp/confirm"`)
	m := totpKeyRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no key")
	}
	st, _, body = alice.form("/account/totp/confirm", url.Values{"code": {code(t, m[1], time.Now())}})
	if st != 200 {
		t.Fatalf("confirm: %d", st)
	}
	contains(t, body, on, "TOTP is on.", `<pre class="code">`)
	body = page(alice)
	contains(t, body, on, "Recovery codes left: 10.", `action="/account/totp/disable"`)
	if strings.Contains(body, "<pre") {
		t.Error("the recovery codes are shown again")
	}

	// Without the key of the server TOTP cannot be set up.
	box := en.s.box
	en.s.box = nil
	body = page(en.session("admin"))
	en.s.box = box
	contains(t, body, off, "The server has no APPROK_SECRET_KEY")
	if strings.Contains(body, `action="/account/totp"`) {
		t.Error("a setup form without the key")
	}

	// A name is text, and its first character is a rune. CreateUser refuses
	// such names, a row in the database may still have one.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.cfg.Paths.Data, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	viewer := en.session("victor")
	for name, want := range map[string][2]string{
		"<b>&x":           {"&lt;", "&lt;b&gt;&amp;x"},
		"\u00f6zg\u00fcr": {"\u00d6", "\u00f6zg\u00fcr"},
	} {
		if _, err := db.ExecContext(t.Context(), `UPDATE users SET username = ? WHERE id = (SELECT user_id FROM sessions ORDER BY rowid DESC LIMIT 1)`, name); err != nil {
			t.Fatal(err)
		}
		contains(t, page(viewer), `aria-hidden="true">`+want[0]+`</span><span class="uname">`+want[1]+`</span>`)
	}
}
