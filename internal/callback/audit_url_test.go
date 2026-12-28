package callback

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
)

// urlParts are the parts of a callback URL that may be secret.
var urlParts = []string{"hookuser", "hookpass", "path-token", "query-token", "key="}

func secretURL(host string) string {
	return "http://hookuser:hookpass@" + host + "/hook/path-token?key=query-token"
}

// checkHidden fails unless text names the host and none of the secret parts of
// the URL.
func checkHidden(t *testing.T, text, host string) {
	t.Helper()
	if !strings.Contains(text, "http://"+host+": ") {
		t.Errorf("%q does not name the target http://%s", text, host)
	}
	for _, p := range append([]string{testBearer}, urlParts...) {
		if strings.Contains(text, p) {
			t.Errorf("%q shows %q", text, p)
		}
	}
}

func TestAuditHidesURL(t *testing.T) {
	closed := func(t *testing.T) string {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	server := func(h http.HandlerFunc) func(t *testing.T) string {
		return func(t *testing.T) string {
			t.Helper()
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			return srv.Listener.Addr().String()
		}
	}
	for name, tc := range map[string]struct {
		target func(t *testing.T) string
		want   string // the cause that is still named
	}{
		"unreachable": {closed, "connection refused"},
		"redirect to an address that cannot be read": {server(func(w http.ResponseWriter, r *http.Request) {
			user, pass, _ := r.BasicAuth()
			w.Header().Set("Location", "http://"+user+":"+pass+"@%zz"+r.RequestURI+r.Header.Get(HeaderAuthorization))
			w.WriteHeader(http.StatusFound)
		}), "Location header"},
		"answer that is not HTTP": {server(func(w http.ResponseWriter, r *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = io.WriteString(c, "no route for "+r.RequestURI+"\r\n\r\n")
		}), "malformed HTTP"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("APPROK_TEST_BEARER", testBearer)
			en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{BearerTokenEnv: "APPROK_TEST_BEARER"}))
			host := tc.target(t)
			deliver(t, en, secretURL(host))
			a := en.waitAudit(t, "callback_failed")
			checkHidden(t, a.Details, host)
			if !strings.Contains(a.Details, tc.want) {
				t.Errorf("%q does not name the cause %q", a.Details, tc.want)
			}
		})
	}
}

// A redirect that can be read is not followed; only its status is recorded.
func TestAuditHidesURLOfRedirect(t *testing.T) {
	en := newEnv(t, true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/moved/path-token?key=query-token", http.StatusFound)
	}))
	defer srv.Close()
	deliver(t, en, secretURL(srv.Listener.Addr().String()))
	a := en.waitAudit(t, "callback_failed")
	if !strings.HasSuffix(a.Details, ": HTTP 302") {
		t.Errorf("audit %q", a.Details)
	}
	for _, p := range urlParts {
		if strings.Contains(a.Details, p) {
			t.Errorf("%q shows %q", a.Details, p)
		}
	}
}

// A URL that no request can be made for is not repeated either.
func TestAuditHidesURLOfInvalidRequest(t *testing.T) {
	en := newEnv(t, true)
	for _, target := range []string{
		"http://hookuser:hook/pass@127.0.0.1/hook/path-token?key=query-token",
		"http://hookuser:hookpass@127.0.0.1/hook/%zzpath-token?key=query-token",
	} {
		_, err := en.d.post(http.DefaultClient, target, "s", nil, &Payload{}, nil)
		if err == nil {
			t.Fatalf("%s: no error", target)
		}
		for _, p := range append([]string{"hook", "pass", "%zz"}, urlParts...) {
			if strings.Contains(err.Error(), p) {
				t.Errorf("%q shows %q", err, p)
			}
		}
	}
}
