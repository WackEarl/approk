package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// parallelLogins sends n wrong logins for user at the same time and counts
// the answers by status.
func parallelLogins(t *testing.T, en *env, user, pw string, n int) map[int]int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": pw})
	var mu sync.Mutex
	got := map[int]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range n {
		wg.Go(func() {
			<-start
			resp, err := http.Post(en.srv.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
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

// A-LOGIN: parallel attempts must not all pass the throttle check before any
// of them is counted.
func TestParallelLoginsCannotBypassTheThrottle(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	got := parallelLogins(t, en, "alice", "wrong password!", 30)
	if got[401] > 5 {
		t.Errorf("%d of 30 parallel wrong logins were checked, want at most 5: %v", got[401], got)
	}
	if got[429] == 0 {
		t.Errorf("no parallel attempt was throttled: %v", got)
	}
	// The right password is refused too while the account is locked.
	if st := en.bearer("").do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": password}, nil); st != 429 {
		t.Errorf("after the burst: %d, want 429", st)
	}
}

// A successful login still clears the count of the account.
func TestSuccessfulLoginResetsTheThrottle(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c := en.bearer("")
	for range 4 {
		if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "wrong password!"}, nil); st != 401 {
			t.Fatal(st)
		}
	}
	if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": password}, nil); st != 200 {
		t.Fatalf("correct login after 4 failures: %d", st)
	}
	for range 5 {
		if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "wrong password!"}, nil); st != 401 {
			t.Fatalf("failure after a successful login: %d, want 401 (count was reset)", st)
		}
	}
}

// A-LOGIN: a password longer than the limit is refused without hashing.
func TestOverlongPasswordIsRefused(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	long := password + strings.Repeat("x", 1024)
	if st := en.bearer("").do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": long}, nil); st != 401 {
		t.Errorf("overlong password: %d, want 401", st)
	}
	es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "login_failed", Limit: 10})
	found := false
	for _, e := range es {
		if strings.Contains(e.Details, "password too long") {
			found = true
		}
	}
	if !found {
		t.Errorf("the overlong password was not refused as too long (it was hashed like any wrong password): %+v", es)
	}
	// Exactly at the limit a wrong password is still a normal failure.
	if st := en.bearer("").do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": strings.Repeat("y", 1024)}, nil); st != 401 {
		t.Errorf("1024-byte password: %d, want 401", st)
	}
}

// N-2: guessing from one address must not lock the user out from the
// user's own address, but a guess spread over many addresses still stops.
func TestLoginLockoutIsPerUserAndAddress(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	s := en.srv.Config.Handler.(*Server)
	const user = "user:admin"
	for i := range 5 {
		if !s.reserveLogin(user, "ip:198.51.100.7") {
			t.Fatalf("attempt %d from the attacker's address refused before the limit", i+1)
		}
	}
	if s.reserveLogin(user, "ip:198.51.100.7") {
		t.Error("6th attempt from the same address was allowed")
	}
	if !s.reserveLogin(user, "ip:192.0.2.10") {
		t.Error("the user's own address is locked by guesses from another address")
	}

	// 5 attempts from each of many addresses add up for the username.
	allowed := 0
	for i := range 40 {
		ip := "ip:203.0.113." + strconv.Itoa(i+1)
		for range 5 {
			if s.reserveLogin(user, ip) {
				allowed++
			}
		}
	}
	if allowed >= 200 || allowed < 40 {
		t.Errorf("%d attempts from 40 addresses passed, want the username limit (50) to stop them", allowed)
	}
	// Another username is not affected.
	if !s.reserveLogin("user:other", "ip:192.0.2.10") {
		t.Error("another username is throttled by the lockout of admin")
	}
}

// A username that cannot exist is not stored in the audit log or in the
// limiter keys as it is: a client without credentials could otherwise write
// megabytes per request. The answer is the one for an unknown user.
func TestOverlongUsernameIsBounded(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	long := strings.Repeat("u", 1<<20)
	var out map[string]any
	if st := en.bearer("").do("POST", "/api/v1/auth/login", map[string]string{"username": long, "password": password}, &out); st != 401 || out["code"] != "bad_login" {
		t.Fatalf("overlong username: %d %v, want 401 bad_login", st, out)
	}
	var unknown map[string]any
	if st := en.bearer("").do("POST", "/api/v1/auth/login", map[string]string{"username": "nobody", "password": password}, &unknown); st != 401 || unknown["message"] != out["message"] {
		t.Fatalf("unknown user: %d %v, want the same answer as %v", st, unknown, out)
	}
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "login_failed", Limit: 10})
	if err != nil || len(es) == 0 {
		t.Fatalf("no audit entry: %v %v", es, err)
	}
	for _, e := range es {
		if len(e.Actor) > 200 || len(e.Details) > 200 {
			t.Errorf("audit entry has %d bytes of actor and %d of details", len(e.Actor), len(e.Details))
		}
	}
	// The attempts still count against the address, or they could be sent
	// without limit (each one costs a password hash).
	var last int
	for range 60 {
		last = en.bearer("").do("POST", "/api/v1/auth/login", map[string]string{"username": long, "password": password}, nil)
	}
	if last != 429 {
		t.Errorf("60 overlong usernames from one address: last answer %d, want 429", last)
	}
}

// The user and address counters only count attempts that did not succeed:
// logins of many users behind one address (a proxy) must not lock it, but a
// success must not clear the failures somebody else caused either.
func TestSuccessfulLoginsDoNotFillTheAddressLimit(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c := en.bearer("")
	login := func(user, pw string) int {
		return c.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": pw}, nil)
	}
	// 40 failures for 40 different names (so no pair or user limit applies).
	for i := range 40 {
		if st := login("nouser"+strconv.Itoa(i), "wrong password!"); st != 401 {
			t.Fatalf("failure %d: %d", i, st)
		}
	}
	// Any number of successful logins pass; they would lock the address
	// after the 10th when each one stayed counted.
	for i := range 30 {
		if st := login("alice", password); st != 200 {
			t.Fatalf("successful login %d: %d, want 200", i+1, st)
		}
	}
	// The 40 failures are still counted: 10 more are checked (the 50th
	// reaches the limit), the 11th is refused.
	for i := range 10 {
		if st := login("nouser-b"+strconv.Itoa(i), "wrong password!"); st != 401 {
			t.Fatalf("failure %d after the successes: %d, want 401", 41+i, st)
		}
	}
	if st := login("nouser-c", "wrong password!"); st != 429 {
		t.Errorf("failure 51: %d, want 429: successful logins cleared the failures of the address", st)
	}
}

// The same for the username: successful logins of one user from one address
// do not lock that user from other addresses (the limit is 50 per name).
func TestSuccessfulLoginsDoNotFillTheUserLimit(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	s := en.srv.Config.Handler.(*Server)
	c := en.bearer("")
	for i := range 60 {
		if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": password}, nil); st != 200 {
			t.Fatalf("successful login %d: %d, want 200", i+1, st)
		}
	}
	for i := range 4 {
		if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "wrong password!"}, nil); st != 401 {
			t.Fatalf("failure %d: %d, want 401", i+1, st)
		}
	}
	if !s.userLimit.Allowed("user:alice") {
		t.Error("the user is locked by successful logins")
	}
}

// A login that only lacks the second factor has a right password: it does
// not count as a failure either.
func TestLoginsWaitingForTheCodeDoNotFillTheLimit(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	alice := en.session("alice")
	var setup totpSetup
	if st := alice.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	if st := alice.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code(t, setup.Secret, time.Now())}, nil); st != 200 {
		t.Fatal(st)
	}
	for i := range 60 {
		if st, out := en.login("alice", password, ""); st != 401 || out["code"] != "totp_required" {
			t.Fatalf("login %d without a code: %d %v, want 401 totp_required", i+1, st, out)
		}
	}
}

// enrollTOTP turns the second factor on for alice and returns the secret.
func enrollTOTP(t *testing.T, en *env) string {
	t.Helper()
	alice := en.session("alice")
	var setup totpSetup
	if st := alice.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	if st := alice.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code(t, setup.Secret, time.Now())}, nil); st != 200 {
		t.Fatal(st)
	}
	return setup.Secret
}

// A request without a code (right password, second factor missing) gives
// back its own slot only. It must not clear the wrong codes that came before
// it: somebody who knows the password could otherwise guess codes for ever by
// putting a request without a code between two guesses.
func TestRequestWithoutCodeDoesNotResetTheWrongCodes(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	enrollTOTP(t, en)
	var throttledIn int
	for round := 1; round <= 6 && throttledIn == 0; round++ {
		st, out := en.login("alice", password, "000000")
		if st == 429 {
			throttledIn = round
			break
		}
		if st != 401 {
			t.Fatalf("round %d, wrong code: %d %v, want 401", round, st, out)
		}
		if st, out := en.login("alice", password, ""); st != 401 && st != 429 || st == 401 && out["code"] != "totp_required" {
			t.Fatalf("round %d, no code: %d %v, want totp_required or throttled", round, st, out)
		}
	}
	// A wrong code counts twice (the attempt and the failure), so the pair
	// (5) is full after two rounds and the third is refused.
	if throttledIn != 3 {
		t.Fatalf("the wrong codes were refused in round %d, want round 3: a request without a code reset the count", throttledIn)
	}
	if st, _ := en.login("alice", password, ""); st != 429 {
		t.Errorf("after the lockout: %d, want 429", st)
	}
}

// A wrong code keeps its slot: it is a failed guess. Two of them (two slots
// each: the attempt and the failure) and the third attempt that reaches the
// limit are checked, the fourth is refused.
func TestWrongCodeKeepsItsSlot(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	enrollTOTP(t, en)
	for i := range 3 {
		if st, out := en.login("alice", password, "000000"); st != 401 || out["code"] == "totp_required" {
			t.Fatalf("wrong code %d: %d %v, want 401", i+1, st, out)
		}
	}
	if st, _ := en.login("alice", password, "000000"); st != 429 {
		t.Errorf("4th wrong code: %d, want 429: a wrong code gave its slot back", st)
	}
}

// Names that cannot belong to a user share one limiter key. No valid name may
// produce that key, or somebody could lock out a real user by sending
// invalid names from many addresses.
func TestInvalidNamesDoNotLockARealUserNamedInvalid(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, trustProxy(t, "127.0.0.0/8", "::1/128"))
	if _, err := admin.CreateUser(t.Context(), en.st, "test", "invalid", password, auth.RoleApprover); err != nil {
		t.Fatal(err)
	}
	for i := range 50 {
		xff := "203.0.113." + strconv.Itoa(i+1)
		if st := loginFrom(t, en, xff, fmt.Sprintf("not a name %d", i), "wrong password!"); st != 401 {
			t.Fatalf("invalid name %d: %d, want 401", i+1, st)
		}
	}
	// The shared key is full: more invalid names, from yet another address,
	// are refused.
	if st := loginFrom(t, en, "198.51.100.1", "not a name x", "wrong password!"); st != 429 {
		t.Fatalf("51st invalid name: %d, want 429 from the shared key", st)
	}
	if st := loginFrom(t, en, "198.51.100.2", "invalid", password); st != 200 {
		t.Errorf("the user invalid is locked out by invalid names: %d, want 200", st)
	}
}

// The longest valid name (64 bytes) is a name like any other; one more byte
// is not a name, is counted under the shared key and is cut in the audit log.
func TestUsernameLengthBoundary(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	valid := strings.Repeat("a", 64)
	if _, err := admin.CreateUser(t.Context(), en.st, "test", valid, password, auth.RoleApprover); err != nil {
		t.Fatal(err)
	}
	if st, out := en.login(valid, password, ""); st != 200 {
		t.Fatalf("64-byte name: %d %v, want 200", st, out)
	}
	if st, _ := en.login(valid+"a", password, ""); st != 401 {
		t.Fatalf("65-byte name: %d, want 401", st)
	}
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "login_failed", Limit: 10})
	if err != nil || len(es) != 1 {
		t.Fatalf("audit: %v %v, want one login_failed", es, err)
	}
	if want := "user:" + valid + "... (65 bytes)"; es[0].Actor != want {
		t.Errorf("actor %q, want %q", es[0].Actor, want)
	}
}

func TestAuditName(t *testing.T) {
	t.Parallel()
	three := strings.Repeat("\u20ac", 30) // 90 bytes, 3 bytes each
	for _, c := range []struct{ in, want string }{
		{"alice", "alice"},
		{strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{strings.Repeat("a", 65), strings.Repeat("a", 64) + "... (65 bytes)"},
		// Byte 64 is inside the 22nd euro sign: the cut moves back to 63.
		{three, strings.Repeat("\u20ac", 21) + "... (90 bytes)"},
		{"", ""},
	} {
		got := auditName(c.in)
		if got != c.want || !utf8.ValidString(got) {
			t.Errorf("auditName(%d bytes) = %q, want %q", len(c.in), got, c.want)
		}
	}
}
