package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/mcpfake"
	"github.com/WackEarl/approk/internal/store"
)

// runSecrets are values of a secret parameter: a plain one and one that JSON
// writes in another way.
var runSecrets = map[string]string{
	"plain":   "Jt5cYuPd8nGeVk3hQaMf6sBw",
	"escaped": `Jt5cYu"Pd8nGe\Vk3hQa<Mf6sBw`,
}

const errorToken = "Kq7vXzZp4mWrRw9tLsHx2bNc"

// secretPiece returns six characters of secret that text shows, or "".
func secretPiece(text, secret string) string {
	for i := 0; i+6 <= len(secret); i++ {
		if strings.Contains(text, secret[i:i+6]) {
			return secret[i : i+6]
		}
	}
	return ""
}

// checkRunHides fails when the archive, the messages or the audit log of a
// run show a part of secret.
func checkRunHides(t *testing.T, en *env, r *store.Run, secret string) {
	t.Helper()
	texts := map[string]string{"run message": r.Message}
	for _, p := range r.Parts {
		texts["message of part "+p.PartID] = p.Message
	}
	entries, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range entries {
		texts["audit "+a.Event] += a.Details + "\n"
	}
	err = filepath.WalkDir(r.ArchivePath, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		texts[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range texts {
		if piece := secretPiece(text, secret); piece != "" {
			t.Fatalf("%s shows %q of the secret: %.600s", where, piece, text)
		}
	}
}

// newSecretEnv is an environment with one more executor, api.
func newSecretEnv(t *testing.T, c config.Executor) *env {
	t.Helper()
	t.Setenv("APPROK_TEST_ERROR_TOKEN", errorToken)
	c.Headers = map[string]config.HTTPHeader{"Authorization": {Env: "APPROK_TEST_ERROR_TOKEN", Prefix: "Bearer "}}
	en := newEnv(t, func(cfg *config.Config) { cfg.Executors["api"] = c })
	en.close()
	ex, err := executor.New("api", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.execs = map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake, "api": ex}
	en.open()
	return en
}

// runSecretAction runs the action of addSecretAction.
func runSecretAction(t *testing.T, en *env, pad, pw string) *store.Run {
	t.Helper()
	r := en.request("act", map[string]any{"pad": pad, "pw": pw})
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	return en.wait(r.ID)
}

// addSecretAction adds an action that runs code on the executor api with the
// parameters pad and pw (secret).
func addSecretAction(en *env, language, code string) {
	en.addAction(action.Action{ID: "act", Title: "t", Description: "d",
		Params: []action.Param{{Name: "pad", Type: "string"}, {Name: "pw", Type: "string", Secret: true, Required: true}},
		Parts: []action.Part{{ID: "a", Title: "p", Purpose: "x", Category: action.Safe, Executor: "api", Language: language,
			Code: code, Timeout: action.Duration(10 * time.Second)}}})
}

// The error of a request quotes what the server sent: neither the secret
// header of the executor nor a secret parameter shows up in the run.
func TestHTTPRunSecretInError(t *testing.T) {
	for name, pw := range runSecrets {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Location", "http://%zz/"+r.Header.Get("Authorization")+"/"+body["pw"])
				w.WriteHeader(http.StatusFound)
			}))
			defer srv.Close()
			en := newSecretEnv(t, config.Executor{Type: "http", BaseURL: srv.URL, Requests: map[string]config.HTTPRequest{
				"send": {Method: "POST", Path: "/send", JSON: map[string]any{"pw": "${pw}", "pad": "${pad}"}}}})
			addSecretAction(en, "http", "call send")
			r := runSecretAction(t, en, "-", pw)
			if msg := r.Parts[0].Message; !strings.Contains(msg, "[secret]") || !strings.Contains(msg, "***") {
				t.Fatalf("part message %q, want the error with both secrets masked", msg)
			}
			checkRunHides(t, en, r, pw)
			checkRunHides(t, en, r, errorToken)
		})
	}
}

// secretPads returns the paddings that put pw, as JSON, at every position
// around the 200 bytes that the log shows of a value.
func secretPads(pw string) []string {
	b, _ := json.Marshal(pw)
	var pads []string
	for n := 200 - len(b) - 2; n <= 201; n++ {
		pads = append(pads, strings.Repeat("-", n))
	}
	return pads
}

func checkShortened(t *testing.T, en *env, pw string) {
	t.Helper()
	for _, pad := range secretPads(pw) {
		r := runSecretAction(t, en, pad, pw)
		b, err := os.ReadFile(filepath.Join(r.ArchivePath, "run.log"))
		if err != nil || !strings.Contains(string(b), "failed: v is ") && !strings.Contains(string(b), "failed: reason is ") {
			t.Fatalf("state %s, log %s, %v", r.State, b, err)
		}
		checkRunHides(t, en, r, pw)
	}
}

func TestHTTPRunSecretShortened(t *testing.T) {
	for name, pw := range runSecrets {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				_ = json.NewEncoder(w).Encode(map[string]string{"v": body["text"]})
			}))
			defer srv.Close()
			en := newSecretEnv(t, config.Executor{Type: "http", BaseURL: srv.URL, Requests: map[string]config.HTTPRequest{
				"send": {Method: "POST", Path: "/send", JSON: map[string]any{"text": "${pad}${pw} end"},
					Expect: config.HTTPExpect{JSON: []config.HTTPJSONCheck{{Path: "v", Equals: "x"}}}}}})
			addSecretAction(en, "http", "call send")
			checkShortened(t, en, pw)
		})
	}
}

func TestMCPRunSecretShortened(t *testing.T) {
	for name, pw := range runSecrets {
		t.Run(name, func(t *testing.T) {
			s := mcpfake.New(errorToken, mcpfake.Options{})
			defer s.Close()
			s.SetReasonMax(1000)
			en := newSecretEnv(t, config.Executor{Type: "mcp", URL: s.URL + "/mcp", Calls: map[string]config.MCPCall{
				"pause": {Tool: "pause_backups", Arguments: map[string]any{"reason": "${pad}${pw} end"}},
				"status": {Tool: "backup_status", ReadOnly: true,
					Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "reason", Equals: "x"}}}}}})
			addSecretAction(en, "mcp", "call pause\ncall status")
			checkShortened(t, en, pw)
		})
	}
}
