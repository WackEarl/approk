package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// parallelTOTP sends n identical requests of a signed-in user at the same
// time and counts the answers by status.
func parallelTOTP(t *testing.T, c *caller, method, path string, in any, n int) map[int]int {
	t.Helper()
	body, _ := json.Marshal(in)
	var mu sync.Mutex
	got := map[int]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-start
			r, _ := http.NewRequest(method, c.en.srv.URL+path, bytes.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-CSRF-Token", c.csrf)
			resp, err := c.hc.Do(r)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			mu.Lock()
			got[resp.StatusCode]++
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	return got
}

// totpSession signs in, starts a TOTP setup and, with confirm, enables it.
func totpSession(t *testing.T, en *env, confirm bool) (*caller, totpSetup, []string) {
	t.Helper()
	c := en.session("alice")
	var setup totpSetup
	if st := c.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	var conf struct {
		Codes []string `json:"recovery_codes"`
	}
	if confirm {
		if st := c.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code(t, setup.Secret, time.Now())}, &conf); st != 200 {
			t.Fatal(st)
		}
	}
	return c, setup, conf.Codes
}

func TestTOTPThrottleParallel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, path string
		enabled            bool
		body               map[string]string
		checked            int
	}{
		{"disable wrong password", "DELETE", "/api/v1/me/totp", true, map[string]string{"password": "wrong", "code": "000000"}, 403},
		{"disable wrong code", "DELETE", "/api/v1/me/totp", true, map[string]string{"password": password, "code": "not-a-code"}, 403},
		{"confirm", "POST", "/api/v1/me/totp/confirm", false, map[string]string{"code": "not-a-code"}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t)
			c, _, _ := totpSession(t, en, tc.enabled)
			got := parallelTOTP(t, c, tc.method, tc.path, tc.body, 30)
			if got[tc.checked] != 5 || got[429] != 25 {
				t.Errorf("answers of 30 parallel attempts: %v, want 5 x %d and 25 x 429", got, tc.checked)
			}
		})
	}
}

// The password clears the count, at the setup and at the removal.
func TestTOTPThrottleParallelSuccessClearsTheCount(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c, setup, _ := totpSession(t, en, false)
	var e map[string]any
	confirm := func(code string, want int) {
		t.Helper()
		if st := c.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code}, &e); st != want {
			t.Fatalf("confirm: %d %v, want %d", st, e, want)
		}
	}
	for range 4 {
		confirm("not-a-code", 400)
	}
	if st := c.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	var conf struct {
		Codes []string `json:"recovery_codes"`
	}
	if st := c.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code(t, setup.Secret, time.Now())}, &conf); st != 200 {
		t.Fatal(st)
	}
	disable := func(pw, code string, want int) {
		t.Helper()
		if st := c.do("DELETE", "/api/v1/me/totp", map[string]string{"password": pw, "code": code}, &e); st != want {
			t.Fatalf("disable: %d %v, want %d", st, e, want)
		}
	}
	// Two wrong passwords and two wrong codes: each counts once.
	for range 2 {
		disable("wrong", conf.Codes[0], 403)
		disable(password, "not-a-code", 403)
	}
	disable(password, conf.Codes[0], 200)
	if st := c.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	for range 5 {
		confirm("not-a-code", 400)
	}
	confirm("not-a-code", 429)
}

// Requests that end before a password or code is checked are not counted.
func TestTOTPThrottleParallelUncheckedRequestsAreNotCounted(t *testing.T) {
	t.Parallel()
	repeat := func(t *testing.T, c *caller, method, path string, in map[string]string, want int) {
		t.Helper()
		for i := range 10 {
			var e map[string]any
			if st := c.do(method, path, in, &e); st != want {
				t.Fatalf("request %d: %d %v, want %d", i+1, st, e, want)
			}
		}
	}
	t.Run("no setup open", func(t *testing.T) {
		en := newEnv(t)
		repeat(t, en.session("alice"), "POST", "/api/v1/me/totp/confirm", map[string]string{"code": "000000"}, 409)
	})
	t.Run("unreadable secret", func(t *testing.T) {
		en := newEnv(t)
		c, _, _ := totpSession(t, en, false)
		execDB(t, en, `UPDATE users SET totp_secret = 'broken' WHERE username = 'alice'`)
		repeat(t, c, "POST", "/api/v1/me/totp/confirm", map[string]string{"code": "000000"}, 500)
	})
	t.Run("code check fails", func(t *testing.T) {
		en := newEnv(t)
		c, _, _ := totpSession(t, en, true)
		execDB(t, en, `ALTER TABLE recovery_codes RENAME TO recovery_codes_gone`)
		repeat(t, c, "DELETE", "/api/v1/me/totp", map[string]string{"password": password, "code": "not-a-code"}, 500)
	})
}

func execDB(t *testing.T, en *env, query string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.cfg.Paths.Data, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func noFailedLoginAudit(t *testing.T, en *env) {
	t.Helper()
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "login_failed", Limit: 10})
	if err != nil || len(es) != 0 {
		t.Errorf("login_failed entries after a store error: %v %v", es, err)
	}
}

// A store error is not a failed login: it answers 500 and locks nobody out.
func TestLoginStoreErrorIsNotAFailedLogin(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	execDB(t, en, `ALTER TABLE users RENAME TO users_gone`)
	for i := range 10 {
		if st, out := en.login("alice", password, ""); st != 500 {
			t.Fatalf("API login %d: %d %v, want 500", i+1, st, out)
		}
		st, _, _ := en.noRedirects().form("/login", url.Values{"username": {"alice"}, "password": {password}})
		if st != 500 {
			t.Fatalf("web login %d: %d, want 500", i+1, st)
		}
	}
	noFailedLoginAudit(t, en)
	execDB(t, en, `ALTER TABLE users_gone RENAME TO users`)
	if st, out := en.login("alice", password, ""); st != 200 {
		t.Fatalf("login after the store is back: %d %v", st, out)
	}
	if st, out := en.login("nobody", password, ""); st != 401 {
		t.Fatalf("unknown user: %d %v, want 401", st, out)
	}
}

// The same for an error while the second factor is checked.
func TestLoginStoreErrorInTheSecondFactor(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	_, _, codes := totpSession(t, en, true)
	execDB(t, en, `ALTER TABLE recovery_codes RENAME TO recovery_codes_gone`)
	for i := range 10 {
		if st, out := en.login("alice", password, codes[0]); st != 500 {
			t.Fatalf("login %d: %d %v, want 500", i+1, st, out)
		}
	}
	noFailedLoginAudit(t, en)
	execDB(t, en, `ALTER TABLE recovery_codes_gone RENAME TO recovery_codes`)
	if st, out := en.login("alice", password, codes[0]); st != 200 {
		t.Fatalf("login after the store is back: %d %v", st, out)
	}
}
