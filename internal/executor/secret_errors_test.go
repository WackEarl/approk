package executor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/mcpfake"
)

// errorTokens are header secrets: a plain one and one that JSON and quoted
// error texts write in another way.
var errorTokens = map[string]string{
	"plain":   "Kq7vXzZp4mWrRw9tLsHx2bNc",
	"escaped": `Kq7vXz"Zp4mWr\Rw9tLs<Hx2bNc`,
}

// checkNoPiece fails when text contains six or more characters of secret in a
// row.
func checkNoPiece(t *testing.T, where, text, secret string) {
	t.Helper()
	for i := 0; i+6 <= len(secret); i++ {
		if strings.Contains(text, secret[i:i+6]) {
			t.Fatalf("%s shows %q of the secret: %.600s", where, secret[i:i+6], text)
		}
	}
}

// badRedirect answers with a Location that cannot be parsed and repeats the
// token of the request, which the HTTP client quotes in its error.
func badRedirect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Location", "http://%zz/"+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	w.WriteHeader(http.StatusFound)
}

func TestHTTPSecretInError(t *testing.T) {
	for name, token := range errorTokens {
		t.Run(name, func(t *testing.T) {
			ht := newHTTPTarget(t, false)
			ht.setHandler(badRedirect)
			t.Setenv("APPROK_TEST_HTTP_TOKEN", token)
			ex, err := New("api", httpConfig(ht.URL), Options{})
			if err != nil {
				t.Fatal(err)
			}
			_, log, err := httpExec(t, ex.(*HTTP), ModeRun, "call status", params("server", "wiki"), 10*time.Second)
			if err == nil || !strings.Contains(err.Error(), "[secret]") {
				t.Fatalf("error %v, want one with the masked token", err)
			}
			checkNoPiece(t, "error", err.Error(), token)
			checkNoPiece(t, "log", log, token)
		})
	}
}

func TestMCPSecretInError(t *testing.T) {
	for name, token := range errorTokens {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(badRedirect))
			defer srv.Close()
			t.Setenv("APPROK_TEST_MCP_TOKEN", token)
			ex, err := New("ops", mcpConfig(srv.URL), Options{})
			if err != nil {
				t.Fatal(err)
			}
			_, log, err := mcpExec(t, ex.(*MCP), ModeRun, "call status", params(), 10*time.Second)
			if err == nil || !strings.Contains(err.Error(), "[secret]") {
				t.Fatalf("error %v, want one with the masked token", err)
			}
			checkNoPiece(t, "error", err.Error(), token)
			checkNoPiece(t, "log", log, token)
		})
	}
}

// cutPads returns the paddings that put value, as JSON, at every position
// around the place where a long value is cut in the log.
func cutPads(value string) []string {
	b, _ := json.Marshal(value)
	var pads []string
	for n := httpShowLimit - len(b) - 2; n <= httpShowLimit+1; n++ {
		pads = append(pads, strings.Repeat("-", n))
	}
	return pads
}

func TestHTTPSecretShortened(t *testing.T) {
	for name, token := range errorTokens {
		t.Run(name, func(t *testing.T) {
			ht := newHTTPTarget(t, false)
			c := httpConfig(ht.URL)
			c.Requests["value"] = config.HTTPRequest{Method: "GET", Path: "/value",
				Expect: config.HTTPExpect{JSON: []config.HTTPJSONCheck{{Path: "v", Equals: "x"}}}}
			t.Setenv("APPROK_TEST_HTTP_TOKEN", token)
			ex, err := New("api", c, Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, pad := range cutPads(token) {
				ht.setHandler(func(w http.ResponseWriter, r *http.Request) {
					_ = json.NewEncoder(w).Encode(map[string]string{"v": pad + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") + " end"})
				})
				res, log, err := httpExec(t, ex.(*HTTP), ModeRun, "call value", params(), 10*time.Second)
				if err != nil || res.ExitCode != 1 || !strings.Contains(log, "failed: v is ") || !strings.Contains(log, "…") && len(pad) > httpShowLimit {
					t.Fatalf("%+v %v %s", res, err, log)
				}
				checkNoPiece(t, "log", log, token)
			}
		})
	}
}

func TestMCPSecretShortened(t *testing.T) {
	for name, token := range errorTokens {
		t.Run(name, func(t *testing.T) {
			s := newMCPFake(t, mcpfake.Options{})
			s.SetToken(token)
			c := mcpConfig(s.URL)
			c.Calls["value"] = config.MCPCall{Tool: "structured", ReadOnly: true, Arguments: map[string]any{"json": "${doc}"},
				Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "v", Equals: "x"}}}}
			t.Setenv("APPROK_TEST_MCP_TOKEN", token)
			ex, err := New("ops", c, Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, pad := range cutPads(token) {
				doc, _ := json.Marshal(map[string]string{"v": pad + token + " end"})
				res, log, err := mcpExec(t, ex.(*MCP), ModeRun, "call value", params("doc", string(doc)), 10*time.Second)
				if err != nil || res.ExitCode != 1 || !strings.Contains(log, "failed: v is ") {
					t.Fatalf("%+v %v %s", res, err, log)
				}
				checkNoPiece(t, "log", log, token)
			}
		})
	}
}
