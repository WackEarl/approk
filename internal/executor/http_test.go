package executor

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
)

const testToken = "s3cr3t-token-value"

// httpTarget is a fake API that records every request.
type httpTarget struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []recorded
	// handle answers a request; nil answers 200 {"ok":true}.
	handle func(w http.ResponseWriter, r *http.Request)
}

type recorded struct {
	Method, URI, Body string
	Header            http.Header
}

func newHTTPTarget(t *testing.T, tlsServer bool) *httpTarget {
	t.Helper()
	ht := &httpTarget{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ht.mu.Lock()
		ht.reqs = append(ht.reqs, recorded{r.Method, r.RequestURI, string(b), r.Header.Clone()})
		handle := ht.handle
		ht.mu.Unlock()
		if handle != nil {
			handle(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true,"server":{"name":"wiki","state":"unlocked"},"items":[{"id":7}]}`)
	})
	if tlsServer {
		ht.Server = httptest.NewTLSServer(h)
	} else {
		ht.Server = httptest.NewServer(h)
	}
	t.Cleanup(ht.Close)
	return ht
}

func (ht *httpTarget) requests() []recorded {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	return append([]recorded(nil), ht.reqs...)
}

func (ht *httpTarget) setHandler(f func(w http.ResponseWriter, r *http.Request)) {
	ht.mu.Lock()
	ht.handle = f
	ht.mu.Unlock()
}

// httpConfig is an alias configuration for the fake API at base.
func httpConfig(base string) config.Executor {
	return config.Executor{
		Type:    "http",
		BaseURL: base + "/api",
		Headers: map[string]config.HTTPHeader{
			"Authorization": {Env: "APPROK_TEST_HTTP_TOKEN", Prefix: "Bearer "},
			"X-Client":      {Value: "approk"},
		},
		Requests: map[string]config.HTTPRequest{
			"unlock": {
				Method: "POST", Path: "/servers/${server}/unlock",
				Query:  map[string]string{"minutes": "${minutes}"},
				JSON:   map[string]any{"server": "${server}", "note": "by approk", "n": 1},
				Expect: config.HTTPExpect{Status: []int{200, 204}, JSON: []config.HTTPJSONCheck{{Path: "ok", Equals: true}, {Path: "$.server.name", Equals: "${server}"}}},
			},
			"status": {
				Method: "GET", Path: "/servers/${server}", ReadOnly: true,
				Expect: config.HTTPExpect{JSON: []config.HTTPJSONCheck{{Path: "items.0.id", Equals: 7}, {Path: "server.state", Exists: true}}},
			},
			"form": {
				Method: "POST", Path: "/form",
				Form:    map[string]string{"q": "${server}"},
				Headers: map[string]config.HTTPHeader{"X-Extra": {Value: "1"}},
			},
		},
	}
}

func newHTTPExec(t *testing.T, c config.Executor) *HTTP {
	t.Helper()
	t.Setenv("APPROK_TEST_HTTP_TOKEN", testToken)
	ex, err := New("api", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return ex.(*HTTP)
}

func params(kv ...string) map[string]string {
	env := map[string]string{"APPROK_RUN_ID": "run1"}
	for i := 0; i+1 < len(kv); i += 2 {
		env["APPROK_PARAM_"+strings.ToUpper(kv[i])] = kv[i+1]
	}
	return env
}

func httpExec(t *testing.T, h *HTTP, mode Mode, code string, env map[string]string, timeout time.Duration) (ExecResult, string, error) {
	t.Helper()
	s, err := h.Prepare(context.Background(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	res, err := s.Exec(context.Background(), ExecRequest{Mode: mode, Part: "p", Language: HTTPLanguage, Code: code, Env: env, Timeout: timeout}, &log)
	return res, log.String(), err
}

func TestHTTPConfigValidation(t *testing.T) {
	t.Setenv("APPROK_TEST_HTTP_TOKEN", testToken)
	good := httpConfig("https://api.internal:8443")
	if _, err := New("api", good, Options{}); err != nil {
		t.Fatalf("valid config refused: %v", err)
	}
	cases := map[string]struct {
		mod  func(c *config.Executor)
		want string
	}{
		"no base":         {func(c *config.Executor) { c.BaseURL = "" }, "base_url must be"},
		"ftp":             {func(c *config.Executor) { c.BaseURL = "ftp://x" }, "scheme must be http or https"},
		"credentials":     {func(c *config.Executor) { c.BaseURL = "https://u:p@x" }, "must not contain credentials"},
		"query":           {func(c *config.Executor) { c.BaseURL = "https://x/?a=1" }, "must not contain credentials, a query"},
		"placeholder":     {func(c *config.Executor) { c.BaseURL = "https://x/${p}" }, "must not contain placeholders"},
		"tls on http":     {func(c *config.Executor) { c.BaseURL = "http://x"; c.TLS.CAFile = "/ca.pem" }, "tls needs an https base_url"},
		"no requests":     {func(c *config.Executor) { c.Requests = nil }, "at least one entry in requests"},
		"big response":    {func(c *config.Executor) { c.MaxResponseBytes = 2 << 20 }, "max_response_bytes"},
		"redirect hosts":  {func(c *config.Executor) { c.RedirectHosts = []string{"x:443"} }, "needs follow_redirects"},
		"bad redirect":    {func(c *config.Executor) { c.FollowRedirects = true; c.RedirectHosts = []string{"https://x"} }, "must be host:port"},
		"host header":     {func(c *config.Executor) { c.Headers["host"] = config.HTTPHeader{Value: "evil"} }, "header host is set by approk"},
		"two sources":     {func(c *config.Executor) { c.Headers["X-A"] = config.HTTPHeader{Value: "a", Env: "B"} }, "exactly one of value, env and file"},
		"crlf":            {func(c *config.Executor) { c.Headers["X-A"] = config.HTTPHeader{Value: "a\r\nX-B: c"} }, "line breaks"},
		"header template": {func(c *config.Executor) { c.Headers["X-A"] = config.HTTPHeader{Value: "${server}"} }, "cannot contain placeholders"},
		"method": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "CONNECT", Path: "/"}
		}, "method must be one of"},
		"relative path": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "x"}
		}, "path must start with /"},
		"dotdot": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/a/../b"}
		}, ". or .. segments"},
		"query in path": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/a?b=1"}
		}, "must not contain a query"},
		"bad placeholder": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/${Server}"}
		}, "invalid placeholder"},
		"unterminated": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/${server"}
		}, "unterminated placeholder"},
		"get body": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/", JSON: map[string]any{"a": 1}}
		}, "GET cannot have a body"},
		"json and form": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "POST", Path: "/", JSON: "a", Form: map[string]string{"a": "b"}}
		}, "json or form, not both"},
		"read only post": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "POST", Path: "/", ReadOnly: true}
		}, "read_only only applies to GET and HEAD"},
		"status": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/", Expect: config.HTTPExpect{Status: []int{42}}}
		}, "not an HTTP status"},
		"check without kind": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/", Expect: config.HTTPExpect{JSON: []config.HTTPJSONCheck{{Path: "a"}}}}
		}, "exactly one of equals and exists"},
		"empty json path": {func(c *config.Executor) {
			c.Requests["x"] = config.HTTPRequest{Method: "GET", Path: "/", Expect: config.HTTPExpect{JSON: []config.HTTPJSONCheck{{Path: "a..b", Exists: true}}}}
		}, "empty segment"},
		"request name": {func(c *config.Executor) {
			c.Requests["Bad Name"] = config.HTTPRequest{Method: "GET", Path: "/"}
		}, "invalid request name"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := httpConfig("https://api.internal:8443")
			tc.mod(&c)
			_, err := New("api", c, Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

// A missing secret fails at startup with the source, never a value.
func TestHTTPSecretSources(t *testing.T) {
	c := httpConfig("https://api.internal")
	t.Setenv("APPROK_TEST_HTTP_TOKEN", "")
	if _, err := New("api", c, Options{}); err == nil || !strings.Contains(err.Error(), "APPROK_TEST_HTTP_TOKEN is empty or not set") {
		t.Fatalf("missing env: %v", err)
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "token")
	os.WriteFile(f, []byte(testToken+"\n"), 0o600)
	c.Headers["Authorization"] = config.HTTPHeader{File: f, Prefix: "Token "}
	ex, err := New("api", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ex.(*HTTP).secrets.get("Authorization"); err != nil || got != "Token "+testToken {
		t.Fatalf("secret from file %q", got)
	}
	c.Headers["Authorization"] = config.HTTPHeader{File: filepath.Join(dir, "missing")}
	if _, err := New("api", c, Options{}); err == nil || !strings.Contains(err.Error(), "cannot read file") {
		t.Fatalf("missing file: %v", err)
	}
}

func TestHTTPPlanChecksTheRequestsAndHidesSecrets(t *testing.T) {
	h := newHTTPExec(t, httpConfig("https://api.internal:8443"))
	lines, err := h.Plan("# unlock it\ncall unlock\n\ncall status\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`send POST https://api.internal:8443/api/servers/${server}/unlock?minutes=${minutes} with JSON body {"n":1,"note":"by approk","server":"${server}"}, headers Authorization: <secret from env APPROK_TEST_HTTP_TOKEN>, X-Client: "approk"; expect status 200 or 204, ok == true, $.server.name == "${server}"`,
		`send GET https://api.internal:8443/api/servers/${server}, headers Authorization: <secret from env APPROK_TEST_HTTP_TOKEN>, X-Client: "approk"; expect status 2xx, items.0.id == 7, server.state exists (read-only: also sent in a dry run)`,
	}
	if len(lines) != 2 || lines[0] != want[0] || lines[1] != want[1] {
		t.Fatalf("plan:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	for _, l := range lines {
		if strings.Contains(l, testToken) {
			t.Fatal("plan shows the secret")
		}
	}
	for code, want := range map[string]string{
		"call nope":       `request "nope" is not configured for executor api (configured: form, status, unlock)`,
		"unlock":          `expected "call <request>"`,
		"call unlock now": `expected "call <request>"`,
		"get unlock":      `expected "call <request>"`,
		"# nothing":       "no request",
	} {
		if _, err := h.Plan(code); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", code, err, want)
		}
	}
}

func TestHTTPCallSendsTheConfiguredRequest(t *testing.T) {
	ht := newHTTPTarget(t, false)
	h := newHTTPExec(t, httpConfig(ht.URL))
	res, log, err := httpExec(t, h, ModeRun, "call unlock\ncall form", params("server", "wiki", "minutes", "15"), 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v err %v log %s", res, err, log)
	}
	reqs := ht.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests %+v", reqs)
	}
	r := reqs[0]
	if r.Method != http.MethodPost || r.URI != "/api/servers/wiki/unlock?minutes=15" {
		t.Fatalf("request %s %s", r.Method, r.URI)
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("X-Client") != "approk" || r.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("headers %v", r.Header)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(r.Body), &body); err != nil || body["server"] != "wiki" || body["note"] != "by approk" || body["n"] != float64(1) {
		t.Fatalf("body %s", r.Body)
	}
	f := reqs[1]
	if f.Body != "q=wiki" || f.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || f.Header.Get("X-Extra") != "1" {
		t.Fatalf("form request %+v", f)
	}
	for _, s := range []string{"sending POST " + ht.URL + "/api/servers/wiki/unlock?minutes=15 (request unlock)", "response: 200 OK", "ok: ok == true", `ok: $.server.name == "wiki"`} {
		if !strings.Contains(log, s) {
			t.Errorf("log lacks %q:\n%s", s, log)
		}
	}
	if strings.Contains(log, testToken) {
		t.Fatal("log shows the secret")
	}
	if res.Sandbox != h.Isolation() || !strings.HasPrefix(res.Sandbox, "http API at "+ht.URL+"/api, allowlist ") {
		t.Fatalf("sandbox line %q", res.Sandbox)
	}
}

// Parameters fill placeholders as data: they cannot add path segments,
// queries, JSON structure or headers.
func TestHTTPParametersCannotChangeTheRequest(t *testing.T) {
	ht := newHTTPTarget(t, false)
	h := newHTTPExec(t, httpConfig(ht.URL))
	for _, v := range []string{"../admin", "a/b", "..", ".", "", `a\b`} {
		_, _, err := httpExec(t, h, ModeRun, "call unlock", params("server", v, "minutes", "1"), time.Second)
		if err == nil || !strings.Contains(err.Error(), "not allowed in a path segment") {
			t.Errorf("server %q: %v", v, err)
		}
	}
	if n := len(ht.requests()); n != 0 {
		t.Fatalf("%d requests sent for refused values", n)
	}
	ht.setHandler(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"ok":true,"server":{"name":"x?y=1#z"}}`)
	})
	evil := `x?y=1#z`
	res, log, err := httpExec(t, h, ModeRun, "call unlock", params("server", evil, "minutes", `1&admin=1`), time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v err %v log %s", res, err, log)
	}
	r := ht.requests()[0]
	if r.URI != "/api/servers/x%3Fy=1%23z/unlock?minutes=1%26admin%3D1" {
		t.Fatalf("uri %s", r.URI)
	}
	var body map[string]any
	json.Unmarshal([]byte(r.Body), &body)
	if body["server"] != evil {
		t.Fatalf("body %s", r.Body)
	}
	// A JSON-looking value stays a string.
	ht.setHandler(nil)
	if _, _, err := httpExec(t, h, ModeRun, "call form", params("server", `{"a":1}`), time.Second); err != nil {
		t.Fatal(err)
	}
	if _, _, err := httpExec(t, h, ModeRun, "call unlock", params("minutes", "1"), time.Second); err == nil || !strings.Contains(err.Error(), "parameter server is not set") {
		t.Fatalf("missing parameter: %v", err)
	}
}

func TestHTTPExpectations(t *testing.T) {
	ht := newHTTPTarget(t, false)
	h := newHTTPExec(t, httpConfig(ht.URL))
	env := params("server", "wiki", "minutes", "1")
	cases := map[string]struct {
		status int
		body   string
		want   string
	}{
		"status":       {500, `{"ok":true}`, "unexpected status 500; expected status 200 or 204"},
		"redirect":     {302, ``, "unexpected status 302"},
		"value":        {200, `{"ok":false,"server":{"name":"wiki"}}`, "failed: ok is false; expected true"},
		"missing":      {200, `{"ok":true}`, `failed: $.server.name does not exist; expected "wiki"`},
		"other server": {200, `{"ok":true,"server":{"name":"git"}}`, `failed: $.server.name is "git"; expected "wiki"`},
		"not json":     {200, `<html>`, "response body is not a JSON document"},
		"two docs":     {200, `{"ok":true} {}`, "response body is not a JSON document"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ht.setHandler(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			res, log, err := httpExec(t, h, ModeRun, "call unlock\ncall status", env, time.Second)
			if err != nil || res.ExitCode != 1 {
				t.Fatalf("res %+v err %v", res, err)
			}
			if !strings.Contains(log, tc.want) || strings.Contains(log, "request status") {
				t.Fatalf("log:\n%s\nwant %q and no second request", log, tc.want)
			}
		})
	}
	ht.setHandler(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	c := httpConfig(ht.URL)
	c.Requests["plain"] = config.HTTPRequest{Method: "DELETE", Path: "/cache"}
	h = newHTTPExec(t, c)
	if res, log, err := httpExec(t, h, ModeRun, "call plain", nil, time.Second); err != nil || !res.OK() {
		t.Fatalf("2xx default: %+v %v %s", res, err, log)
	}
}

func TestHTTPResponseSizeLimit(t *testing.T) {
	ht := newHTTPTarget(t, false)
	big := `{"ok":true,"pad":"` + strings.Repeat("x", 2000) + `"}`
	ht.setHandler(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, big) })
	c := httpConfig(ht.URL)
	c.MaxResponseBytes = 1024
	c.Requests["nocheck"] = config.HTTPRequest{Method: "GET", Path: "/big"}
	h := newHTTPExec(t, c)
	res, log, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), time.Second)
	if err != nil || res.ExitCode != 1 || !strings.Contains(log, "larger than 1024 bytes") {
		t.Fatalf("res %+v err %v log %s", res, err, log)
	}
	// Without JSON checks the body is not needed: the status decides.
	if res, _, err := httpExec(t, h, ModeRun, "call nocheck", nil, time.Second); err != nil || !res.OK() {
		t.Fatalf("status-only call: %+v %v", res, err)
	}
}

func TestHTTPRedirects(t *testing.T) {
	other := newHTTPTarget(t, false)
	ht := newHTTPTarget(t, false)
	ht.setHandler(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/same":
			http.Redirect(w, r, "/api/final", http.StatusFound)
		case "/api/away":
			http.Redirect(w, r, other.URL+"/landing", http.StatusFound)
		default:
			io.WriteString(w, `{"ok":true}`)
		}
	})
	c := httpConfig(ht.URL)
	c.Requests["same"] = config.HTTPRequest{Method: "GET", Path: "/same", Headers: map[string]config.HTTPHeader{"X-Key": {Env: "APPROK_TEST_HTTP_TOKEN"}}}
	c.Requests["away"] = config.HTTPRequest{Method: "GET", Path: "/away", Headers: map[string]config.HTTPHeader{"X-Key": {Env: "APPROK_TEST_HTTP_TOKEN"}}}

	// Default: redirects are not followed; the 302 is the response.
	h := newHTTPExec(t, c)
	if res, log, err := httpExec(t, h, ModeRun, "call same", nil, time.Second); err != nil || res.ExitCode != 1 || !strings.Contains(log, "unexpected status 302") {
		t.Fatalf("not followed: %+v %v %s", res, err, log)
	}

	c.FollowRedirects = true
	h = newHTTPExec(t, c)
	if res, log, err := httpExec(t, h, ModeRun, "call same", nil, time.Second); err != nil || !res.OK() {
		t.Fatalf("same origin: %+v %v %s", res, err, log)
	}
	if _, _, err := httpExec(t, h, ModeRun, "call away", nil, time.Second); err == nil || !strings.Contains(err.Error(), "not the base origin and not in redirect_hosts") {
		t.Fatalf("other host: %v", err)
	}
	if n := len(other.requests()); n != 0 {
		t.Fatalf("other host got %d requests", n)
	}

	c.RedirectHosts = []string{strings.TrimPrefix(other.URL, "http://")}
	h = newHTTPExec(t, c)
	if res, log, err := httpExec(t, h, ModeRun, "call away", nil, time.Second); err != nil || !res.OK() {
		t.Fatalf("redirect host: %+v %v %s", res, err, log)
	}
	got := other.requests()
	if len(got) != 1 {
		t.Fatalf("other host requests %+v", got)
	}
	for _, k := range []string{"Authorization", "X-Key", "X-Client"} {
		if got[0].Header.Get(k) != "" {
			t.Errorf("header %s sent to the redirect host", k)
		}
	}
}

func TestHTTPDryRunSendsOnlyReadOnlyRequests(t *testing.T) {
	ht := newHTTPTarget(t, false)
	h := newHTTPExec(t, httpConfig(ht.URL))
	res, log, err := httpExec(t, h, ModeDryRun, "call unlock\ncall status", params("server", "wiki", "minutes", "5"), time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("res %+v err %v log %s", res, err, log)
	}
	reqs := ht.requests()
	if len(reqs) != 1 || reqs[0].Method != http.MethodGet {
		t.Fatalf("dry run sent %+v", reqs)
	}
	if !strings.Contains(log, "would send POST "+ht.URL+"/api/servers/wiki/unlock?minutes=5 (request unlock); nothing sent in a dry run") {
		t.Fatalf("log %s", log)
	}
}

func TestHTTPTimeoutAndCancel(t *testing.T) {
	ht := newHTTPTarget(t, false)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	ht.setHandler(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	h := newHTTPExec(t, httpConfig(ht.URL))
	res, log, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 200*time.Millisecond)
	if err != nil || !res.TimedOut || res.ExitCode != -1 || !strings.Contains(log, "approk stopped waiting") {
		t.Fatalf("timeout: %+v %v %s", res, err, log)
	}
	s, _ := h.Prepare(context.Background(), "run1")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	res, err = s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: HTTPLanguage, Code: "call status", Env: params("server", "wiki")}, io.Discard)
	if err != nil || !res.Canceled {
		t.Fatalf("cancel: %+v %v", res, err)
	}
}

// A server that echoes the token does not get it into the run log.
func TestHTTPLogMasksSecrets(t *testing.T) {
	ht := newHTTPTarget(t, false)
	ht.setHandler(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"server":{"name":%q}}`, r.Header.Get("Authorization"))
	})
	h := newHTTPExec(t, httpConfig(ht.URL))
	_, log, err := httpExec(t, h, ModeRun, "call unlock", params("server", "wiki", "minutes", "1"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log, testToken) || !strings.Contains(log, "[secret]") {
		t.Fatalf("log %s", log)
	}
}

func TestHTTPIgnoresProxyEnvironment(t *testing.T) {
	ht := newHTTPTarget(t, false)
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	h := newHTTPExec(t, httpConfig(ht.URL))
	if res, log, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), time.Second); err != nil || !res.OK() {
		t.Fatalf("%+v %v %s", res, err, log)
	}
}

func TestHTTPVerifiesTLS(t *testing.T) {
	ht := newHTTPTarget(t, true)
	h := newHTTPExec(t, httpConfig(ht.URL))
	if _, _, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 2*time.Second); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("unknown CA accepted: %v", err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ht.Certificate().Raw}), 0o600)
	c := httpConfig(ht.URL)
	c.TLS.CAFile = ca
	h = newHTTPExec(t, c)
	if res, log, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 2*time.Second); err != nil || !res.OK() {
		t.Fatalf("with ca_file: %+v %v %s", res, err, log)
	}
}

func TestHTTPIsolationCoversTheConfig(t *testing.T) {
	base := httpConfig("https://api.internal")
	iso := newHTTPExec(t, base).Isolation()
	changes := map[string]func(c *config.Executor){
		"base url": func(c *config.Executor) { c.BaseURL = "https://api.internal/v2" },
		"method":   func(c *config.Executor) { r := c.Requests["form"]; r.Method = "PUT"; c.Requests["form"] = r },
		"path":     func(c *config.Executor) { r := c.Requests["form"]; r.Path = "/other"; c.Requests["form"] = r },
		"expectation": func(c *config.Executor) {
			r := c.Requests["form"]
			r.Expect.Status = []int{200}
			c.Requests["form"] = r
		},
		"secret source": func(c *config.Executor) {
			c.Headers["Authorization"] = config.HTTPHeader{Env: "APPROK_TEST_HTTP_TOKEN"}
		},
		"plain header": func(c *config.Executor) { c.Headers["X-Client"] = config.HTTPHeader{Value: "other"} },
		"redirects":    func(c *config.Executor) { c.FollowRedirects = true },
		"max response": func(c *config.Executor) { c.MaxResponseBytes = 1000 },
		"new request":  func(c *config.Executor) { c.Requests["new"] = config.HTTPRequest{Method: "GET", Path: "/"} },
	}
	for name, mod := range changes {
		c := httpConfig("https://api.internal")
		mod(&c)
		if newHTTPExec(t, c).Isolation() == iso {
			t.Errorf("%s: isolation unchanged", name)
		}
	}
	// Rotating the secret value or the connect timeout is not a change.
	c := httpConfig("https://api.internal")
	c.ConnectTimeout = config.Duration(3 * time.Second)
	t.Setenv("APPROK_TEST_HTTP_TOKEN", "another-token")
	ex, err := New("api", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if ex.(*HTTP).Isolation() != iso {
		t.Error("secret value or connect_timeout changed the isolation")
	}
}

func TestHTTPSessionHasNoValues(t *testing.T) {
	h := newHTTPExec(t, httpConfig("https://api.internal"))
	s, err := h.Prepare(context.Background(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(context.Background(), "files/x", nil); err != nil {
		t.Errorf("files are dropped silently: %v", err)
	}
	if err := s.Put(context.Background(), "in/x", nil); err == nil {
		t.Error("input accepted")
	}
	if _, err := s.Get(context.Background(), "out/x", 10); err == nil {
		t.Error("output returned")
	}
	if _, err := s.Exec(context.Background(), ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: "call status"}, io.Discard); err == nil {
		t.Error("bash accepted")
	}
	if _, err := h.Prepare(context.Background(), "../x"); err == nil {
		t.Error("bad run id accepted")
	}
}

func TestHTTPProbeChecks(t *testing.T) {
	t.Setenv("APPROK_TEST_HTTP_TOKEN", testToken)
	c := httpConfig("https://api.internal")
	c.Probes = map[string]config.Probe{"status": {Code: "call status"}}
	// status uses ${server}: a probe has no parameters.
	if _, err := New("api", c, Options{}); err == nil || !strings.Contains(err.Error(), "probes.status: request \"status\" uses parameters") {
		t.Fatalf("probe with parameters: %v", err)
	}
	c.Requests["plain"] = config.HTTPRequest{Method: http.MethodGet, Path: "/health", ReadOnly: true}
	c.Requests["write"] = config.HTTPRequest{Method: http.MethodPost, Path: "/restart"}
	c.Requests["getnoflag"] = config.HTTPRequest{Method: http.MethodGet, Path: "/health"}
	for code, want := range map[string]string{
		"call write":             "is not read_only",
		"call getnoflag":         "is not read_only",
		"call nope":              "is not configured",
		"restart":                `expected "call <request>"`,
		"call plain\ncall write": "is not read_only",
	} {
		c.Probes = map[string]config.Probe{"p": {Code: code}}
		if _, err := New("api", c, Options{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", code, err, want)
		}
	}
	c.Probes = map[string]config.Probe{"p": {Code: "call plain"}}
	if _, err := New("api", c, Options{}); err != nil {
		t.Fatalf("read-only probe refused: %v", err)
	}
}

func TestHTTPParams(t *testing.T) {
	h := newHTTPExec(t, httpConfig("https://api.internal"))
	if got := h.Params("call unlock\ncall status"); strings.Join(got, ",") != "minutes,server" {
		t.Errorf("params %v", got)
	}
	if got := h.Params("call form"); strings.Join(got, ",") != "server" {
		t.Errorf("form params %v", got)
	}
	if got := h.Params("call nope"); got != nil {
		t.Errorf("unknown request: %v", got)
	}
}

// Reordering the accepted status codes is not a change of the request.
func TestHTTPIsolationIgnoresStatusOrder(t *testing.T) {
	a, b := httpConfig("https://api.internal"), httpConfig("https://api.internal")
	ra, rb := a.Requests["unlock"], b.Requests["unlock"]
	ra.Expect.Status, rb.Expect.Status = []int{200, 204}, []int{204, 200}
	a.Requests["unlock"], b.Requests["unlock"] = ra, rb
	if newHTTPExec(t, a).Isolation() != newHTTPExec(t, b).Isolation() {
		t.Error("the order of expect.status changed the isolation")
	}
	if len(ra.Expect.Status) != 2 || ra.Expect.Status[0] != 200 || rb.Expect.Status[0] != 204 {
		t.Error("the configuration was modified")
	}
}

// Review nit: a secret in a file is read again when the file changes, so
// rotating a token needs no restart. The value is never logged, the old one
// stays masked, and a file that can no longer be read is not used from memory.
func TestHTTPSecretFileIsReadAgainWhenItChanges(t *testing.T) {
	ht := newHTTPTarget(t, false)
	f := filepath.Join(t.TempDir(), "token")
	os.WriteFile(f, []byte("old-token-value-1\n"), 0o600)
	c := httpConfig(ht.URL)
	c.Headers["Authorization"] = config.HTTPHeader{File: f, Prefix: "Bearer "}
	t.Setenv("APPROK_TEST_HTTP_TOKEN", testToken)
	ex, err := New("api", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	h := ex.(*HTTP)
	auth := func() string {
		rs := ht.requests()
		return rs[len(rs)-1].Header.Get("Authorization")
	}
	if _, _, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 5*time.Second); err != nil || auth() != "Bearer old-token-value-1" {
		t.Fatalf("first request: %v %q", err, auth())
	}

	// Rotation: the next request uses the new value, without a restart.
	os.WriteFile(f, []byte("new-token-value-22\n"), 0o600)
	future := time.Now().Add(2 * time.Second)
	os.Chtimes(f, future, future) // a coarse file system clock must not hide the change
	if _, _, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 5*time.Second); err != nil || auth() != "Bearer new-token-value-22" {
		t.Fatalf("after rotation: %v %q", err, auth())
	}
	// An unchanged file is not read again (same value, no error).
	if _, _, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 5*time.Second); err != nil || auth() != "Bearer new-token-value-22" {
		t.Fatalf("unchanged: %v %q", err, auth())
	}

	// Both the new and the earlier value are masked in the log, even if a server echoes them.
	ht.setHandler(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"server":{"name":%q,"state":"x"},"items":[{"id":7}]}`, r.Header.Get("Authorization")+" old-token-value-1")
	})
	_, log, err := httpExec(t, h, ModeRun, "call unlock", params("server", "wiki", "minutes", "1"), 5*time.Second)
	if err != nil || strings.Contains(log, "new-token-value-22") || strings.Contains(log, "old-token-value-1") || !strings.Contains(log, "[secret]") {
		t.Fatalf("log %v %s", err, log)
	}

	// A file that is gone or empty fails the request (naming the file, no value) instead of using the old token.
	os.WriteFile(f, nil, 0o600)
	later := future.Add(2 * time.Second)
	os.Chtimes(f, later, later)
	before := len(ht.requests())
	_, _, err = httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "is empty") || strings.Contains(err.Error(), "token-value") || len(ht.requests()) != before {
		t.Fatalf("empty file: %v (requests %d -> %d)", err, before, len(ht.requests()))
	}
	os.Remove(f)
	_, _, err = httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "cannot read file "+f) || len(ht.requests()) != before {
		t.Fatalf("removed file: %v", err)
	}
	// Writing it back brings it back.
	os.WriteFile(f, []byte("third-token-value-333\n"), 0o600)
	if _, _, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 5*time.Second); err != nil || auth() != "Bearer third-token-value-333" {
		t.Fatalf("restored: %v %q", err, auth())
	}
}

// A secret from the environment stays what it was at startup.
func TestHTTPEnvSecretIsFixedAtStartup(t *testing.T) {
	ht := newHTTPTarget(t, false)
	h := newHTTPExec(t, httpConfig(ht.URL))
	t.Setenv("APPROK_TEST_HTTP_TOKEN", "changed-after-start")
	if _, _, err := httpExec(t, h, ModeRun, "call status", params("server", "wiki"), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := ht.requests()[0].Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Fatalf("Authorization %q", got)
	}
}

// clientCertServer is a TLS server that asks for a client certificate and
// records how many certificates each request brought.
func clientCertServer(t *testing.T, h http.Handler) (srv *httptest.Server, certs func() []int) {
	t.Helper()
	var mu sync.Mutex
	var seen []int
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, len(r.TLS.PeerCertificates))
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, func() []int { mu.Lock(); defer mu.Unlock(); return append([]int(nil), seen...) }
}

// writeClientCert writes a self-signed client certificate and key.
func writeClientCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "approk-test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(key)
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "client.pem"), filepath.Join(dir, "client.key")
	os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
	return certFile, keyFile
}

// Review nit: the TLS client certificate identifies approk to the base_url
// host only. A redirect to a host in redirect_hosts is a different service
// and does not get it (the connection to it is still verified with the CA).
func TestHTTPClientCertGoesOnlyToTheBaseHost(t *testing.T) {
	other, otherCerts := clientCertServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	base, baseCerts := clientCertServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/away" {
			http.Redirect(w, r, other.URL+"/landing", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
	}))
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: base.Certificate().Raw}), 0o600)
	c := httpConfig(base.URL)
	c.TLS = config.DockerTLS{CAFile: ca}
	c.TLS.CertFile, c.TLS.KeyFile = writeClientCert(t)
	c.FollowRedirects = true
	c.RedirectHosts = []string{strings.TrimPrefix(other.URL, "https://")}
	c.Requests["away"] = config.HTTPRequest{Method: "GET", Path: "/away", ReadOnly: true}
	c.Requests["same"] = config.HTTPRequest{Method: "GET", Path: "/same", ReadOnly: true}
	h := newHTTPExec(t, c)

	if res, log, err := httpExec(t, h, ModeRun, "call same", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("base: %+v %v %s", res, err, log)
	}
	if got := baseCerts(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("the base host should get the client certificate, saw %v", got)
	}
	if res, log, err := httpExec(t, h, ModeRun, "call away", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("redirect: %+v %v %s", res, err, log)
	}
	if got := otherCerts(); len(got) != 1 || got[0] != 0 {
		t.Fatalf("the redirect host must not get the client certificate, saw %v", got)
	}
	// The base host keeps getting it, also after the redirect.
	if _, _, err := httpExec(t, h, ModeRun, "call same", nil, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := baseCerts(); got[len(got)-1] != 1 {
		t.Fatalf("base host lost the certificate: %v", got)
	}
}

// A secret file that is replaced right after it was read, with a value of the same length and the
// same modification time (a coarse file system clock, or two writes in one clock tick), must not
// leave the old value in use until the file changes again.
func TestSecretFileChangeInTheSameClockTickIsNotMissed(t *testing.T) {
	f := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(f, []byte("token-value-aaaa\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	s := newSecretSet()
	if err := s.add("Authorization", config.HTTPHeader{File: f}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.get("Authorization"); err != nil || got != "token-value-aaaa" {
		t.Fatalf("first read: %q %v", got, err)
	}
	if err := os.WriteFile(f, []byte("token-value-bbbb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f, fi.ModTime(), fi.ModTime()); err != nil { // the same tick as the first version
		t.Fatal(err)
	}
	if got, err := s.get("Authorization"); err != nil || got != "token-value-bbbb" {
		t.Fatalf("after the change: %q %v (the old value is still in use)", got, err)
	}
	if got := s.Replace("x token-value-aaaa y token-value-bbbb"); strings.Contains(got, "token-value") {
		t.Fatalf("a value is not masked: %q", got)
	}
}
