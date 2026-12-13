package main

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubGitHub answers every request to api.github.com from memory and lets
// every other request through, so that a test never reaches the real GitHub.
type stubGitHub struct {
	next http.RoundTripper
	mu   sync.Mutex
	hits []string
}

func (s *stubGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.github.com" {
		return s.next.RoundTrip(r)
	}
	s.mu.Lock()
	s.hits = append(s.hits, r.URL.Path)
	s.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"tag_name":"v99.0.0"}`)), Request: r,
	}, nil
}

func (s *stubGitHub) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.hits)
}

// The status page of a server started by serve shows the update hint when
// ui.update_check is not set (the default is on) and when it is true, and
// does not when it is false. The lookup goes to the stub, never to GitHub.
func TestServeUpdateCheckDefaultOn(t *testing.T) {
	for _, tc := range []struct {
		name, ui string
		want     bool
	}{
		{"unset", "", true},
		{"explicit true", "ui:\n  update_check: true\n", true},
		{"explicit false", "ui:\n  update_check: false\n", false},
		{"quoted false", "ui:\n  update_check: \"false\"\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubGitHub{next: http.DefaultTransport}
			old := http.DefaultTransport
			http.DefaultTransport = stub
			t.Cleanup(func() { http.DefaultTransport = old })

			addr := freePort(t)
			cfg, _ := writeConfig(t, addr)
			if tc.ui != "" {
				b, err := os.ReadFile(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(cfg, append(b, tc.ui...), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if code, _, e := cli(t, "a long enough password\n", "-config", cfg, "user", "add", "boss", "admin"); code != 0 {
				t.Fatalf("user add: %d %s", code, e)
			}
			stop := serveFor(t, cfg, addr)
			defer stop()

			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := c.PostForm("http://"+addr+"/login", url.Values{"username": {"boss"}, "password": {"a long enough password"}, "next": {"/"}})
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("login: %d", resp.StatusCode)
			}
			var body string
			for range 100 {
				r, err := c.Get("http://" + addr + "/status")
				if err != nil {
					t.Fatal(err)
				}
				b, _ := io.ReadAll(r.Body)
				r.Body.Close()
				body = string(b)
				if r.StatusCode != http.StatusOK {
					t.Fatalf("/status: %d", r.StatusCode)
				}
				if !tc.want || strings.Contains(body, "v99.0.0") {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			got := strings.Contains(body, `id="status-updates"`)
			if got != tc.want {
				t.Errorf("ui %q: status page shows the update section = %v, want %v", tc.ui, got, tc.want)
			}
			if !tc.want && stub.calls() != 0 {
				t.Errorf("ui %q: the check is off, but GitHub was asked %d time(s)", tc.ui, stub.calls())
			}
			if tc.want && stub.calls() == 0 {
				t.Errorf("ui %q: the check is on, but GitHub was not asked", tc.ui)
			}
		})
	}
}
