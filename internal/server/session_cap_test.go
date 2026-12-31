package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/store"
)

// The sessions of one user are capped: the sign-in beyond the cap ends the
// oldest session and says so in the audit log; another user is not touched.
func TestSessionsPerUserAreCapped(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bob := en.session("admin")
	first := en.session("alice")
	others := make([]*caller, 0, maxSessionsPerUser)
	for range maxSessionsPerUser - 1 {
		others = append(others, en.session("alice"))
	}
	if st := first.do("GET", "/api/v1/me", nil, nil); st != 200 {
		t.Fatalf("the first session with %d sessions: %d, want 200", maxSessionsPerUser, st)
	}
	if es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "sessions_ended"}); len(es) != 0 {
		t.Fatalf("sessions ended below the cap: %v", es)
	}
	last := en.session("alice")
	if st := first.do("GET", "/api/v1/me", nil, nil); st != 401 {
		t.Errorf("the oldest session after the sign-in beyond the cap: %d, want 401", st)
	}
	for i, c := range append(others, last) {
		if st := c.do("GET", "/api/v1/me", nil, nil); st != 200 {
			t.Errorf("session %d of the newest %d: %d, want 200", i+1, maxSessionsPerUser, st)
		}
	}
	if st := bob.do("GET", "/api/v1/me", nil, nil); st != 200 {
		t.Errorf("the session of another user: %d, want 200", st)
	}
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "sessions_ended"})
	if err != nil || len(es) != 1 {
		t.Fatalf("audit sessions_ended: %v %v, want one entry", es, err)
	}
	if es[0].Actor != "user:alice" || !strings.Contains(es[0].Details, "1 oldest") || !strings.Contains(es[0].Details, "client=") {
		t.Errorf("audit entry %+v does not name the user, the count and the client", es[0])
	}
}

// A code longer than any real one is a wrong code. It is not hashed or looked
// up, so a recovery code that is padded with spaces inside (which the
// normalization would remove) is refused and stays unused.
func TestOverlongSecondFactorCodeIsRefused(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	alice := en.session("alice")
	var setup totpSetup
	if st := alice.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	var conf struct {
		Codes []string `json:"recovery_codes"`
	}
	if st := alice.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code(t, setup.Secret, time.Now())}, &conf); st != 200 {
		t.Fatal(st)
	}
	rc := conf.Codes[0]
	padded := rc[:4] + strings.Repeat(" ", maxCodeLen) + rc[4:]
	if st, out := en.login("alice", password, padded); st != 401 || out["code"] != "bad_totp" {
		t.Fatalf("padded recovery code: %d %v, want 401 bad_totp", st, out)
	}
	if st, out := en.login("alice", password, strings.Repeat("1", 3<<20)); st != 401 || out["code"] != "bad_totp" {
		t.Fatalf("3 MiB code: %d %v, want 401 bad_totp", st, out)
	}
	// The recovery code itself still works (and was not used up before).
	if st, out := en.login("alice", password, rc); st != 200 {
		t.Fatalf("the real recovery code: %d %v, want 200", st, out)
	}
}

func TestMaskControl(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ in, want string }{
		{"alice", "alice"},
		{"", ""},
		{"a.b-c_d9", "a.b-c_d9"},
		{"a\nb", `a\nb`},
		{"a\r\nb", `a\r\nb`},
		{"a\x00b", `a\x00b`},
		{"\x1b[31mred", `\x1b[31mred`},
		{"a\u202eb", `a\u202eb`}, // right-to-left override
		{"a\u2028b", `a\u2028b`}, // line separator
		{"a\x7fb", `a\x7fb`},
		{"a\\nb", `a\\nb`},   // a real backslash does not look like an escape
		{"a\xffb", `a\xffb`}, // not UTF-8
		{"ä€", "ä€"},
	} {
		if got := maskControl(c.in); got != c.want {
			t.Errorf("maskControl(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// The audit name of a login request holds nothing that can start a line or
// move the cursor, whether the name is short or cut.
func TestAuditNameMasksControlCharacters(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"x\n{\"actor\":\"user:admin\"}",
		"\x1b[2J\x00\r",
		strings.Repeat("\n", 200),
		"ok" + strings.Repeat("\x1b", 30) + strings.Repeat("z", 100),
	} {
		got := auditName(in)
		for _, r := range got {
			if r != utf8.RuneError && !unicode.IsPrint(r) {
				t.Errorf("auditName(%q) = %q holds the character %U", in, got, r)
			}
		}
		if len(got) > 64*4+len("... (1000000 bytes)") {
			t.Errorf("auditName of %d bytes is %d bytes long", len(in), len(got))
		}
	}
}

// jsonLoginFrom is loginFrom with a body that json.Marshal writes: the %q of
// loginFrom writes hex escapes that are not JSON.
func jsonLoginFrom(t *testing.T, en *env, xff, user, pass string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	r, _ := http.NewRequest(http.MethodPost, en.srv.URL+"/api/v1/auth/login", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Forwarded-For", xff)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// End to end: a login with a hostile name writes an actor without control
// characters, in all three entries that carry the raw name (failed, throttled,
// password too long).
func TestLoginAuditActorHasNoControlCharacters(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, trustProxy(t, "127.0.0.0/8", "::1/128"))
	hostile := "evil\n2026-01-01 login user:admin\x1b[2J\x00"
	if st := jsonLoginFrom(t, en, "203.0.113.1", hostile, "wrong password!"); st != 401 {
		t.Fatalf("hostile name: %d, want 401", st)
	}
	if st := jsonLoginFrom(t, en, "203.0.113.2", hostile, strings.Repeat("p", 2000)); st != 401 {
		t.Fatalf("hostile name, long password: %d, want 401", st)
	}
	for i := range 60 {
		jsonLoginFrom(t, en, "203.0.113.3", hostile, "wrong password "+string(rune('a'+i%26)))
	}
	seen := map[string]bool{}
	for _, ev := range []string{"login_failed", "login_throttled"} {
		es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: ev, Limit: 100})
		if err != nil || len(es) == 0 {
			t.Fatalf("audit %s: %v %v", ev, es, err)
		}
		for _, e := range es {
			seen[ev] = true
			for _, r := range e.Actor + e.Details {
				if r != '\t' && !unicode.IsPrint(r) {
					t.Fatalf("audit %s has %U in %q / %q", ev, r, e.Actor, e.Details)
				}
			}
			if !strings.HasPrefix(e.Actor, `user:evil\n2026-01-01 login user:admin\x1b[2J\x00`) {
				t.Errorf("actor %q is not the masked name", e.Actor)
			}
		}
	}
	if !seen["login_failed"] || !seen["login_throttled"] {
		t.Errorf("events seen: %v, want login_failed and login_throttled", seen)
	}
}

// A name of 3 MiB (the body limit is 4 MiB) is one short audit entry.
func TestHugeUserNameIsCutInTheAudit(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	huge := "a\nb" + strings.Repeat("x", 3<<20-3)
	if st, _ := en.login(huge, "wrong password!", ""); st != 401 {
		t.Fatalf("3 MiB name: %d, want 401", st)
	}
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "login_failed", Limit: 10})
	if err != nil || len(es) != 1 {
		t.Fatalf("audit: %v %v, want one login_failed", es, err)
	}
	if len(es[0].Actor) > 400 || strings.ContainsAny(es[0].Actor, "\n\r") || !strings.HasSuffix(es[0].Actor, "... (3145728 bytes)") {
		t.Errorf("actor of %d bytes: %.120q", len(es[0].Actor), es[0].Actor)
	}
}
