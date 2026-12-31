package server

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// cookieEnv starts a server with the given base_url and trusted proxies.
func cookieEnv(t *testing.T, baseURL string, trusted ...string) *env {
	t.Helper()
	var opts envOptions
	opts.beforeStart = func(_ *engine.Engine, cfg *config.Config, _ *store.Store) {
		cfg.Server.BaseURL = baseURL
		for _, n := range trusted {
			cfg.TrustedProxyNets = append(cfg.TrustedProxyNets, netip.MustParsePrefix(n))
		}
	}
	return newEnvWith(t, opts)
}

// signInAndOut signs in through the API with the given X-Forwarded-Proto and
// signs out again, and reports the Secure flag of the cookie that sign-in set
// and of the one that sign-out sent to delete it.
func signInAndOut(t *testing.T, en *env, xfp string) (in, out bool) {
	t.Helper()
	do := func(r *http.Request) *http.Response {
		t.Helper()
		if xfp != "" {
			r.Header.Set("X-Forwarded-Proto", xfp)
		}
		resp, err := noRedirect().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, en.srv.URL+"/api/v1/auth/login",
		strings.NewReader(`{"username": "alice", "password": "`+password+`"}`))
	r.Header.Set("Content-Type", "application/json")
	resp := do(r)
	var login struct {
		CSRF string `json:"csrf_token"`
	}
	decodeBody(t, resp, &login)
	ck := sessionCookieOf(resp)
	if resp.StatusCode != http.StatusOK || ck == nil {
		t.Fatalf("login: %d, cookie %v", resp.StatusCode, ck)
	}
	lo, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, en.srv.URL+"/api/v1/auth/logout", nil)
	lo.Header.Set("X-CSRF-Token", login.CSRF)
	lo.AddCookie(&http.Cookie{Name: sessionCookie, Value: ck.Value})
	cleared := sessionCookieOf(do(lo))
	if cleared == nil {
		t.Fatal("logout: no session cookie")
	}
	return ck.Secure, cleared.Secure
}

// The sign-in and sign-out cookies are Secure when base_url is https, or
// when a trusted proxy says X-Forwarded-Proto: https; the header of any other
// peer is ignored.
func TestSessionCookieSecure(t *testing.T) {
	t.Parallel()
	const (
		httpURL  = "http://approk.example"
		httpsURL = "https://approk.example"
		loopback = "127.0.0.0/8"
		other    = "203.0.113.0/24" // the test peer 127.0.0.1 is not in it
	)
	for _, tt := range []struct {
		name    string
		baseURL string
		trusted []string
		xfp     string
		want    bool
	}{
		{"https base_url", httpsURL, nil, "", true},
		{"https base_url, header http", httpsURL, nil, "http", true},
		{"http base_url, no header", httpURL, nil, "", false},
		{"trusted proxy says https", httpURL, []string{loopback}, "https", true},
		{"trusted proxy says HTTPS (case)", httpURL, []string{loopback}, " HTTPS ", true},
		{"trusted proxy says http", httpURL, []string{loopback}, "http", false},
		{"trusted proxy, no header", httpURL, []string{loopback}, "", false},
		{"trusted proxy, last entry decides: http", httpURL, []string{loopback}, "https, http", false},
		{"trusted proxy, last entry decides: https", httpURL, []string{loopback}, "http, https", true},
		{"https from a peer that is not trusted", httpURL, []string{other}, "https", false},
		{"https with no trusted proxies at all", httpURL, nil, "https", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			en := cookieEnv(t, tt.baseURL, tt.trusted...)
			in, out := signInAndOut(t, en, tt.xfp)
			if in != tt.want {
				t.Errorf("sign-in cookie Secure = %v, want %v", in, tt.want)
			}
			if out != tt.want {
				t.Errorf("sign-out cookie Secure = %v, want %v", out, tt.want)
			}
		})
	}
}

// A request that came in over TLS gets Secure cookies although base_url is
// http://, whatever the proxy settings and headers say.
func TestSecureCookieOverTLS(t *testing.T) {
	t.Parallel()
	en := cookieEnv(t, "http://approk.example")
	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.RemoteAddr = "203.0.113.9:4000"
	if en.s.secureCookie(r) {
		t.Fatal("plain request from an untrusted peer: Secure, want not")
	}
	r.TLS = &tls.ConnectionState{}
	if !en.s.secureCookie(r) {
		t.Error("request with r.TLS set: not Secure, want Secure")
	}
}
