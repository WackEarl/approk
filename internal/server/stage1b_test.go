package server

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pquerna/otp/totp"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/callback"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// ---- MCP ----

type bearerRT struct{ tok string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.tok)
	return http.DefaultTransport.RoundTrip(r)
}

func (en *env) mcp(tok string) *mcp.ClientSession {
	en.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: en.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerRT{tok}}, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		en.t.Fatal(err)
	}
	en.t.Cleanup(func() { cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		out[tl.Name] = tl
	}
	return out
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) (map[string]any, bool, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := ""
	if len(res.Content) > 0 {
		text = res.Content[0].(*mcp.TextContent).Text
	}
	var out map[string]any
	if !res.IsError {
		json.Unmarshal([]byte(text), &out)
	}
	return out, res.IsError, text
}

func auto() action.Action {
	return action.Action{ID: "auto", Title: "Auto check", Approval: action.ApprovalNone,
		Parts: []action.Part{part("check", action.Safe, "echo checked")}}
}

func hidden() action.Action {
	no := false
	a := action.Action{ID: "hidden", Title: "Hidden", Parts: []action.Part{part("h", action.Safe, "true")}}
	a.MCP = &action.MCPOptions{Expose: &no}
	return a
}

func TestMCPAuth(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	for name, hdr := range map[string]string{"none": "", "bad token": "Bearer apk_00000000_" + strings.Repeat("0", 48)} {
		r, _ := http.NewRequest(http.MethodPost, en.srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		r.Header.Set("Content-Type", "application/json")
		if hdr != "" {
			r.Header.Set("Authorization", hdr)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Fatalf("%s: %d", name, resp.StatusCode)
		}
	}
	// A user session is not enough: MCP is for client tokens only.
	u := en.session("admin")
	resp := u.req("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`), "application/json")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("session accepted: %d", resp.StatusCode)
	}
}

func TestMCPToolsFollowRights(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello(), auto(), hidden())
	narrow := toolNames(t, en.mcp(en.client("narrow", store.Permissions{Actions: []string{"hello", "hidden"}})))
	for _, want := range []string{"approk_list_actions", "action_hello", "approk_run_action", "approk_get_run", "approk_get_logs", "approk_list_runs", "approk_get_approval"} {
		if narrow[want] == nil {
			t.Errorf("missing %s", want)
		}
	}
	for _, not := range []string{"action_auto", "action_hidden", "approk_submit_script", "approk_submit_action", "approk_cancel_run", "approk_search_audit", "approk_share_document"} {
		if narrow[not] != nil {
			t.Errorf("unexpected %s", not)
		}
	}
	full := toolNames(t, en.mcp(en.client("full", store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, SubmitAction: true,
		ShareDocument: true, ReadAudit: true, Cancel: true})))
	for _, want := range []string{"action_auto", "approk_submit_script", "approk_submit_action", "approk_get_action_submission", "approk_cancel_run", "approk_search_audit", "approk_share_document"} {
		if full[want] == nil {
			t.Errorf("full: missing %s", want)
		}
	}
	for name := range full {
		if strings.Contains(name, "approve") || strings.Contains(name, "deny") || strings.Contains(name, "decide") {
			t.Errorf("approval tool exposed: %s", name)
		}
	}
	none := toolNames(t, en.mcp(en.client("none", store.Permissions{})))
	if none["approk_run_action"] != nil || none["action_hello"] != nil {
		t.Error("client without actions sees action tools")
	}
	// Typed schema for the parameters.
	b, _ := json.Marshal(narrow["action_hello"].InputSchema)
	if !strings.Contains(string(b), `"enum":["world","moon"]`) || !strings.Contains(string(b), `"wait_seconds"`) {
		t.Fatal(string(b))
	}
}

func TestMCPRunFlow(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, hello(), auto())
	cs := en.mcp(en.client("bot", store.Permissions{Actions: []string{"*"}}))

	out, isErr, text := call(t, cs, "action_hello", map[string]any{"params": map[string]any{"who": "moon"}, "reason": "test"})
	if isErr || out["state"] != store.StatePendingApproval || out["approval_url"] == nil {
		t.Fatalf("%v %s", out, text)
	}
	runID := out["run_id"].(string)
	if _, isErr, text := call(t, cs, "action_hello", map[string]any{"params": map[string]any{"who": "mars"}}); !isErr || !strings.Contains(text, "validation_failed") {
		t.Fatalf("bad param accepted: %s", text)
	}
	if _, isErr, text := call(t, cs, "approk_run_action", map[string]any{"action": "nope"}); !isErr || !strings.Contains(text, "not_found") {
		t.Fatal(text)
	}
	ap, _, _ := call(t, cs, "approk_get_approval", map[string]any{"run_id": runID})
	if ap["approval"].(map[string]any)["state"] != "pending" {
		t.Fatal(ap)
	}
	alice := en.session("alice")
	if st := alice.do("POST", "/api/v1/approvals/"+approvalID(t, out["approval_url"].(string))+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatal(st)
	}
	en.waitRun(runID)
	run, _, _ := call(t, cs, "approk_get_run", map[string]any{"run_id": runID})
	if run["run"].(map[string]any)["state"] != store.StateSucceeded || run["approval_state"] != "approved" {
		t.Fatal(run)
	}
	logs, _, _ := call(t, cs, "approk_get_logs", map[string]any{"run_id": runID})
	if !strings.Contains(logs["log"].(string), "hello moon") {
		t.Fatal(logs)
	}
	list, _, _ := call(t, cs, "approk_list_runs", map[string]any{"action": "hello"})
	if len(list["runs"].([]any)) != 1 {
		t.Fatal(list)
	}

	// wait_seconds returns the finished run for actions without approval.
	en.s.MCPWaitPoll = 20 * time.Millisecond
	done, isErr, text := call(t, cs, "action_auto", map[string]any{"wait_seconds": 10})
	if isErr || done["state"] != store.StateSucceeded || done["run"] == nil {
		t.Fatalf("%v %s", done, text)
	}

	// Another client cannot read the run.
	other := en.mcp(en.client("other", store.Permissions{Actions: []string{"hello"}}))
	if _, isErr, _ := call(t, other, "approk_get_run", map[string]any{"run_id": runID}); !isErr {
		t.Fatal("foreign run visible")
	}
}

func TestMCPSubmitAndShare(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	cs := en.mcp(en.client("bot", store.Permissions{SubmitAdhoc: true, SubmitAction: true, ShareDocument: true, ReadAudit: true, Cancel: true}))
	sub := map[string]any{"title": "Check disk", "reason": "test", "parts": []any{map[string]any{
		"id": "df", "title": "df", "purpose": "show disk", "category": "safe", "executor": "local", "language": "bash",
		"code": "df -h", "test": map[string]any{"run": "true"}}}}
	out, isErr, text := call(t, cs, "approk_submit_script", sub)
	if isErr || out["state"] != store.StatePendingApproval {
		t.Fatalf("%v %s", out, text)
	}
	if _, isErr, text := call(t, cs, "approk_cancel_run", map[string]any{"run_id": out["run_id"]}); isErr {
		t.Fatal(text)
	}
	def := "id: saved-one\ntitle: Saved\nparts:\n  - id: a\n    title: a\n    purpose: p\n    category: safe\n    executor: local\n    language: bash\n    code: echo hi\n    test: { run: \"true\" }\n"
	sv, isErr, text := call(t, cs, "approk_submit_action", map[string]any{"definition": def})
	if isErr || sv["state"] != store.VersionPending || sv["version_no"] != float64(1) {
		t.Fatalf("%v %s", sv, text)
	}
	got, _, _ := call(t, cs, "approk_get_action_submission", map[string]any{"submission_id": sv["submission_id"]})
	if got["submission"].(map[string]any)["state"] != store.VersionPending {
		t.Fatal(got)
	}
	doc, isErr, text := call(t, cs, "approk_share_document", map[string]any{"title": "Notes", "format": "markdown", "content": "# Hi"})
	if isErr || !strings.HasPrefix(doc["view_url"].(string), "https://approk.example/documents/") {
		t.Fatalf("%v %s", doc, text)
	}
	if _, isErr, text := call(t, cs, "approk_share_document", map[string]any{"title": "x", "format": "html", "content": "<b>"}); !isErr || !strings.Contains(text, "format") {
		t.Fatal(text)
	}
	audit, _, _ := call(t, cs, "approk_search_audit", map[string]any{"event": "document_shared"})
	if len(audit["entries"].([]any)) != 1 {
		t.Fatal(audit)
	}
}

// A client has one open ad-hoc request per title: the second one is refused
// with the run id of the first (MCP and REST), until the first is cancelled.
func TestMCPSubmitScriptSameTitle(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{SubmitAdhoc: true, Cancel: true})
	cs := en.mcp(tok)
	submit := func(code string) map[string]any {
		return map[string]any{"title": "Restart agent", "reason": "test", "parts": []any{map[string]any{
			"id": "a", "title": "a", "purpose": "restart", "category": "safe", "executor": "local", "language": "bash",
			"code": code, "test": map[string]any{"run": "true"}}}}
	}
	first, isErr, text := call(t, cs, "approk_submit_script", submit("echo one"))
	if isErr || first["state"] != store.StatePendingApproval {
		t.Fatalf("first request: %v %s", first, text)
	}
	id := first["run_id"].(string)

	// The same request again is the same run, not an error.
	if again, isErr, text := call(t, cs, "approk_submit_script", submit("echo one")); isErr || again["run_id"] != id || again["deduped"] != true {
		t.Fatalf("same request: %v %s", again, text)
	}

	_, isErr, text = call(t, cs, "approk_submit_script", submit("echo two"))
	if !isErr || !strings.Contains(text, "already has the title") || !strings.Contains(text, id) {
		t.Fatalf("second request over MCP: isError=%v %q, want a refusal naming run %s", isErr, text, id)
	}
	var apiErr struct {
		Code string `json:"code"`
	}
	bot := en.bearer(tok)
	if st := bot.do("POST", "/api/v1/runs", submit("echo two"), &apiErr); st != http.StatusConflict || apiErr.Code != "conflict" {
		t.Fatalf("second request over REST: %d %+v, want 409 conflict", st, apiErr)
	}
	runs, err := en.st.ListRuns(t.Context(), store.RunFilter{Limit: 100})
	if err != nil || len(runs) != 1 {
		t.Fatalf("%d runs (%v), want 1", len(runs), err)
	}

	if _, isErr, text := call(t, cs, "approk_cancel_run", map[string]any{"run_id": id}); isErr {
		t.Fatal(text)
	}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", submit("echo two"), &rr); st != http.StatusCreated || rr.State != store.StatePendingApproval {
		t.Fatalf("after the cancel: %d %+v, want 201 pending_approval", st, rr)
	}
}

// ---- live log (SSE) ----

type sseEvent struct{ name, id, data string }

func readSSE(t *testing.T, body io.Reader) []sseEvent {
	t.Helper()
	var out []sseEvent
	var cur sseEvent
	var data []string
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur.name != "" {
				cur.data = strings.Join(data, "\n")
				out = append(out, cur)
				if cur.name == "end" {
					return out
				}
			}
			cur, data = sseEvent{}, nil
		case strings.HasPrefix(line, "event: "):
			cur.name = line[7:]
		case strings.HasPrefix(line, "id: "):
			cur.id = line[4:]
		case strings.HasPrefix(line, "data: "):
			data = append(data, line[6:])
		}
	}
	return out
}

func TestLiveLogStream(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	slow := action.Action{ID: "slow", Title: "Slow", Approval: action.ApprovalNone,
		Parts: []action.Part{part("s", action.Safe, "echo one; sleep 0.6; echo two")}}
	en := newEnv(t, slow)
	tok := en.client("bot", store.Permissions{Actions: []string{"slow"}})
	bot := en.bearer(tok)
	var created runResponse
	if st := bot.do("POST", "/api/v1/actions/slow/runs", map[string]any{"reason": "x"}, &created); st != 201 {
		t.Fatal(st)
	}
	resp := bot.req("GET", "/api/v1/runs/"+created.RunID+"/stream", nil, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(resp.StatusCode, resp.Header)
	}
	evs := readSSE(t, resp.Body)
	var log strings.Builder
	var states []string
	firstID := ""
	for _, e := range evs {
		switch e.name {
		case "log":
			log.WriteString(e.data + "\n")
			if firstID == "" {
				firstID = e.id
			}
		case "state":
			states = append(states, e.data)
		}
	}
	if len(evs) == 0 || evs[len(evs)-1].name != "end" || evs[len(evs)-1].data != store.StateSucceeded {
		t.Fatalf("no end event: %+v", evs)
	}
	if !strings.Contains(log.String(), "one") || !strings.Contains(log.String(), "two") {
		t.Fatalf("log %q", log.String())
	}
	if states[len(states)-1] != store.StateSucceeded {
		t.Fatal(states)
	}
	// Resume after the first chunk: the first chunk is not sent again.
	r, _ := http.NewRequest(http.MethodGet, en.srv.URL+"/api/v1/runs/"+created.RunID+"/stream", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	r.Header.Set("Last-Event-ID", firstID)
	resp2, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var again strings.Builder
	for _, e := range readSSE(t, resp2.Body) {
		if e.name == "log" {
			again.WriteString(e.data + "\n")
		}
	}
	if strings.Contains(again.String(), "one\n") && !strings.Contains(log.String(), "one\ntwo") {
		t.Fatalf("resume resent old output: %q", again.String())
	}
	if len(again.String()) >= len(log.String()) && firstID != "" {
		t.Fatalf("resume not shorter: %q vs %q", again.String(), log.String())
	}
	// Other clients cannot stream the run.
	other := en.bearer(en.client("other", store.Permissions{Actions: []string{"slow"}}))
	if resp := other.req("GET", "/api/v1/runs/"+created.RunID+"/stream", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatal("foreign stream allowed", resp.StatusCode)
	}
	// The run page wires the live log only while the run is active.
	_, page := en.session("alice").page("/runs/" + created.RunID)
	if strings.Contains(page, "data-stream") {
		t.Fatal("finished run still streams")
	}
}

func TestReadFromKeepsPartialLines(t *testing.T) {
	t.Parallel()
	p := t.TempDir() + "/run.log"
	writeFile(t, p, "a\r\nb\npart")
	s, n := readFrom(p, 0, false)
	if s != "a\nb\n" || n != int64(len("a\r\nb\n")) {
		t.Fatalf("%q %d", s, n)
	}
	s, n = readFrom(p, n, true)
	if s != "part" || n != 4 {
		t.Fatalf("%q %d", s, n)
	}
}

// ---- TOTP ----

func code(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	c, err := totp.GenerateCode(secret, at)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (en *env) login(user, pw, code string) (int, map[string]any) {
	var out map[string]any
	st := en.bearer("").do("POST", "/api/v1/auth/login", map[string]string{"username": user, "password": pw, "totp": code}, &out)
	return st, out
}

// Guessing the password or the code while disabling or confirming TOTP with a
// valid session is throttled like a login, without locking the real login.
func TestTOTPChangesAreThrottled(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	alice := en.session("alice")
	var setup totpSetup
	if st := alice.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	var e map[string]any
	for i := range 5 {
		if st := alice.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": "000000"}, &e); st != 400 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	good := code(t, setup.Secret, time.Now())
	if st := alice.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": good}, &e); st != 429 {
		t.Fatalf("confirm not throttled: %d", st)
	}

	admin := en.session("admin")
	if st := admin.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 {
		t.Fatal(st)
	}
	var conf struct {
		Codes []string `json:"recovery_codes"`
	}
	if st := admin.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code(t, setup.Secret, time.Now())}, &conf); st != 200 {
		t.Fatal(st)
	}
	for i := range 5 {
		if st := admin.do("DELETE", "/api/v1/me/totp", map[string]string{"password": "wrong", "code": conf.Codes[0]}, &e); st != 403 {
			t.Fatalf("attempt %d: %d", i, st)
		}
	}
	if st := admin.do("DELETE", "/api/v1/me/totp", map[string]string{"password": password, "code": conf.Codes[1]}, &e); st != 429 {
		t.Fatalf("disable not throttled: %d", st)
	}
	// The sign-in itself is not locked by these attempts.
	if st, out := en.login("admin", password, conf.Codes[2]); st != 200 {
		t.Fatal(st, out)
	}
}

func TestTOTPFlow(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	alice := en.session("alice")
	var setup totpSetup
	if st := alice.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &setup); st != 200 || setup.Secret == "" || !strings.HasPrefix(setup.QR, "data:image/png;base64,") {
		t.Fatal(st, setup)
	}
	var e map[string]any
	if st := alice.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": "000000"}, &e); st != 400 {
		t.Fatal("wrong code confirmed", st)
	}
	var conf struct {
		Codes []string `json:"recovery_codes"`
	}
	if st := alice.do("POST", "/api/v1/me/totp/confirm", map[string]string{"code": code(t, setup.Secret, time.Now())}, &conf); st != 200 || len(conf.Codes) != 10 {
		t.Fatal(st, conf)
	}
	if st := alice.do("POST", "/api/v1/me/totp", map[string]string{"password": password}, &e); st != 409 {
		t.Fatal("second setup allowed", st)
	}

	if st, out := en.login("alice", password, ""); st != 401 || out["code"] != "totp_required" {
		t.Fatal(st, out)
	}
	if st, out := en.login("alice", password, "123456"); st != 401 || out["code"] != "bad_totp" {
		t.Fatal(st, out)
	}
	if st, out := en.login("alice", "wrong", code(t, setup.Secret, time.Now().Add(30*time.Second))); st != 401 || out["code"] != "bad_login" {
		t.Fatal(st, out)
	}
	next := code(t, setup.Secret, time.Now().Add(30*time.Second))
	if st, out := en.login("alice", password, next); st != 200 {
		t.Fatal(st, out)
	}
	if st, out := en.login("alice", password, next); st != 401 || out["code"] != "bad_totp" {
		t.Fatal("replayed code accepted", st, out)
	}
	if st, _ := en.login("alice", password, strings.ToUpper(conf.Codes[0])); st != 200 {
		t.Fatal("recovery code rejected")
	}
	if st, _ := en.login("alice", password, conf.Codes[0]); st != 401 {
		t.Fatal("recovery code reused")
	}
	if es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "recovery_code_used"}); len(es) != 1 || !strings.Contains(es[0].Details, "9 left") {
		t.Fatal(es)
	}

	// Disabling needs password and a code.
	if st := alice.do("DELETE", "/api/v1/me/totp", map[string]string{"password": "wrong", "code": conf.Codes[1]}, &e); st != 403 {
		t.Fatal(st)
	}
	if st := alice.do("DELETE", "/api/v1/me/totp", map[string]string{"password": password, "code": conf.Codes[1]}, &e); st != 200 {
		t.Fatal(st, e)
	}
	if st, _ := en.login("alice", password, ""); st != 200 {
		t.Fatal("login after disable")
	}
}

func TestTOTPWeb(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	_, login := en.bearer("").page("/login")
	if !strings.Contains(login, `name="totp"`) {
		t.Fatal("login form has no code field")
	}
	bob := en.session("victor")
	st, _, body := bob.form("/account/totp", url.Values{"password": {password}})
	if st != 200 || !strings.Contains(body, "data:image/png;base64,") {
		t.Fatal(st, body)
	}
	secret := regexp.MustCompile(`Key: <code>([A-Z2-7]+)</code>`).FindStringSubmatch(body)
	if secret == nil {
		t.Fatal(body)
	}
	st, _, body = bob.form("/account/totp/confirm", url.Values{"code": {code(t, secret[1], time.Now())}})
	if st != 200 || !strings.Contains(body, "recovery codes") {
		t.Fatal(st, body)
	}
	_, acct := bob.page("/account")
	if !strings.Contains(acct, "Recovery codes left: 10") {
		t.Fatal(acct)
	}
	// Web login with the code.
	jar := newJarClient()
	c := &caller{en: en, hc: jar}
	st, loc, _ := c.form("/login", url.Values{"username": {"victor"}, "password": {password}})
	if st != 401 {
		t.Fatal("web login without code", st, loc)
	}
	st, loc, _ = c.form("/login", url.Values{"username": {"victor"}, "password": {password}, "totp": {code(t, secret[1], time.Now().Add(30*time.Second))}})
	if st != 303 || loc != "/" {
		t.Fatal(st, loc)
	}
}

// ---- documents ----

func TestDocuments(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	noRight := en.bearer(en.client("plain", store.Permissions{}))
	var e map[string]any
	if st := noRight.do("POST", "/api/v1/documents", map[string]string{"title": "x", "format": "text", "content": "x"}, &e); st != 403 {
		t.Fatal("document without right", st)
	}
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	png := base64.StdEncoding.EncodeToString(testPNG(t, 2, 2))
	evil := "# Report\n\n<script>alert(1)</script>\n[x](javascript:alert(1))\n<img src=x onerror=alert(1)>\n![chart](chart.png)\n![ext](https://tracker.example/p.gif)"
	var created map[string]string
	if st := bot.do("POST", "/api/v1/documents", map[string]any{"title": "Weekly <b>report</b>", "format": "markdown", "content": evil,
		"attachments": []map[string]string{{"name": "chart.png", "mime": "image/png", "data": png}}}, &created); st != 201 {
		t.Fatal(st, created)
	}
	id := created["document_id"]
	if created["view_url"] != "https://approk.example/documents/"+id {
		t.Fatal(created)
	}
	// Clients cannot read documents back; only user sessions.
	if st := bot.do("GET", "/api/v1/documents/"+id, nil, &e); st != 403 {
		t.Fatal("client read document", st)
	}
	anon := &caller{en: en, hc: newJarClient()}
	if st, _ := anon.page("/documents/" + id); st != 303 {
		t.Fatal("anonymous view", st)
	}
	viewer := en.session("victor")
	st, page := viewer.page("/documents/" + id)
	if st != 200 {
		t.Fatal(st)
	}
	low := strings.ToLower(page)
	for _, bad := range []string{"<script>alert", "onerror", `href="javascript`, "tracker.example", "<b>report</b>"} {
		if strings.Contains(low, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	if !strings.Contains(page, `<img src="/documents/`+id+`/files/chart.png" alt="chart">`) || !strings.Contains(page, "Weekly &lt;b&gt;report&lt;/b&gt;") {
		t.Fatal(page)
	}
	resp := viewer.req("GET", "/documents/"+id+"/files/chart.png", nil, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatal(resp.StatusCode, resp.Header)
	}
	if st, _ := viewer.page("/documents/" + id + "/files/..%2Fcontent"); st != 404 {
		t.Fatal("traversal", st)
	}
	_, list := viewer.page("/documents")
	if !strings.Contains(list, "/documents/"+id) || !strings.Contains(list, "bot") {
		t.Fatal(list)
	}
	var doc map[string]any
	if st := viewer.do("GET", "/api/v1/documents/"+id, nil, &doc); st != 200 || doc["content"] != evil {
		t.Fatal(st)
	}

	// Plain text and images.
	var txt map[string]string
	bot.do("POST", "/api/v1/documents", map[string]string{"title": "Log", "format": "text", "content": "<script>x</script>"}, &txt)
	_, page = viewer.page("/documents/" + txt["document_id"])
	if strings.Contains(page, "<script>x") || !strings.Contains(page, "&lt;script&gt;x") {
		t.Fatal(page)
	}
	var img map[string]string
	if st := bot.do("POST", "/api/v1/documents", map[string]string{"title": "Pic", "format": "image", "mime": "image/png", "content": png}, &img); st != 201 {
		t.Fatal(st)
	}
	resp = viewer.req("GET", "/documents/"+img["document_id"]+"/raw", nil, "")
	resp.Body.Close()
	if resp.Header.Get("Content-Type") != "image/png" {
		t.Fatal(resp.Header)
	}

	// Size limit.
	if st := bot.do("POST", "/api/v1/documents", map[string]string{"title": "Big", "format": "text", "content": strings.Repeat("x", en.cfg.Documents.MaxBytes+1)}, &e); st != 413 {
		t.Fatal("too large accepted", st, e)
	}
	// No run, no approval, one audit entry per document.
	if runs, _ := en.st.ListRuns(t.Context(), store.RunFilter{}); len(runs) != 0 {
		t.Fatal("document created a run")
	}
	if es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "document_shared"}); len(es) != 3 || !strings.Contains(es[2].Details, "format=markdown") {
		t.Fatal(es)
	}
}

func TestPruneDocuments(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	var d map[string]string
	bot.do("POST", "/api/v1/documents", map[string]string{"title": "Old", "format": "text", "content": "x"}, &d)
	s, _ := New(en.e, "test", slog.New(slog.DiscardHandler))
	en.cfg.Documents.Retention = config.Duration(-time.Hour)
	if n, err := s.PruneDocuments(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := en.st.DocumentByID(t.Context(), d["document_id"]); err == nil {
		t.Fatal("document not removed")
	}
}

// ---- callbacks ----

func TestCallbackAdmin(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.client("bot", store.Permissions{})
	cs, _ := en.st.Clients(t.Context())
	adm := en.session("admin")
	var e map[string]any
	if st := adm.do("PUT", "/api/v1/admin/clients/"+cs[0].ID+"/callback", map[string]string{"confirm_password": password, "url": "ftp://x"}, &e); st != 400 {
		t.Fatal(st)
	}
	var out map[string]string
	if st := adm.do("PUT", "/api/v1/admin/clients/"+cs[0].ID+"/callback", map[string]string{"confirm_password": password, "url": "https://hooks.example/a"}, &out); st != 200 || !strings.HasPrefix(out["secret"], "whsec_") {
		t.Fatal(st, out)
	}
	if c, _ := en.st.ClientByID(t.Context(), cs[0].ID); c.CallbackURL != "https://hooks.example/a" {
		t.Fatal(c)
	}
	if st := en.session("alice").do("PUT", "/api/v1/admin/clients/"+cs[0].ID+"/callback", map[string]string{"confirm_password": password, "url": "https://x.example"}, &e); st != 403 {
		t.Fatal("non-admin set callback")
	}
	_, page := adm.page("/admin")
	if !strings.Contains(page, `<span class="callback-url">https://hooks.example/a</span>`) {
		t.Fatal("admin page lacks callback")
	}
	st, _, body := adm.form("/admin/clients/"+cs[0].ID+"/callback", url.Values{"confirm_password": {password}, "url": {"https://hooks.example/b"}})
	if st != 200 || !strings.Contains(body, "whsec_") {
		t.Fatal(st)
	}
	if st := adm.do("DELETE", "/api/v1/admin/clients/"+cs[0].ID+"/callback", map[string]string{"confirm_password": password}, &e); st != 200 {
		t.Fatal(st)
	}
	if c, _ := en.st.ClientByID(t.Context(), cs[0].ID); c.CallbackURL != "" {
		t.Fatal("callback not removed")
	}
}

func TestCallbacksEndToEnd(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	var mu sync.Mutex
	var got []callback.Payload
	var secret string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if !callback.Verify(secret, r.Header.Get(callback.HeaderSignature), b, time.Now(), time.Minute) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var p callback.Payload
		json.Unmarshal(b, &p)
		got = append(got, p)
	}))
	defer hook.Close()
	var d *callback.Dispatcher
	var opts envOptions
	opts.beforeStart = func(e *engine.Engine, cfg *config.Config, st *store.Store) {
		cfg.Callbacks.AllowLoopback = true
		var err error
		if d, err = callback.New(st, cfg, e.Box(), slog.New(slog.DiscardHandler), "test"); err != nil {
			t.Error(err)
			return
		}
		e.OnEvent(d.Notify)
		d.Start(t.Context())
	}
	en := newEnvWith(t, opts, hello())
	defer d.Stop(time.Second)
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"hello"}}))
	cs, _ := en.st.Clients(t.Context())
	var out map[string]string
	en.session("admin").do("PUT", "/api/v1/admin/clients/"+cs[0].ID+"/callback", map[string]string{"confirm_password": password, "url": hook.URL + "/cb"}, &out)
	mu.Lock()
	secret = out["secret"]
	mu.Unlock()

	var created runResponse
	bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &created)
	en.session("alice").do("POST", "/api/v1/approvals/"+approvalID(t, created.ApprovalURL)+"/approve", map[string]any{}, nil)
	en.waitRun(created.RunID)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	var events []string
	for _, p := range got {
		events = append(events, p.Event)
		if p.RunID != created.RunID || p.RunURL != "https://approk.example/runs/"+created.RunID {
			t.Fatalf("%+v", p)
		}
	}
	if strings.Join(events, ",") != "approval_requested,approved,run_finished" {
		t.Fatal(events)
	}
	if got[2].State != store.StateSucceeded || len(got[2].Parts) != 1 || got[2].Parts[0].ExitCode == nil {
		t.Fatalf("%+v", got[2])
	}
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newJarClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func TestMCPAuditTimeRange(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	cs := en.mcp(en.client("bot", store.Permissions{ReadAudit: true}))
	en.st.Audit(t.Context(), "x", "probe", "", "", "")
	now := time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	// Same value for from and to must keep both bounds (regression).
	out, isErr, text := call(t, cs, "approk_search_audit", map[string]any{"event": "probe", "from": "2000-01-01T00:00:00Z", "to": "2000-01-01T00:00:00Z"})
	if isErr || len(out["entries"].([]any)) != 0 {
		t.Fatalf("%v %s", out, text)
	}
	out, _, _ = call(t, cs, "approk_search_audit", map[string]any{"event": "probe", "from": "2000-01-01T00:00:00Z", "to": now})
	if len(out["entries"].([]any)) != 1 {
		t.Fatal(out)
	}
	if _, isErr, _ := call(t, cs, "approk_search_audit", map[string]any{"from": "yesterday"}); !isErr {
		t.Fatal("bad time accepted")
	}
}
