package server

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
	"gopkg.in/yaml.v3"
)

// unlockAction is an action with a display block: it unlocks a server for the
// bot of a client.
func unlockAction() action.Action {
	a := action.Action{ID: "unlock", Title: "Unlock a server", Group: "demo",
		Display: &action.Display{Title: "Unlock ${server}", RequestedBy: "bot", Details: []string{"request"},
			Highlight: []action.Highlight{{Param: "tool", Label: "Tool"},
				{Param: "minutes", Label: "Access", Values: map[string]string{"0": "one call"}, Suffix: " min"},
				{Param: "code", Label: "Code"}}},
		Parts: []action.Part{part("unlock", action.Safe, "true")}}
	for _, n := range []string{"server", "tool", "bot", "code", "request", "arguments", "note"} {
		a.Params = append(a.Params, action.Param{Name: n, Type: "string"})
	}
	a.Params = append(a.Params, action.Param{Name: "minutes", Type: "int"})
	return a
}

func unlockParams() map[string]any {
	return map[string]any{"server": "uptime-kuma", "tool": "edit_monitor", "bot": "homey", "code": "K7M2QX", "request": "req-8841",
		"arguments": `{"id":42,"name":"Status page"}`, "note": "", "minutes": 0}
}

// portal is a client that asks for the unlock action.
func portal(en *env) *caller {
	return en.bearer(en.client("mcportal", store.Permissions{Actions: []string{"*"}, SubmitAction: true}))
}

// requestUnlock asks for a run; change overwrites parameters.
func requestUnlock(t *testing.T, c *caller, reason string, change map[string]any) runResponse {
	t.Helper()
	params := unlockParams()
	maps.Copy(params, change)
	var rr runResponse
	if st := c.do("POST", "/api/v1/actions/unlock/runs", map[string]any{"params": params, "reason": reason}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d %+v", st, rr)
	}
	return rr
}

func getPage(t *testing.T, c *caller, path string) string {
	t.Helper()
	st, body := c.page(path)
	if st != 200 {
		t.Fatalf("GET %s: %d", path, st)
	}
	return body
}

// card is the inbox card of an approval.
func card(t *testing.T, page, apID string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<a class="card item" href="/approvals/` + apID + `">.*?</a>`).FindString(page)
	if m == "" {
		t.Fatalf("no inbox card for %s", apID)
	}
	return m
}

func wantAll(t *testing.T, what, s string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(s, w) {
			t.Errorf("%s: %q is missing", what, w)
		}
	}
}

func wantNone(t *testing.T, what, s string, not ...string) {
	t.Helper()
	for _, w := range not {
		if strings.Contains(s, w) {
			t.Errorf("%s: has %q", what, w)
		}
	}
}

// fact is a row of the list at the top of a page.
func fact(label, value string) string {
	return "<dt>" + label + "</dt><dd><strong>" + value + "</strong></dd>"
}

// plainParam is a parameter in the open list "Parameters".
func plainParam(name, value string) string {
	return "<dt>" + name + `</dt><dd><code class="param-value">` + value + "</code></dd>"
}

func TestDisplayOnThePages(t *testing.T) {
	t.Parallel()
	en := newEnv(t, unlockAction())
	bot := portal(en)
	rr := requestUnlock(t, bot, "why", nil)
	apID := approvalID(t, rr.ApprovalURL)
	alice := webLogin(t, en, "alice")
	pages := map[string]string{"run": getPage(t, alice, "/runs/"+rr.RunID), "approval": getPage(t, alice, "/approvals/"+apID), "inbox": getPage(t, alice, "/")}
	for name, page := range pages {
		wantAll(t, name, page, "Unlock uptime-kuma", "homey (via mcportal)")
		wantNone(t, name, page, "client:mcportal")
	}
	wantAll(t, "runs", getPage(t, alice, "/runs"), "Unlock uptime-kuma")
	for _, name := range []string{"run", "approval"} {
		wantAll(t, name, infoRe.ReplaceAllString(pages[name], ""), fact("Tool", "edit_monitor"), fact("Access", "one call"), fact("Code", "K7M2QX"))
		wantAll(t, name+" details", infoRe.FindString(pages[name]), "Code hash", plainParam("minutes", "0"), plainParam("request", "req-8841"))
	}

	// A window of 15 minutes, for the same action.
	other := requestUnlock(t, bot, "why", map[string]any{"minutes": 15})
	page := getPage(t, alice, "/approvals/"+approvalID(t, other.ApprovalURL))
	wantAll(t, "15 minutes", infoRe.ReplaceAllString(page, ""), fact("Access", "15 min"))
	wantAll(t, "15 minutes, details", infoRe.FindString(page), plainParam("minutes", "15"))
}

func TestDisplayOfAUserRequest(t *testing.T) {
	t.Parallel()
	en := newEnv(t, unlockAction())
	alice := webLogin(t, en, "alice")
	st, loc, body := alice.form("/actions/unlock/run", url.Values{"p_server": {"uptime-kuma"}, "p_bot": {"homey"}, "p_minutes": {"0"}})
	if st != 303 {
		t.Fatalf("request on the page: %d %s", st, body)
	}
	r := en.lastRun(t)
	ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{loc, "/runs/" + r.ID, "/approvals/" + ap.ID, "/"} {
		page := getPage(t, alice, strings.TrimPrefix(path, en.cfg.Server.BaseURL))
		wantAll(t, path, page, "Unlock uptime-kuma", "user:alice")
		wantNone(t, path, page, "(via")
	}
}

// What a client writes never refuses the request; it is shown as without a
// display block then.
func TestDisplayFallsBack(t *testing.T) {
	t.Parallel()
	en := newEnv(t, unlockAction())
	bot, alice := portal(en), webLogin(t, en, "alice")
	for name, by := range map[string]string{"space": "ho mey", "direction": "homey\u202e", "long": strings.Repeat("a", 65), "empty": ""} {
		rr := requestUnlock(t, bot, "why "+name, map[string]any{"bot": by, "code": name})
		apID := approvalID(t, rr.ApprovalURL)
		for what, s := range map[string]string{"run": getPage(t, alice, "/runs/"+rr.RunID), "approval": getPage(t, alice, "/approvals/"+apID), "card": card(t, getPage(t, alice, "/"), apID)} {
			wantAll(t, name+" "+what, s, "client:mcportal", "Unlock uptime-kuma")
			wantNone(t, name+" "+what, s, "(via")
		}
	}
	for name, server := range map[string]string{"space": "up time", "direction": "up\u202etime", "long": strings.Repeat("a", 65), "empty": ""} {
		rr := requestUnlock(t, bot, "why "+name, map[string]any{"server": server, "code": name})
		wantAll(t, "server "+name, getPage(t, alice, "/approvals/"+approvalID(t, rr.ApprovalURL)), "<h1>Unlock a server</h1>", "homey (via mcportal)")
	}
}

// Before the approval nothing is hidden silently: a value is open on the page,
// except the parameters that the page names as standing only under Details.
func TestDisplayHidesNothingBeforeTheApproval(t *testing.T) {
	t.Parallel()
	en := newEnv(t, unlockAction())
	alice := webLogin(t, en, "alice")
	long := strings.Repeat("x", 201)
	rr := requestUnlock(t, portal(en), "why", map[string]any{"tool": long, "code": "", "note": "look here"})
	page := getPage(t, alice, "/approvals/"+approvalID(t, rr.ApprovalURL))
	open := infoRe.ReplaceAllString(page, "")
	wantAll(t, "open page", open, plainParam("server", "uptime-kuma"), plainParam("bot", "homey"), plainParam("note", "look here"), plainParam("tool", long),
		`<h3 id="args-title">Arguments</h3>`, "Status page", "Only under Details: the parameter <code>request</code>; without a value <code>code</code>.")
	wantNone(t, "open page", open, "req-8841", "<dt>Tool</dt><dd><strong>", "<dt>Code</dt>")
	if strings.Index(open, "Only under Details") > strings.Index(page, `<details class="info">`) {
		t.Error("the note about Details stands after them")
	}
	// Every parameter is under Details with its raw value.
	details := infoRe.FindString(page)
	for name := range unlockParams() {
		wantAll(t, "details", details, "<dt>"+name+"</dt>")
	}
	wantAll(t, "details", details, plainParam("request", "req-8841"), "&#34;Status page&#34;", `<dt>code</dt><dd><span class="muted">empty</span></dd>`)
	// The scripts are open while the decision is.
	if strings.Contains(page, `<details class="code"><summary>Code`) {
		t.Error("a script is folded before the approval")
	}

	// Empty arguments are named, arguments that are not an object are open.
	rr = requestUnlock(t, portal2(en), "why", map[string]any{"arguments": ""})
	wantAll(t, "empty arguments", infoRe.ReplaceAllString(getPage(t, alice, "/approvals/"+approvalID(t, rr.ApprovalURL)), ""),
		"without a value <code>arguments</code>, <code>note</code>.")
	rr = requestUnlock(t, portal2(en), "why", map[string]any{"arguments": "plain"})
	wantAll(t, "plain arguments", infoRe.ReplaceAllString(getPage(t, alice, "/approvals/"+approvalID(t, rr.ApprovalURL)), ""), plainParam("arguments", "plain"))
}

var portals atomic.Int32

// portal2 is one more client.
func portal2(en *env) *caller {
	return en.bearer(en.client("portal-"+strings.Repeat("i", int(portals.Add(1))), store.Permissions{Actions: []string{"*"}}))
}

func TestDisplayInboxCard(t *testing.T) {
	t.Parallel()
	b := unlockAction()
	b.ID, b.Title, b.Display.Title = "unlock-more", "Unlock more", "More ${server}"
	b.Parts = append(b.Parts, part("change", action.Reversible, "true"), part("drop", action.Irreversible, "true"))
	en := newEnv(t, unlockAction(), b, hello())
	bot, alice := portal(en), webLogin(t, en, "alice")
	rr := requestUnlock(t, bot, "why", map[string]any{"tool": strings.Repeat("t", 61)})
	apID := approvalID(t, rr.ApprovalURL)
	putReview(t, en, rr.RunID, "second", store.ReviewFailed, "no", true)
	c := card(t, getPage(t, alice, "/"), apID)
	wantAll(t, "card", c, "Unlock uptime-kuma", "<strong>"+strings.Repeat("t", 60)+"\u2026</strong>", "<strong>one call</strong>", "<strong>K7M2QX</strong>",
		"homey (via mcportal)", "in 23 h", `class="state failed"`)
	wantNone(t, "card", c, "safe", `class="item-id`, ">unlock<", "client:mcportal", strings.Repeat("t", 61))

	var more, plain runResponse
	if st := bot.do("POST", "/api/v1/actions/unlock-more/runs", map[string]any{"params": unlockParams()}, &more); st != 201 {
		t.Fatal(st)
	}
	c = card(t, getPage(t, alice, "/"), approvalID(t, more.ApprovalURL))
	wantAll(t, "card with risky parts", c, "reversible</span>", "irreversible</span>")
	wantNone(t, "card with risky parts", c, "safe")

	// An action without the block keeps its card.
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &plain); st != 201 {
		t.Fatal(st)
	}
	c = card(t, getPage(t, alice, "/"), approvalID(t, plain.ApprovalURL))
	wantAll(t, "card without a display", c, "Say hello", "safe</span>", `<div class="item-id muted" title="hello">hello</div>`, "<span>client:mcportal</span>")
	wantNone(t, "card without a display", c, "item-facts")
}

func TestDisplayOnTheReviewPage(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	a := unlockAction()
	a.Display.Highlight[0].Suffix = " <now>"
	var out struct {
		ID string `json:"submission_id"`
	}
	def, err := yaml.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if st := portal(en).do("POST", "/api/v1/action-submissions", def, &out); st != 201 && st != 202 {
		t.Fatalf("submit: %d", st)
	}
	page := getPage(t, webLogin(t, en, "alice"), "/submissions/"+out.ID)
	wantAll(t, "review page", page, "<h2 class=\"section\">Display</h2>", "<code>Unlock ${server}</code>", "parameter <code>bot</code>, not checked by approk",
		"<dt>Tool</dt><dd>parameter <code>tool</code><br>followed by &ldquo; &lt;now&gt;&rdquo;",
		"<dt>Access</dt><dd>parameter <code>minutes</code><br><code>0</code> is shown as &ldquo;one call&rdquo;<br>followed by &ldquo; min&rdquo;",
		"<dt>Code</dt><dd>parameter <code>code</code>", "<dt>Only under Details</dt><dd><code>request</code></dd>")
}

func compactJSON(b []byte) string {
	var out bytes.Buffer
	_ = json.Compact(&out, b)
	return out.String()
}

func TestDisplayInTheAPI(t *testing.T) {
	t.Parallel()
	en := newEnv(t, unlockAction(), hello())
	bot := portal(en)
	rr := requestUnlock(t, bot, "why", nil)
	var plain runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{}, &plain); st != 201 {
		t.Fatal(st)
	}
	full := `{"requester":"homey (via mcportal)","requested_by":"homey","via":"mcportal",` +
		`"highlight":[{"param":"tool","label":"Tool","value":"edit_monitor"},{"param":"minutes","label":"Access","value":"one call"},{"param":"code","label":"Code","value":"K7M2QX"}],` +
		`"details":["request"]}`
	get := func(id string) map[string]json.RawMessage {
		var out struct {
			Run map[string]json.RawMessage `json:"run"`
		}
		if st := bot.do("GET", "/api/v1/runs/"+id, nil, &out); st != 200 {
			t.Fatal(st)
		}
		return out.Run
	}
	run := get(rr.RunID)
	if compactJSON(run["display"]) != full || string(run["title"]) != `"Unlock uptime-kuma"` {
		t.Errorf("run: title %s, display %s, want %s", run["title"], run["display"], full)
	}
	var params map[string]string
	_ = json.Unmarshal(run["params"], &params)
	if params["minutes"] != "0" || params["bot"] != "homey" || params["request"] != "req-8841" || len(params) != 8 {
		t.Errorf("the params of the run changed: %v", params)
	}
	if _, ok := get(plain.RunID)["display"]; ok {
		t.Error("a run of an action without the block has a display")
	}
	var list struct {
		Approvals []map[string]json.RawMessage `json:"approvals"`
	}
	if st := en.session("alice").do("GET", "/api/v1/approvals", nil, &list); st != 200 || len(list.Approvals) != 2 {
		t.Fatalf("approvals: %d %v", st, list)
	}
	for _, a := range list.Approvals {
		if string(a["requester"]) != `"client:mcportal"` {
			t.Errorf("requester = %s", a["requester"])
		}
		want := ""
		if string(a["action_id"]) == `"unlock"` {
			want = full
		}
		if compactJSON(a["display"]) != want {
			t.Errorf("%s: display %s, want %s", a["action_id"], a["display"], want)
		}
	}
}

func TestDisplayRefusedForAdhoc(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	sub := map[string]any{"title": "T", "reason": "r", "parts": []action.Part{part("a", action.Safe, "true")}}
	var out map[string]any
	if st := bot.do("POST", "/api/v1/runs", sub, &out); st != 201 {
		t.Fatalf("without a display: %d %v", st, out)
	}
	sub["title"], sub["display"] = "U", map[string]any{"title": "X"}
	if st := bot.do("POST", "/api/v1/runs", sub, &out); st != 400 {
		t.Errorf("with a display: %d %v, want 400", st, out)
	}
}

func TestDisplayNoneWithoutTheBlock(t *testing.T) {
	t.Parallel()
	a := unlockAction()
	a.Display = nil
	en := newEnv(t, a)
	rr := requestUnlock(t, portal(en), "why", nil)
	alice := webLogin(t, en, "alice")
	for _, path := range []string{"/runs/" + rr.RunID, "/approvals/" + approvalID(t, rr.ApprovalURL)} {
		page := getPage(t, alice, path)
		wantAll(t, path, infoRe.ReplaceAllString(page, ""), "<h1>Unlock a server</h1>", "<dd>client:mcportal</dd>", plainParam("request", "req-8841"), plainParam("minutes", "0"), plainParam("tool", "edit_monitor"), plainParam("note", ""))
		wantNone(t, path, page, "Only under Details", "raw values", "(via")
	}
}
