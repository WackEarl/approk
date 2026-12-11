package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/WackEarl/approk/internal/store"
	"sync"
	"testing"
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
