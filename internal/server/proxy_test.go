package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// loginFrom posts a login with the given X-Forwarded-For header.
func loginFrom(t *testing.T, en *env, xff, user, pass string) int {
	t.Helper()
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, user, pass)
	r, _ := http.NewRequest(http.MethodPost, en.srv.URL+"/api/v1/auth/login", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if xff != "" {
		r.Header.Set("X-Forwarded-For", xff)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func trustProxy(t *testing.T, nets ...string) {
	t.Helper()
	beforeStart = func(_ *engine.Engine, cfg *config.Config, _ *store.Store) {
		for _, n := range nets {
			cfg.TrustedProxyNets = append(cfg.TrustedProxyNets, netip.MustParsePrefix(n))
		}
	}
	t.Cleanup(func() { beforeStart = nil })
}

// Behind a trusted reverse proxy, the per-IP login throttle applies to the
// client address from X-Forwarded-For, so failures of one client do not
// lock out everybody else.
func TestLoginThrottlePerClientBehindProxy(t *testing.T) {
	trustProxy(t, "127.0.0.0/8", "::1/128")
	en := newEnv(t)
	for i := range 50 {
		if st := loginFrom(t, en, "203.0.113.5", fmt.Sprintf("nobody%d", i), "wrong password!"); st != 401 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	if st := loginFrom(t, en, "203.0.113.5", "alice", password); st != 429 {
		t.Fatalf("failing client not throttled: %d", st)
	}
	if st := loginFrom(t, en, "198.51.100.7", "alice", password); st != 200 {
		t.Fatalf("other client locked out by someone else's failures: %d", st)
	}
	// A client cannot escape the throttle by prepending its own entries.
	if st := loginFrom(t, en, "198.51.100.99, 203.0.113.5", "alice", password); st != 429 {
		t.Fatalf("spoofed X-Forwarded-For entry was used: %d", st)
	}
}

// Without trusted proxies X-Forwarded-For is ignored: a client cannot pick
// a fresh address for every attempt.
func TestLoginThrottleIgnoresForwardedForByDefault(t *testing.T) {
	en := newEnv(t)
	for i := range 50 {
		if st := loginFrom(t, en, fmt.Sprintf("203.0.113.%d", i), fmt.Sprintf("nobody%d", i), "wrong password!"); st != 401 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	if st := loginFrom(t, en, "198.51.100.7", "alice", password); st != 429 {
		t.Fatalf("X-Forwarded-For from an untrusted peer was used: %d", st)
	}
}

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	cases := []struct {
		remote, xff string
		trusted     []netip.Prefix
		want        string
	}{
		{"192.0.2.1:1234", "", nil, "192.0.2.1"},
		{"192.0.2.1:1234", "203.0.113.5", nil, "192.0.2.1"},
		{"192.0.2.1:1234", "203.0.113.5", trusted, "192.0.2.1"},
		{"10.1.2.3:1234", "203.0.113.5", trusted, "203.0.113.5"},
		{"10.1.2.3:1234", "198.51.100.1, 203.0.113.5, 10.9.9.9", trusted, "203.0.113.5"},
		{"10.1.2.3:1234", "10.9.9.9, 10.8.8.8", trusted, "10.9.9.9"},
		{"10.1.2.3:1234", "garbage", trusted, "10.1.2.3"},
		{"10.1.2.3:1234", "", trusted, "10.1.2.3"},
		{"[::ffff:10.1.2.3]:1234", "[2001:db8::1]:443", trusted, "2001:db8::/64"},
		{"[2001:db8:1:2:3:4:5:6]:1234", "", nil, "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:ffff::1]:1234", "", nil, "2001:db8:1:2::/64"},
		{"[::ffff:192.0.2.9]:1234", "", nil, "192.0.2.9"},
		{"10.1.2.3:1234", "2001:db8:7:8::aa", trusted, "2001:db8:7:8::/64"},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := clientIP(r, c.trusted); got != c.want {
			t.Errorf("clientIP(%s, %q) = %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}
