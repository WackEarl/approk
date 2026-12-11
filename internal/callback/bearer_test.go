package callback

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
)

const testBearer = "tok_0123456789abcdef"

// headerRecorder is a receiver that records the headers of its last request
// and can insist on a bearer token.
type headerRecorder struct {
	mu     sync.Mutex
	last   http.Header
	body   []byte
	want   string // required Authorization value, empty: none required
	served int
}

func (h *headerRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last, h.body = r.Header.Clone(), b
	h.served++
	if h.want != "" && r.Header.Get(HeaderAuthorization) != h.want {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *headerRecorder) snapshot() (http.Header, []byte, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last, h.body, h.served
}

func clientBearer(name string, c config.CallbackClient) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.Callbacks.Clients = map[string]config.CallbackClient{name: c}
	}
}

// deliver creates the client with its callback URL and queues one event. It
// returns the signing secret of the client.
func deliver(t *testing.T, en *env, url string) string {
	t.Helper()
	secret := en.client(t, url)
	runID := en.run(t)
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: runID})
	return secret
}

// A receiver that requires "Authorization: Bearer" accepts the callback
// directly, and the signature is still sent.
func TestBearerFromEnvIsSentWithTheSignature(t *testing.T) {
	t.Setenv("APPROK_TEST_BEARER", testBearer)
	en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{BearerTokenEnv: "APPROK_TEST_BEARER"}))
	rec := &headerRecorder{want: "Bearer " + testBearer}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	secret := deliver(t, en, srv.URL+"/hook")
	a := en.waitAudit(t, "callback_delivered")
	hdr, body, n := rec.snapshot()
	if n != 1 || !strings.Contains(a.Details, "status=204") {
		t.Fatalf("served=%d audit=%q, want one accepted request", n, a.Details)
	}
	if got := hdr.Get(HeaderAuthorization); got != "Bearer "+testBearer {
		t.Errorf("Authorization = %q, want the bearer token", got)
	}
	if !Verify(secret, hdr.Get(HeaderSignature), body, time.Now(), time.Minute) {
		t.Error("the signature header is missing or wrong next to the bearer token")
	}
	if strings.Contains(a.Details, testBearer) {
		t.Errorf("audit entry leaks the token: %q", a.Details)
	}
}

// Without an entry for the client nothing is sent; another client's entry
// does not apply.
func TestNoBearerWithoutConfigForThisClient(t *testing.T) {
	t.Setenv("APPROK_TEST_BEARER", testBearer)
	en := newEnvWith(t, true, clientBearer("someone-else", config.CallbackClient{BearerTokenEnv: "APPROK_TEST_BEARER"}))
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	deliver(t, en, srv.URL+"/hook")
	en.waitAudit(t, "callback_delivered")
	if hdr, _, _ := rec.snapshot(); hdr.Get(HeaderAuthorization) != "" {
		t.Errorf("Authorization = %q, want none", hdr.Get(HeaderAuthorization))
	}
}

// A token file is read for every attempt, so a rotated token is used at once,
// and a trailing newline is not part of the token.
func TestBearerFileIsReadAgainAndTrimmed(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	writeToken := func(v string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeToken("old_token_value\n")
	en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{BearerTokenFile: file}))
	rec := &headerRecorder{want: "Bearer new_token_value"}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	writeToken("new_token_value\n") // rotated after the start
	deliver(t, en, srv.URL+"/hook")
	en.waitAudit(t, "callback_delivered")
	if hdr, _, _ := rec.snapshot(); hdr.Get(HeaderAuthorization) != "Bearer new_token_value" {
		t.Errorf("Authorization = %q, want the rotated token", hdr.Get(HeaderAuthorization))
	}
}

// When the token cannot be read at delivery time nothing is sent (no request
// without the header), the failure is audited, and the audit names the
// source but never a value.
func TestBearerUnreadableAtDeliveryFailsClosed(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(testBearer), 0o600); err != nil {
		t.Fatal(err)
	}
	en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{BearerTokenFile: file}))
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	deliver(t, en, srv.URL+"/hook")
	a := en.waitAudit(t, "callback_failed")
	if _, _, n := rec.snapshot(); n != 0 {
		t.Errorf("%d request(s) went out without the bearer token", n)
	}
	if !strings.Contains(a.Details, "bearer token") || strings.Contains(a.Details, testBearer) {
		t.Errorf("audit = %q, want the failing source and no value", a.Details)
	}
}

// A missing variable or file, an empty value or a value that is no valid
// header stops the start with an error that never contains the value.
func TestNewRejectsUnreadableBearer(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	bad := filepath.Join(dir, "bad")
	for path, content := range map[string]string{empty: "\n", bad: "has space " + testBearer} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("APPROK_TEST_EMPTY", "")
	t.Setenv("APPROK_TEST_MULTILINE", "line1\nline2-"+testBearer)
	for name, c := range map[string]config.CallbackClient{
		"env not set":     {BearerTokenEnv: "APPROK_TEST_UNSET_VARIABLE"},
		"env empty":       {BearerTokenEnv: "APPROK_TEST_EMPTY"},
		"env line break":  {BearerTokenEnv: "APPROK_TEST_MULTILINE"},
		"file missing":    {BearerTokenFile: filepath.Join(dir, "missing")},
		"file empty":      {BearerTokenFile: empty},
		"file with space": {BearerTokenFile: bad},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := config.Parse([]byte("server: { base_url: \"https://approk.example\" }\n"))
			if err != nil {
				t.Fatal(err)
			}
			cfg.Callbacks.Clients = map[string]config.CallbackClient{"bot": c}
			_, err = loadBearers(cfg)
			if err == nil {
				t.Fatalf("loadBearers(%+v) = nil error, want one", c)
			}
			if !strings.Contains(err.Error(), "callbacks.clients.bot") || strings.Contains(err.Error(), testBearer) {
				t.Errorf("error = %q, want the client and no token value", err)
			}
		})
	}
}

// An error of the HTTP client that happens to echo the token is masked.
func TestRedact(t *testing.T) {
	if got := redact("Post https://x: failed with "+testBearer, testBearer); strings.Contains(got, testBearer) {
		t.Errorf("redact left the token in %q", got)
	}
	if got := redact("unchanged", ""); got != "unchanged" {
		t.Errorf("redact(no token) = %q", got)
	}
}

func TestUnknownClients(t *testing.T) {
	t.Setenv("APPROK_TEST_BEARER", testBearer)
	en := newEnvWith(t, true, func(cfg *config.Config) {
		cfg.Callbacks.Clients = map[string]config.CallbackClient{
			"bot":  {BearerTokenEnv: "APPROK_TEST_BEARER"},
			"typo": {BearerTokenEnv: "APPROK_TEST_BEARER"},
			"logs": {LogLines: 5}, // settings without a token count as well
		}
	})
	en.client(t, "https://hooks.example/cb")
	got, err := en.d.UnknownClients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"logs", "typo"}; !slices.Equal(got, want) {
		t.Errorf("UnknownClients() = %v, want %v", got, want)
	}
}

// The cause of a read error is kept for errors.Is and errors.As, and the
// message never carries the token.
func TestBearerFileErrorKeepsTheCause(t *testing.T) {
	dir := t.TempDir()
	locked := filepath.Join(dir, "locked")
	if err := os.WriteFile(locked, []byte(testBearer), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })
	if f, err := os.Open(locked); err == nil {
		f.Close()
		t.Skip("file permissions are not enforced here (running as root?)")
	}

	tests := []struct {
		name string
		path string
		is   error
	}{
		{"permission denied", locked, fs.ErrPermission},
		{"missing", filepath.Join(dir, "missing"), fs.ErrNotExist},
		{"a directory", dir, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := bearerSource{file: tc.path}.read()
			if err == nil {
				t.Fatal("read() = nil error, want an error")
			}
			if tc.is != nil && !errors.Is(err, tc.is) {
				t.Errorf("errors.Is(%q, %v) = false, want the cause to be kept with %%w", err, tc.is)
			}
			if _, ok := errors.AsType[*fs.PathError](err); !ok {
				t.Errorf("errors.AsType[*fs.PathError](%q) = false, want the cause to be kept with %%w", err)
			}
			if strings.Contains(err.Error(), testBearer) {
				t.Errorf("error %q contains the token", err)
			}
		})
	}
}

// A-CB-BEARER-HTTP: a bearer token sent to a plain http target that is not on
// the local machine is warned about once per client; https and loopback are
// not.
func TestBearerOverPlainHTTPIsWarnedAboutOnce(t *testing.T) {
	t.Setenv("APPROK_TEST_BEARER", testBearer)
	en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{BearerTokenEnv: "APPROK_TEST_BEARER"}))
	var buf bytes.Buffer
	en.d.log = slog.New(slog.NewTextHandler(&buf, nil))
	parse := func(s string) *url.URL {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	for _, safe := range []string{"https://hook.example/x", "http://127.0.0.1:9/x", "http://localhost/x", "http://[::1]/x"} {
		en.d.warnBearerOverHTTP("bot", parse(safe))
	}
	if buf.Len() != 0 {
		t.Fatalf("warned for a safe target: %s", buf.String())
	}
	en.d.warnBearerOverHTTP("bot", parse("http://192.168.0.5:8080/x"))
	en.d.warnBearerOverHTTP("bot", parse("http://192.168.0.5:8080/x"))
	if n := strings.Count(buf.String(), "plain http"); n != 1 {
		t.Fatalf("warnings = %d, want exactly 1:\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), testBearer) {
		t.Errorf("warning leaks the token: %s", buf.String())
	}
}

// N-7: the start-up check finds the clients that already send a bearer token
// over plain http (for example a callback URL set through the API earlier).
func TestPlainHTTPBearerClients(t *testing.T) {
	t.Setenv("APPROK_TEST_BEARER", testBearer)
	for url, want := range map[string][]string{
		"http://192.168.0.5:8080/x": {"bot"},
		"https://hook.example/x":    nil,
		"http://127.0.0.1:9/x":      nil,
	} {
		en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{BearerTokenEnv: "APPROK_TEST_BEARER"}))
		en.client(t, url)
		got, err := en.d.PlainHTTPBearerClients(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("PlainHTTPBearerClients() for %s = %v, want %v", url, got, want)
		}
	}
	// A client without a bearer token is not in the list.
	en := newEnvWith(t, true, func(*config.Config) {})
	en.client(t, "http://192.168.0.5:8080/x")
	if got, _ := en.d.PlainHTTPBearerClients(t.Context()); len(got) != 0 {
		t.Errorf("client without a token listed: %v", got)
	}
}
