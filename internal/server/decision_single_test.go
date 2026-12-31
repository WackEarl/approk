package server

import (
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// TestDecisionSingleUnchanged: a client that knows nothing of the newer fields
// of a decision sends the same requests and reads the same fields, with the
// same types and values, over REST and MCP, and a person answers with one tap.
func TestDecisionSingleUnchanged(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{AskDecision: true})
	bot, cs, alice := en.bearer(tok), en.mcp(tok), webLogin(t, en, "alice")

	id := webDecision(t, bot, nil)
	read := func(id string) []map[string]any {
		t.Helper()
		var rest map[string]any
		if st := bot.do("GET", "/api/v1/decisions/"+id, nil, &rest); st != 200 {
			t.Fatalf("read: %d", st)
		}
		var list struct {
			Decisions []map[string]any `json:"decisions"`
		}
		if st := bot.do("GET", "/api/v1/decisions", nil, &list); st != 200 || len(list.Decisions) == 0 || list.Decisions[0]["id"] != id {
			t.Fatalf("list: %d %v", st, list)
		}
		one, isErr, text := call(t, cs, "approk_get_decision", map[string]any{"decision_id": id})
		if isErr {
			t.Fatal(text)
		}
		many, isErr, text := call(t, cs, "approk_list_decisions", map[string]any{"limit": 1})
		if isErr {
			t.Fatal(text)
		}
		first, _ := many["decisions"].([]any)
		if len(first) != 1 {
			t.Fatalf("MCP list: %s", text)
		}
		return []map[string]any{rest, list.Decisions[0], one, first[0].(map[string]any)}
	}
	wantOptions := []any{map[string]any{"key": "a", "label": "Variant A", "recommended": true}, map[string]any{"key": "b", "label": "Variant B"}}
	for i, d := range read(id) {
		if d["state"] != "open" || d["question"] != "Which variant?" || d["allow_comment"] != true || d["ticket_url"] != "" ||
			d["context_document_id"] != "" || !reflect.DeepEqual(d["options"], wantOptions) {
			t.Errorf("open, way %d: %v", i, d)
		}
		if _, ok := d["answer"]; ok {
			t.Errorf("open, way %d: has an answer", i)
		}
	}

	// The page: a one-line comment field above one button per option.
	_, body := alice.page("/decisions/" + id)
	contains(t, body, `<label>Comment (optional) <input name="comment" maxlength="2000" autocomplete="off"></label>`,
		"Write the comment first: the tap on an answer sends it.",
		`<button type="submit" name="key" value="a" class="choice primary recommended"><span class="choice-label">Variant A</span><span class="sr-only"> (recommended)</span></button>`,
		`<button type="submit" name="key" value="b" class="choice"><span class="choice-label">Variant B</span></button>`)
	lacks(t, body, "None of these", "<textarea", `name="other"`)
	if c, k := strings.Index(body, `name="comment"`), strings.Index(body, `name="key"`); c > k {
		t.Errorf("the comment field (%d) is below the first option (%d)", c, k)
	}

	// The answer with key, over the API and with the form of the page.
	var done map[string]any
	if st := alice.do("POST", "/api/v1/decisions/"+id+"/answer", map[string]any{"key": "b", "comment": "B please"}, &done); st != 200 {
		t.Fatalf("answer: %d %v", st, done)
	}
	if ans, _ := done["answer"].(map[string]any); ans["answered_by"] != "alice" {
		t.Errorf("the user does not see who answered: %v", done)
	}
	if ans, _ := done["answer"].(map[string]any); ans["other"] != nil {
		t.Errorf("an answer with a key has other: %v", done)
	}
	checkAnswer := func(id, key, label, comment string) {
		t.Helper()
		for i, d := range read(id) {
			ans, _ := d["answer"].(map[string]any)
			if _, ok := ans["other"]; ok {
				t.Errorf("answered, way %d: has other: %v", i, ans)
			}
			if at, _ := ans["answered_at"].(string); d["state"] != "answered" || ans["key"] != key || ans["label"] != label || ans["comment"] != comment || at == "" || ans["answered_by"] != nil {
				t.Errorf("answered, way %d: %v", i, d)
			}
		}
	}
	checkAnswer(id, "b", "Variant B", "B please")
	id = webDecision(t, bot, nil)
	if st, loc, _ := alice.form("/decisions/"+id+"/answer", url.Values{"key": {"a"}}); st != 303 || loc != "/decisions/"+id {
		t.Fatalf("answer on the page: %d %q", st, loc)
	}
	checkAnswer(id, "a", "Variant A", "")
	_, body = alice.page("/decisions/" + id)
	contains(t, body, `<p role="status" aria-live="polite" class="answer-text">Answered: <strong>Variant A</strong></p>`)

	// Refused, and the decision stays open.
	id = webDecision(t, bot, nil)
	for name, in := range map[string]map[string]any{"unknown": {"key": "zzz"}, "empty": {"key": ""}, "none": {}, "two in one": {"key": "a,b"}} {
		var e map[string]any
		if st := alice.do("POST", "/api/v1/decisions/"+id+"/answer", in, &e); st != 400 || e["code"] != "validation_failed" {
			t.Errorf("%s: %d %v", name, st, e)
		}
	}
	if d := storedDecision(t, en, id); d.State != store.DecisionOpen {
		t.Errorf("state after refused answers: %s", d.State)
	}
}
