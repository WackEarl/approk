package server

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// REST and MCP refuse the same withdrawals for the same reason.
func TestDecisionCancelRefusedOverRESTAndMCP(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	owner := en.client("bot", store.Permissions{AskDecision: true})
	reader := en.client("reader", store.Permissions{AskDecision: true, ReadAllDecisions: true})
	plain := en.client("plain", store.Permissions{ReadAllDecisions: true})
	bot, alice := en.bearer(owner), en.session("alice")
	open, answered := webDecision(t, bot, nil), webDecision(t, bot, nil)
	if st := alice.do("POST", "/api/v1/decisions/"+answered+"/answer", map[string]any{"key": "a"}, nil); st != 200 {
		t.Fatal(st)
	}
	expired := storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	for _, tt := range []struct {
		name, token, id string
		status          int
		code, tool      string // code of REST, text of MCP
	}{
		{"foreign, with read_all_decisions", reader, open, 404, "not_found", "not found"},
		{"unknown", owner, "nope", 404, "not_found", "not found"},
		{"answered", owner, answered, 409, "conflict", "the decision is answered"},
		{"expired", owner, expired, 409, "conflict", "the decision is expired"},
		{"without ask_decision", plain, open, 403, "forbidden", "approk_cancel_decision"},
	} {
		var e map[string]any
		if st := en.bearer(tt.token).do("POST", "/api/v1/decisions/"+tt.id+"/cancel", nil, &e); st != tt.status || e["code"] != tt.code {
			t.Errorf("%s: %d %v, want %d %s", tt.name, st, e, tt.status, tt.code)
		}
		if msg := callErr(t, en.mcp(tt.token), "approk_cancel_decision", map[string]any{"decision_id": tt.id}); !strings.Contains(msg, tt.tool) {
			t.Errorf("%s over MCP: %q, want %q", tt.name, msg, tt.tool)
		}
	}
	// A person does not withdraw, and nobody does without signing in.
	if st := alice.do("POST", "/api/v1/decisions/"+open+"/cancel", nil, nil); st != 403 {
		t.Errorf("a user: %d, want 403", st)
	}
	if d := storedDecision(t, en, open); d.State != store.DecisionOpen {
		t.Errorf("after the refusals the decision is %s", d.State)
	}
}

func TestDecisionCancelOverRESTAndMCP(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{AskDecision: true})
	bot, cs, alice := en.bearer(tok), en.mcp(tok), webLogin(t, en, "alice")
	kept := webDecision(t, bot, func(m map[string]any) { m["question"] = "Kept question" })
	viaREST := webDecision(t, bot, func(m map[string]any) { m["question"], m["context"] = "Settled question", "The background." })
	viaMCP := webDecision(t, bot, func(m map[string]any) { m["question"] = "Other question" })

	for range 2 {
		var rest, read map[string]any
		if st := bot.do("POST", "/api/v1/decisions/"+viaREST+"/cancel", nil, &rest); st != 200 {
			t.Fatal(st)
		}
		bot.do("GET", "/api/v1/decisions/"+viaREST, nil, &read)
		if rest["state"] != "cancelled" || rest["answer"] != nil || !reflect.DeepEqual(rest, read) {
			t.Errorf("REST = %v, read %v", rest, read)
		}
		tool, isErr, text := call(t, cs, "approk_cancel_decision", map[string]any{"decision_id": viaMCP})
		read = nil
		bot.do("GET", "/api/v1/decisions/"+viaMCP, nil, &read)
		if isErr || tool["state"] != "cancelled" || !reflect.DeepEqual(tool, read) {
			t.Errorf("MCP = %s, read %v", text, read)
		}
	}

	// The filter, over REST and MCP and for a user.
	for state, want := range map[string]int{"cancelled": 2, "open": 1, "answered": 0, "": 3} {
		var list struct{ Decisions []map[string]any }
		for name, c := range map[string]*caller{"client": bot, "user": alice} {
			if st := c.do("GET", "/api/v1/decisions?state="+state, nil, &list); st != 200 || len(list.Decisions) != want {
				t.Errorf("%s, state %q: %d, %d decisions, want %d", name, state, st, len(list.Decisions), want)
			}
		}
		if state == "" {
			continue
		}
		if out, _, text := call(t, cs, "approk_list_decisions", map[string]any{"state": state}); len(out["decisions"].([]any)) != want {
			t.Errorf("MCP, state %q: %s, want %d", state, text, want)
		}
	}

	// The inbox, the counter and Next are without them; the page says why.
	_, inbox := alice.page("/")
	contains(t, inbox, "Kept question", `Decisions <span class="count">1<`)
	lacks(t, inbox, "Settled question", "Other question")
	st, page := alice.page("/decisions/" + viaREST)
	if st != 200 {
		t.Fatal(st)
	}
	contains(t, page, "Withdrawn by bot. No answer needed.", `<span class="state cancelled">cancelled</span>`, "The background.")
	lacks(t, page, "answer-form", "Your answer")
	if id, _, ok := nextOf(page); !ok || id != kept {
		t.Errorf("next = %q %v, want %s", id, ok, kept)
	}
	if _, _, ok := nextOf(func() string { _, p := alice.page("/decisions/" + kept); return p }()); ok {
		t.Error("the only open decision has a next one")
	}
	_, list := alice.page("/decisions")
	if k, s := strings.Index(list, "Kept question"), strings.Index(list, "Settled question"); k < 0 || s < k {
		t.Errorf("list: open %d, withdrawn %d; want the withdrawn one among the done", k, s)
	}
}

// A person who still has the page of a withdrawn decision open is told so,
// whatever was sent.
func TestDecisionCancelStalePage(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	id := webDecision(t, bot, multipleOf(1, 2))
	if st := bot.do("POST", "/api/v1/decisions/"+id+"/cancel", nil, nil); st != 200 {
		t.Fatal(st)
	}
	for _, keys := range [][]string{{"a"}, nil, {"zzz"}} {
		st, body, _ := postDecision(t, alice, id, url.Values{"key": keys, "comment": {"lost"}})
		if st != http.StatusConflict {
			t.Errorf("%q: %d, want 409", keys, st)
		}
		contains(t, body, "Withdrawn. Your answer was not recorded.", "Withdrawn by bot. No answer needed.")
		lacks(t, body, "answer-form", "lost")
	}
	if st := en.session("alice").do("POST", "/api/v1/decisions/"+id+"/answer", map[string]any{"key": "a"}, nil); st != 409 {
		t.Errorf("the API: %d, want 409", st)
	}
	if d := storedDecision(t, en, id); d.State != store.DecisionCancelled || d.AnswerKey != "" {
		t.Errorf("stored: %+v", d)
	}
}

// The limit of the hour is the same 429 over REST and MCP.
func TestDecisionCancelDoesNotReopenTheHour(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.cfg.Decisions.MaxPerClientPerHour = 2
	tok := en.client("bot", store.Permissions{AskDecision: true})
	bot := en.bearer(tok)
	for range 2 {
		bot.do("POST", "/api/v1/decisions/"+webDecision(t, bot, nil)+"/cancel", nil, nil)
	}
	var e map[string]any
	if st := bot.do("POST", "/api/v1/decisions", decisionBody(nil), &e); st != 429 || e["code"] != "rate_limited" {
		t.Errorf("one over the limit of the hour: %d %v", st, e)
	}
	if msg := callErr(t, en.mcp(tok), "approk_ask_decision", decisionBody(nil)); !strings.Contains(msg, "too many decisions in the last hour (2)") {
		t.Errorf("over MCP: %q", msg)
	}
}
