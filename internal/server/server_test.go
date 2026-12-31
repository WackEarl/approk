package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/sandbox"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/store/storetest"
	"gopkg.in/yaml.v3"
)

const password = "correct horse battery"

// needLandlock is for a test that runs a script of an action as the user of
// the test binary: without Landlock approk refuses to run it, and the run
// ends reverted. The test skips there, and fails in CI.
func needLandlock(t *testing.T) {
	t.Helper()
	sandbox.RequireLandlock(t)
}

// envOptions changes how newEnvWith builds one environment.
type envOptions struct {
	// extraExecutors adds executor aliases to the configuration and returns
	// their executors.
	extraExecutors func(t *testing.T, cfg *config.Config) map[string]executor.Executor
	// configure changes the configuration before the engine is made (settings
	// that are read once, such as documents.import_dir).
	configure func(*config.Config)
	// beforeStart runs before the engine starts (to add listeners).
	beforeStart func(*engine.Engine, *config.Config, *store.Store)
	// afterNew runs on the server before it serves (SetPusher).
	afterNew func(*Server)
}

type env struct {
	t   *testing.T
	srv *httptest.Server
	s   *Server
	e   *engine.Engine
	st  *store.Store
	cfg *config.Config
}

func newEnv(t *testing.T, actions ...action.Action) *env {
	t.Helper()
	return newEnvWith(t, envOptions{}, actions...)
}

func newEnvWith(t *testing.T, opts envOptions, actions ...action.Action) *env {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Parse([]byte(`
server: { base_url: "https://approk.example" }
executors:
  local: { type: script, allow_adhoc: true, work_dir: "` + dir + `/work" }
`))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Paths.Data, cfg.Paths.Actions, cfg.Paths.Archive = dir+"/data", dir+"/actions", dir+"/archive"
	cfg.Decisions.UndoWindow = new(config.Duration) // an answer is final at once; the tests of the undo set it
	if opts.configure != nil {
		opts.configure(cfg)
	}
	for _, d := range []string{cfg.Paths.Data, cfg.Paths.Actions} {
		os.MkdirAll(d, 0o700)
	}
	for _, a := range actions {
		b, _ := yaml.Marshal(a)
		os.WriteFile(filepath.Join(cfg.Paths.Actions, a.ID+".yaml"), b, 0o600)
	}
	st := storetest.Open(t, filepath.Join(cfg.Paths.Data, "approk.db"))
	ex, err := executor.New("local", cfg.Executors["local"], executor.Options{DataDir: cfg.Paths.Data, KillGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	execs := map[string]executor.Executor{"local": ex}
	if opts.extraExecutors != nil {
		maps.Copy(execs, opts.extraExecutors(t, cfg))
	}
	e := engine.New(cfg, st, execs, nil, secretbox.New("k"), log)
	e.SweepInterval, e.ReloadPoll = time.Hour, time.Hour
	if opts.beforeStart != nil {
		opts.beforeStart(e, cfg, st)
	}
	if err := e.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s, err := New(e, "test", log)
	if err != nil {
		t.Fatal(err)
	}
	if opts.afterNew != nil {
		opts.afterNew(s)
	}
	srv := httptest.NewServer(s)
	t.Cleanup(func() {
		srv.Close()
		e.Shutdown(5 * time.Second)
		st.Close()
		// testing keeps the cleanups of a parallel test until all of them are
		// done: without this, every server with its pages stays in memory.
		srv, e, st = nil, nil, nil
	})
	for _, u := range [][2]string{{"admin", auth.RoleAdmin}, {"alice", auth.RoleApprover}, {"victor", auth.RoleViewer}} {
		if _, err := admin.CreateUser(t.Context(), st, "test", u[0], password, u[1]); err != nil {
			t.Fatal(err)
		}
	}
	return &env{t: t, srv: srv, s: s, e: e, st: st, cfg: cfg}
}

func (en *env) client(name string, perms store.Permissions) string {
	_, tok, err := admin.CreateClient(context.Background(), en.st, "test", name, perms)
	if err != nil {
		en.t.Fatal(err)
	}
	return tok
}

// caller is an HTTP client with either a bearer token or a cookie session.
type caller struct {
	en    *env
	token string
	csrf  string
	hc    *http.Client
	ua    string // User-Agent, when set
}

func (en *env) bearer(tok string) *caller {
	return &caller{en: en, token: tok, hc: &http.Client{}}
}

func (en *env) session(user string) *caller {
	jar, _ := cookiejar.New(nil)
	c := &caller{en: en, hc: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	var out struct {
		CSRF string `json:"csrf_token"`
	}
	if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": password}, &out); st != 200 {
		en.t.Fatalf("login %s: %d", user, st)
	}
	c.csrf = out.CSRF
	return c
}

func (c *caller) req(method, path string, body io.Reader, ctype string) *http.Response {
	c.en.t.Helper()
	r, _ := http.NewRequest(method, c.en.srv.URL+path, body)
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.ua != "" {
		r.Header.Set("User-Agent", c.ua)
	}
	if c.csrf != "" && method != "GET" && ctype != "application/x-www-form-urlencoded" {
		r.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.hc.Do(r)
	if err != nil {
		c.en.t.Fatal(err)
	}
	c.en.t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (c *caller) do(method, path string, in, out any) int {
	c.en.t.Helper()
	var body io.Reader
	if in != nil {
		if b, ok := in.([]byte); ok {
			body = bytes.NewReader(b)
		} else {
			b, _ := json.Marshal(in)
			body = bytes.NewReader(b)
		}
	}
	resp := c.req(method, path, body, "application/json")
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			c.en.t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, data)
		}
	}
	return resp.StatusCode
}

func (c *caller) form(path string, v url.Values) (int, string, string) {
	c.en.t.Helper()
	if v == nil {
		v = url.Values{}
	}
	if c.csrf != "" && !v.Has("csrf") {
		v.Set("csrf", c.csrf)
	}
	resp := c.req("POST", path, strings.NewReader(v.Encode()), "application/x-www-form-urlencoded")
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

func (c *caller) page(path string) (int, string) {
	c.en.t.Helper()
	resp := c.req("GET", path, nil, "")
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func script(run string) *action.Script {
	return &action.Script{Run: run, Retries: 1, Interval: action.Duration(10 * time.Millisecond), Timeout: action.Duration(5 * time.Second)}
}

func part(id string, cat action.Category, code string) action.Part {
	p := action.Part{ID: id, Title: id, Purpose: "test " + id, Category: cat, Executor: "local", Language: "bash",
		Code: "# --- " + id + " ---\n" + code, Test: script("true"), Timeout: action.Duration(5 * time.Second)}
	if cat == action.Reversible {
		p.Revert = &action.Step{Run: "true", Test: script("true")}
	}
	return p
}

// dryPart is a part that takes part in dry runs.
func dryPart(id string, cat action.Category, code string) action.Part {
	p := part(id, cat, code)
	p.DryRun = new(true)
	return p
}

func hello() action.Action {
	return action.Action{ID: "hello", Title: "Say hello", Group: "demo",
		Params: []action.Param{{Name: "who", Type: "choice", Values: []string{"world", "moon"}, Default: "world"}},
		Parts:  []action.Part{part("greet", action.Safe, `echo "hello $APPROK_PARAM_WHO"`)}}
}

func (en *env) waitRun(id string) *store.Run {
	en.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		r, err := en.st.GetRun(context.Background(), id)
		if err == nil && store.Final(r.State) {
			return r
		}
		time.Sleep(20 * time.Millisecond)
	}
	en.t.Fatal("run did not finish")
	return nil
}

func approvalID(t *testing.T, u string) string {
	t.Helper()
	_, after, ok := strings.CutLast(u, "/approvals/")
	if !ok {
		t.Fatalf("approval url %q", u)
	}
	return after
}

func TestPublicEndpointsAndHeaders(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	resp, err := http.Get(en.srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.StatusCode)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe-inline") {
		t.Fatalf("csp %q", csp)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Strict-Transport-Security") == "" {
		t.Fatal("security headers missing")
	}
	var v map[string]string
	if st := en.bearer("").do("GET", "/version", nil, &v); st != 200 || v["version"] != "test" {
		t.Fatal(st, v)
	}
	var e map[string]any
	if st := en.bearer("").do("GET", "/api/v1/actions", nil, &e); st != 401 || e["code"] != "unauthorized" || e["error"] == "" {
		t.Fatal(st, e)
	}
	if st := en.bearer("apk_00000000_"+strings.Repeat("0", 48)).do("GET", "/api/v1/actions", nil, &e); st != 401 {
		t.Fatal("unknown token accepted")
	}
	for _, p := range []string{"/manifest.webmanifest", "/sw.js", "/static/style.css", "/static/app.js", "/static/icon.svg"} {
		if st, _ := en.bearer("").page(p); st != 200 {
			t.Errorf("%s: %d", p, st)
		}
	}
}

func TestLogoMatchesAssets(t *testing.T) {
	t.Parallel()
	a, _ := os.ReadFile("../../assets/logo.svg")
	b, _ := os.ReadFile("static/logo.svg")
	if len(a) == 0 || !bytes.Equal(a, b) {
		t.Fatal("internal/server/static/logo.svg differs from assets/logo.svg")
	}
}

func TestClientFlow(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	other := hello()
	other.ID, other.Title = "other", "Other"
	en := newEnv(t, hello(), other)
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"hello"}}))

	var list struct{ Actions []actionSummary }
	bot.do("GET", "/api/v1/actions", nil, &list)
	if len(list.Actions) != 1 || list.Actions[0].ID != "hello" || list.Actions[0].Source != "yaml" {
		t.Fatalf("%+v", list)
	}
	if st := bot.do("GET", "/api/v1/actions/other", nil, nil); st != 404 {
		t.Fatalf("hidden action: %d", st)
	}
	if st := bot.do("POST", "/api/v1/actions/other/runs", map[string]any{}, nil); st != 404 {
		t.Fatalf("forbidden action: %d", st)
	}
	var bad map[string]any
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"params": map[string]any{"who": "mars"}}, &bad); st != 400 || bad["code"] != "validation_failed" {
		t.Fatal(st, bad)
	}

	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"params": map[string]any{"who": "moon"}, "reason": "test"}, &rr); st != 201 {
		t.Fatal(st)
	}
	if rr.State != store.StatePendingApproval || !strings.HasPrefix(rr.ApprovalURL, "https://approk.example/approvals/") {
		t.Fatalf("%+v", rr)
	}
	var dup runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"params": map[string]any{"who": "moon"}}, &dup); st != 200 || !dup.Deduped || dup.RunID != rr.RunID {
		t.Fatalf("dedup %d %+v", st, dup)
	}
	apID := approvalID(t, rr.ApprovalURL)

	// Tokens can never approve.
	var e map[string]any
	if st := bot.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, &e); st != 403 || e["code"] != "user_session_required" {
		t.Fatal(st, e)
	}
	if st := bot.do("GET", "/api/v1/approvals", nil, nil); st != 403 {
		t.Fatal("client listed approvals")
	}

	// A viewer cannot approve, an approver can; the cookie session needs CSRF.
	if st := en.session("victor").do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 403 {
		t.Fatal("viewer approved")
	}
	alice := en.session("alice")
	noCSRF := *alice
	noCSRF.csrf = ""
	if st := noCSRF.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, &e); st != 403 || e["code"] != "csrf" {
		t.Fatal(st, e)
	}
	var inbox struct{ Approvals []approvalItem }
	alice.do("GET", "/api/v1/approvals", nil, &inbox)
	if len(inbox.Approvals) != 1 || inbox.Approvals[0].Type != "run" || inbox.Approvals[0].Requester != "client:bot" {
		t.Fatalf("%+v", inbox)
	}
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatal(st)
	}
	if r := en.waitRun(rr.RunID); r.State != store.StateSucceeded {
		t.Fatal(r.State, r.Message)
	}
	var logs struct {
		Log string
	}
	bot.do("GET", "/api/v1/runs/"+rr.RunID+"/logs", nil, &logs)
	if !strings.Contains(logs.Log, "hello moon") {
		t.Fatalf("log %q", logs.Log)
	}
	bot.do("GET", "/api/v1/runs/"+rr.RunID+"/logs?part=greet", nil, &logs)
	if !strings.Contains(logs.Log, "hello moon") {
		t.Fatalf("part log %q", logs.Log)
	}
	if st := bot.do("GET", "/api/v1/runs/"+rr.RunID+"/logs?part=nope", nil, nil); st != 404 {
		t.Fatal("unknown part")
	}

	// Run visibility, cancel and audit rights.
	spy := en.bearer(en.client("spy", store.Permissions{Actions: []string{"*"}}))
	if st := spy.do("GET", "/api/v1/runs/"+rr.RunID, nil, nil); st != 404 {
		t.Fatal("foreign run visible")
	}
	var runs struct{ Runs []store.Run }
	spy.do("GET", "/api/v1/runs", nil, &runs)
	if len(runs.Runs) != 0 {
		t.Fatal("foreign runs listed")
	}
	reader := en.bearer(en.client("reader", store.Permissions{ReadAllRuns: true, ReadAudit: true}))
	if st := reader.do("GET", "/api/v1/runs/"+rr.RunID, nil, nil); st != 200 {
		t.Fatal("read_all_runs")
	}
	if st := bot.do("GET", "/api/v1/audit", nil, nil); st != 403 {
		t.Fatal("audit without right")
	}
	var audit struct{ Entries []store.AuditEntry }
	reader.do("GET", "/api/v1/audit?action=hello", nil, &audit)
	if len(audit.Entries) == 0 {
		t.Fatal("no audit entries")
	}
	var c2 runResponse
	bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &c2)
	if st := bot.do("POST", "/api/v1/runs/"+c2.RunID+"/cancel", nil, nil); st != 403 {
		t.Fatal("cancel without right")
	}
	if st := alice.do("POST", "/api/v1/runs/"+c2.RunID+"/cancel", nil, nil); st != 202 {
		t.Fatal(st)
	}
}

func TestAdhocAndRateLimit(t *testing.T) {
	t.Parallel()
	limited := hello()
	limited.ID, limited.RateLimit = "limited", &action.RateLimit{Max: 1, Per: action.Duration(time.Hour)}
	en := newEnv(t, limited)
	sub := map[string]any{"title": "check disk", "reason": "r", "parts": []any{map[string]any{
		"id": "df", "title": "df", "purpose": "show disk usage", "category": "safe", "executor": "local",
		"language": "bash", "code": "# --- df ---\ndf -h /", "test": map[string]any{"run": "true"}}}}
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"limited"}}))
	if st := bot.do("POST", "/api/v1/runs", sub, nil); st != 403 {
		t.Fatal("ad-hoc without right")
	}
	adhoc := en.bearer(en.client("adhoc", store.Permissions{SubmitAdhoc: true}))
	var rr runResponse
	if st := adhoc.do("POST", "/api/v1/runs", sub, &rr); st != 201 || rr.ApprovalURL == "" {
		t.Fatal(st, rr)
	}
	var e map[string]any
	if st := adhoc.do("POST", "/api/v1/runs", map[string]any{"title": "x", "parts": []any{}}, &e); st != 400 || e["details"] == nil {
		t.Fatal(st, e)
	}
	if st := adhoc.do("POST", "/api/v1/runs", []byte(`{"title":"x","bogus":1}`), &e); st != 400 || e["code"] != "bad_request" {
		t.Fatal(st, e)
	}
	if st := bot.do("POST", "/api/v1/actions/limited/runs", map[string]any{}, nil); st != 201 {
		t.Fatal(st)
	}
	if st := bot.do("POST", "/api/v1/actions/limited/runs", map[string]any{"params": map[string]any{"who": "moon"}}, &e); st != 429 || e["code"] != "rate_limited" {
		t.Fatal(st, e)
	}
}

func TestLoginThrottling(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c := en.bearer("")
	for range 5 {
		if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "wrong password!"}, nil); st != 401 {
			t.Fatal(st)
		}
	}
	if st := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": password}, nil); st != 429 {
		t.Fatalf("not throttled: %d", st)
	}
}

func TestSavedActionAPI(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	def := map[string]any{"id": "saved-hello", "title": "Saved hello", "parts": []any{map[string]any{
		"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash",
		"code": "# --- a ---\necho saved", "test": map[string]any{"run": "true"}}}}
	plain := en.bearer(en.client("plain", store.Permissions{Actions: []string{"*"}}))
	if st := plain.do("POST", "/api/v1/action-submissions", def, nil); st != 403 {
		t.Fatal("submit without right")
	}
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAction: true}))
	var sub map[string]any
	if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 || sub["state"] != "pending" || sub["version_no"] != 1.0 {
		t.Fatal(st, sub)
	}
	id := sub["submission_id"].(string)
	yamlID := map[string]any{"id": "hello", "title": "t", "parts": def["parts"]}
	if st := bot.do("POST", "/api/v1/action-submissions", yamlID, nil); st != 409 {
		t.Fatalf("YAML id: %d", st)
	}
	if st := bot.do("POST", "/api/v1/action-submissions/"+id+"/approve", nil, nil); st != 403 {
		t.Fatal("client approved its submission")
	}
	if st := plain.do("GET", "/api/v1/action-submissions/"+id, nil, nil); st != 404 {
		t.Fatal("foreign submission visible")
	}
	alice := en.session("alice")
	var inbox struct{ Approvals []approvalItem }
	alice.do("GET", "/api/v1/approvals", nil, &inbox)
	if len(inbox.Approvals) != 1 || inbox.Approvals[0].Type != "action_submission" {
		t.Fatalf("%+v", inbox)
	}
	if st := alice.do("POST", "/api/v1/action-submissions/"+id+"/approve", nil, nil); st != 200 {
		t.Fatal(st)
	}
	var list struct{ Actions []actionSummary }
	bot.do("GET", "/api/v1/actions", nil, &list)
	found := false
	for _, a := range list.Actions {
		if a.ID == "saved-hello" && a.Source == "saved" && a.VersionNo == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("%+v", list)
	}
	if st := bot.do("POST", "/api/v1/actions/saved-hello/disable", nil, nil); st != 403 {
		t.Fatal("token disabled a saved action")
	}
	if st := bot.do("DELETE", "/api/v1/actions/saved-hello", nil, nil); st != 403 {
		t.Fatal("token deleted a saved action")
	}
	if st := alice.do("POST", "/api/v1/actions/saved-hello/disable", nil, nil); st != 200 {
		t.Fatal(st)
	}
	if st := bot.do("POST", "/api/v1/actions/saved-hello/runs", map[string]any{}, nil); st != 403 {
		t.Fatalf("disabled action startable: %d", st)
	}
	if st := alice.do("POST", "/api/v1/actions/saved-hello/enable", nil, nil); st != 200 {
		t.Fatal(st)
	}
	if st := alice.do("DELETE", "/api/v1/actions/saved-hello", nil, nil); st != 200 {
		t.Fatal(st)
	}
}

func TestAdminAPI(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	adm := en.session("admin")
	if st := en.session("alice").do("GET", "/api/v1/admin/users", nil, nil); st != 403 {
		t.Fatal("approver used admin API")
	}
	var c struct {
		Client store.Client
		Token  string
	}
	if st := adm.do("POST", "/api/v1/admin/clients", map[string]any{"confirm_password": password, "name": "new-bot", "permissions": map[string]any{"actions": []string{"hello"}}}, &c); st != 201 || !strings.HasPrefix(c.Token, "apk_") {
		t.Fatal(st)
	}
	if st := en.bearer(c.Token).do("GET", "/api/v1/actions", nil, nil); st != 200 {
		t.Fatal("new token rejected")
	}
	var rot struct{ Token string }
	adm.do("POST", "/api/v1/admin/clients/"+c.Client.ID+"/rotate", map[string]string{"confirm_password": password}, &rot)
	if st := en.bearer(c.Token).do("GET", "/api/v1/actions", nil, nil); st != 401 {
		t.Fatal("old token still valid")
	}
	if st := adm.do("DELETE", "/api/v1/admin/clients/"+c.Client.ID, map[string]string{"confirm_password": password}, nil); st != 200 {
		t.Fatal(st)
	}
	if st := en.bearer(rot.Token).do("GET", "/api/v1/actions", nil, nil); st != 401 {
		t.Fatal("revoked token valid")
	}
	if st := adm.do("POST", "/api/v1/admin/users", map[string]any{"confirm_password": password, "username": "bob", "password": "short", "role": "viewer"}, nil); st != 400 {
		t.Fatal("short password accepted")
	}
	var u struct{ User store.User }
	if st := adm.do("POST", "/api/v1/admin/users", map[string]any{"confirm_password": password, "username": "bob", "password": password, "role": "viewer"}, &u); st != 201 {
		t.Fatal(st)
	}
	bob := en.session("bob")
	adm.do("DELETE", "/api/v1/admin/users/"+u.User.ID, nil, nil)
	if st := bob.do("GET", "/api/v1/me", nil, nil); st != 401 {
		t.Fatal("disabled user keeps session")
	}
	var val map[string]any
	if st := adm.do("POST", "/api/v1/admin/reload", nil, &val); st != 200 || len(val["files"].([]any)) != 1 {
		t.Fatal(st, val)
	}
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([0-9a-f]+)"`)

func webLogin(t *testing.T, en *env, user string) *caller {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &caller{en: en, hc: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	st, loc, _ := c.form("/login", url.Values{"username": {user}, "password": {password}, "next": {"/actions"}})
	if st != http.StatusSeeOther || loc != "/actions" {
		t.Fatalf("login %d %q", st, loc)
	}
	_, body := c.page("/")
	m := csrfRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no csrf token in page")
	}
	c.csrf = m[1]
	return c
}

func TestWebApprovalFlow(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	irr := action.Action{ID: "wipe", Title: "Wipe cache", Parts: []action.Part{part("wipe", action.Irreversible, "echo wiped")}}
	en := newEnv(t, hello(), irr)
	anon := &caller{en: en, hc: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	resp := anon.req("GET", "/runs", nil, "")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login?next=") {
		t.Fatal("no login redirect")
	}
	if st, _, body := anon.form("/login", url.Values{"username": {"alice"}, "password": {"nope nope nope"}}); st != 401 || !strings.Contains(body, "invalid username or password") {
		t.Fatal(st)
	}
	if st, loc, _ := anon.form("/login", url.Values{"username": {"alice"}, "password": {password}, "next": {"//evil.example"}}); st != 303 || loc != "/" {
		t.Fatalf("open redirect: %q", loc)
	}

	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/wipe/runs", map[string]any{"reason": "disk full"}, &rr)
	apID := approvalID(t, rr.ApprovalURL)

	alice := webLogin(t, en, "alice")
	_, inbox := alice.page("/")
	if !strings.Contains(inbox, "Wipe cache") || !strings.Contains(inbox, "/approvals/"+apID) {
		t.Fatal("inbox lacks the approval")
	}
	_, view := alice.page("/approvals/" + apID)
	for _, want := range []string{"echo wiped", "disk full", "client:bot", rr.RunID[:0], "Approve", "Deny", "irreversible"} {
		if !strings.Contains(uncoloured(view), want) {
			t.Errorf("approval view lacks %q", want)
		}
	}
	if st, _, _ := alice.form("/approvals/"+apID+"/approve", url.Values{"csrf": {"bad"}}); st != 403 {
		t.Fatal("bad csrf accepted")
	}
	// First step only shows the confirmation for irreversible parts.
	st, _, body := alice.form("/approvals/"+apID+"/approve", url.Values{"cat_wipe": {"irreversible"}})
	if st != 200 || !strings.Contains(body, "Confirm irreversible changes") {
		t.Fatalf("no confirm step: %d", st)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Fatal("ran before the second confirmation")
	}
	st, loc, _ := alice.form("/approvals/"+apID+"/approve", url.Values{"cat_wipe": {"irreversible"}, "confirm": {"irreversible"}})
	if st != 303 || loc != "/runs/"+rr.RunID+"?msg=Approved." {
		t.Fatal(st, loc)
	}
	if r := en.waitRun(rr.RunID); r.State != store.StateSucceeded {
		t.Fatal(r.State)
	}
	_, runPage := alice.page("/runs/" + rr.RunID)
	if !strings.Contains(runPage, "wiped") || !strings.Contains(runPage, "succeeded") {
		t.Fatal("run page lacks log or state")
	}
	if st, _ := alice.page("/runs/" + rr.RunID + "?part=wipe"); st != 200 {
		t.Fatal(st)
	}

	// Deny with a reason.
	bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &rr)
	apID = approvalID(t, rr.ApprovalURL)
	if st, _, _ := alice.form("/approvals/"+apID+"/deny", url.Values{"reason": {"not now"}}); st != 303 {
		t.Fatal(st)
	}
	if ap, _ := en.st.GetApproval(t.Context(), apID); ap.State != "denied" || ap.DenyReason != "not now" {
		t.Fatalf("%+v", ap)
	}

	// Viewer: can look, cannot act.
	victor := webLogin(t, en, "victor")
	if st, _ := victor.page("/approvals/" + apID); st != 200 {
		t.Fatal(st)
	}
	if st, _, _ := victor.form("/actions/hello/run", nil); st != 403 {
		t.Fatal("viewer started an action")
	}
	if st, _ := victor.page("/admin"); st != 403 {
		t.Fatal("viewer opened admin")
	}
	for _, p := range []string{"/runs", "/runs?state=succeeded", "/audit?q=wipe&from=2000-01-01&to=2999-01-01", "/actions", "/actions/hello"} {
		if st, _ := victor.page(p); st != 200 {
			t.Errorf("%s: %d", p, st)
		}
	}
}

func TestWebActionsAndSubmissions(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAction: true}))
	def := map[string]any{"id": "auto-restart", "title": "Auto restart", "approval": "none",
		"params": []any{map[string]any{"name": "level", "type": "choice", "values": []string{"a", "b"}, "required": true}},
		"parts": []any{map[string]any{"id": "a", "title": "a", "purpose": "p", "category": "irreversible", "executor": "local",
			"language": "bash", "code": "# --- a ---\necho level=$APPROK_PARAM_LEVEL", "test": map[string]any{"run": "true"}}}}
	var sub map[string]any
	if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
		t.Fatal(st, sub)
	}
	id := sub["submission_id"].(string)
	alice := webLogin(t, en, "alice")
	_, inbox := alice.page("/")
	if !strings.Contains(inbox, "storage review") {
		t.Fatal("inbox lacks storage review")
	}
	_, page := alice.page("/submissions/" + id)
	for _, want := range []string{"echo level=", "no approval", "irreversible, runs without confirmation", "Save action"} {
		if !strings.Contains(uncoloured(page), want) {
			t.Errorf("submission page lacks %q", want)
		}
	}
	if st, _, _ := alice.form("/submissions/"+id+"/approve", nil); st != 303 {
		t.Fatal(st)
	}
	_, actions := alice.page("/actions")
	if !strings.Contains(actions, "Auto restart") || !strings.Contains(actions, "Saved · v1") || !strings.Contains(actions, "runs without confirmation") {
		t.Fatal("actions page lacks saved action badges")
	}
	st, loc, _ := alice.form("/actions/auto-restart/run", url.Values{"p_level": {"b"}})
	if st != 303 || !strings.HasPrefix(loc, "/runs/") {
		t.Fatal(st, loc)
	}
	runID, _, _ := strings.Cut(strings.TrimPrefix(loc, "/runs/"), "?")
	if r := en.waitRun(runID); r.State != store.StateSucceeded {
		t.Fatal(r.State)
	}
	if st, _, _ := alice.form("/actions/auto-restart/state", url.Values{"state": {"disabled"}}); st != 303 {
		t.Fatal(st)
	}
	_, actions = alice.page("/actions")
	if !strings.Contains(actions, `<span class="chip">disabled</span>`) {
		t.Fatal("disabled action not listed")
	}
	if st, body := alice.page("/actions/auto-restart"); st != 200 || !strings.Contains(body, "Enable") {
		t.Fatal(st)
	}

	// Request a fixed action from the UI: goes to the approval view.
	st, loc, _ = alice.form("/actions/hello/run", url.Values{"p_who": {"moon"}, "reason": {"ui"}})
	if st != 303 || !strings.HasPrefix(loc, "/approvals/") {
		t.Fatal(st, loc)
	}
}

func TestWebAdmin(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	adm := webLogin(t, en, "admin")
	st, _, body := adm.form("/admin/clients", url.Values{"confirm_password": {password}, "name": {"web-bot"}, "actions": {"hello, group:demo"}, "read_audit": {"on"}})
	if st != 200 || !strings.Contains(body, "shown once") {
		t.Fatal(st)
	}
	tok := regexp.MustCompile(`apk_[0-9a-f]{8}_[0-9a-f]{48}`).FindString(body)
	if tok == "" {
		t.Fatal("token not shown")
	}
	c, _ := admin.FindClient(t.Context(), en.st, "web-bot")
	if len(c.Permissions.Actions) != 2 || !c.Permissions.ReadAudit || c.Permissions.SubmitAdhoc {
		t.Fatalf("%+v", c.Permissions)
	}
	if st, _, _ := adm.form("/admin/users", url.Values{"confirm_password": {password}, "username": {"carol"}, "password": {password}, "role": {"approver"}}); st != 303 {
		t.Fatal(st)
	}
	if st, _, _ := adm.form("/admin/reload", nil); st != 303 {
		t.Fatal(st)
	}
	if st, body := adm.page("/admin"); st != 200 || !strings.Contains(body, "carol") || !strings.Contains(body, "hello.yaml") || strings.Contains(body, tok) {
		t.Fatal("admin page wrong or token shown again")
	}
	if st, loc, _ := adm.form("/logout", nil); st != 303 || loc != "/login" {
		t.Fatal(st, loc)
	}
	if st, _ := adm.page("/admin"); st != 303 {
		t.Fatal("session survived logout")
	}
}

func TestSafeNext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"", "/"},
		{"/", "/"},
		{"/runs", "/runs"},
		{"/runs/01ABC?part=x&y=1", "/runs/01ABC?part=x&y=1"},
		{"/documents/a%20b", "/documents/a%20b"},
		{"/%09/x", "/%09/x"}, // an encoded tab stays a path character
		// not local, or ambiguous for a browser:
		{"//evil.example", "/"},
		{"/\\evil.example", "/"},
		{"/\\\\evil.example", "/"},
		{"/\t/evil.example", "/"},
		{"/\n/evil.example", "/"},
		{"/\r/evil.example", "/"},
		{"/ /evil.example", "/"},
		{"/\v/evil.example", "/"},
		{"/\x00/x", "/"},
		{"/\x7f/x", "/"},
		{"/\u0085/x", "/"}, // NEL
		{"/\u2028/x", "/"}, // line separator
		{"/runs\t", "/"},   // trailing control character
		{"/a\\b", "/"},     // backslash anywhere
		{"https://evil.example", "/"},
		{"http://evil.example/", "/"},
		{"javascript:alert(1)", "/"},
		{"evil.example", "/"},
		{"/?next=//evil.example", "/?next=//evil.example"}, // query only, still local
		{"/%2F/evil.example", "/%2F/evil.example"},
	} {
		if got := safeNext(tc.in); got != tc.want {
			t.Errorf("safeNext(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestThemeSwitchControl(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	anon, admin := en.bearer(""), en.session("admin")
	if st, login := anon.page("/"); st != 200 || !strings.Contains(login, `action="/login"`) {
		t.Fatalf("anonymous / is not the login page: %d", st)
	}
	for _, who := range []*caller{anon, admin} { // signed out and signed in
		st, body := who.page("/")
		if st != 200 {
			t.Fatalf("status %d", st)
		}
		wants := []string{
			`<script src="/static/theme.js"></script>`,
			`<button type="button" class="theme-toggle" id="theme-toggle" aria-label="Switch to dark theme"`,
			`class="theme-icon theme-icon-moon"`,
			`class="theme-icon theme-icon-sun"`,
		}
		if who == admin { // signed in: the switch is on the account page only
			wants = []string{`<script src="/static/theme.js"></script>`}
			if strings.Contains(body, `id="theme-toggle"`) {
				t.Error("a signed-in page other than the account page has a theme switch")
			}
			_, account := who.page("/account")
			contains(t, account, `<h2 id="appearance">Appearance</h2>`, `<button type="button" id="theme-toggle">Dark theme</button>`)
		}
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("page lacks %s", want)
			}
		}
		// The theme script must run before the stylesheet, and before the body.
		script, css := strings.Index(body, "/static/theme.js"), strings.Index(body, "/static/style.css")
		if script < 0 || css < 0 || script > css || script > strings.Index(body, "<body") {
			t.Errorf("theme.js (at %d) must precede style.css (at %d) and the body", script, css)
		}
		// No inline script: the CSP only allows scripts from this origin.
		if strings.Contains(body, "<script>") {
			t.Error("inline script in page")
		}
	}
	for _, p := range []string{"/static/theme.js", "/static/style.css"} {
		if st, _ := en.bearer("").page(p); st != 200 {
			t.Errorf("%s: %d", p, st)
		}
	}
	css, _ := os.ReadFile("static/style.css")
	for _, want := range []string{`@media (prefers-color-scheme: dark)`, `:root:not([data-theme="light"])`, `:root[data-theme="dark"]`, `:root[data-theme="light"]`} {
		if !strings.Contains(string(css), want) {
			t.Errorf("style.css lacks %s", want)
		}
	}
	// The service worker caches the shell cache-first: a new cache name makes
	// installed clients drop the old stylesheet and script.
	sw, _ := os.ReadFile("static/sw.js")
	if !strings.Contains(string(sw), `"/static/theme.js"`) || strings.Contains(string(sw), `"approk-ui-v1"`) {
		t.Error("sw.js must cache theme.js and use a new cache name")
	}
	js, _ := os.ReadFile("static/theme.js")
	if !strings.Contains(string(js), `"approk-theme"`) || !strings.Contains(string(js), "dataset.theme") {
		t.Error("theme.js does not persist and apply the theme")
	}
}
