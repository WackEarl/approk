package server

import (
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/store"
)

// multipleOf changes a decision to one with the options a, b and c, of which
// several can be picked; c is recommended.
func multipleOf(lo, hi int) func(map[string]any) {
	return func(m map[string]any) {
		m["options"] = []map[string]any{{"key": "a", "label": "Clean up, then test"}, {"key": "b", "label": "Update"}, {"key": "c", "label": "Back up", "recommended": true}}
		m["multiple"], m["min_choices"], m["max_choices"] = true, lo, hi
	}
}

func TestDecisionMultipleAskRules(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{AskDecision: true})
	bot, cs := en.bearer(tok), en.mcp(tok)
	set := func(kv ...any) map[string]any {
		return decisionBody(func(m map[string]any) {
			for i := 0; i < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
		})
	}
	for name, body := range map[string]map[string]any{
		"min 0":                set("multiple", true, "min_choices", 0),
		"max 0":                set("multiple", true, "max_choices", 0),
		"max over the options": set("multiple", true, "max_choices", 3),
		"min over max":         set("multiple", true, "min_choices", 2, "max_choices", 1),
		"min alone":            set("min_choices", 1),
		"max alone":            set("max_choices", 1),
		"zero alone":           set("min_choices", 0),
		"with multiple false":  set("multiple", false, "max_choices", 2),
	} {
		var e map[string]any
		if st := bot.do("POST", "/api/v1/decisions", body, &e); st != 400 || e["code"] != "validation_failed" {
			t.Errorf("%s: %d %v, want 400", name, st, e)
		}
		if msg := callErr(t, cs, "approk_ask_decision", body); msg == "" {
			t.Errorf("%s: accepted over MCP", name)
		}
	}
	if ds, _ := en.st.Decisions(t.Context(), "", "", 10); len(ds) != 0 {
		t.Errorf("%d decisions were made from bad input", len(ds))
	}
}

// newestDecision reads the newest decision in the four ways a client has: one
// and as a list, over REST and MCP.
func newestDecision(t *testing.T, bot *caller, cs *mcp.ClientSession, id string) []map[string]any {
	t.Helper()
	var rest map[string]any
	var list struct {
		Decisions []map[string]any `json:"decisions"`
	}
	bot.do("GET", "/api/v1/decisions/"+id, nil, &rest)
	bot.do("GET", "/api/v1/decisions?limit=1", nil, &list)
	one, _, _ := call(t, cs, "approk_get_decision", map[string]any{"decision_id": id})
	many, _, text := call(t, cs, "approk_list_decisions", map[string]any{"limit": 1})
	ds, _ := many["decisions"].([]any)
	if len(list.Decisions) != 1 || len(ds) != 1 {
		t.Fatalf("lists: %v, %s", list, text)
	}
	return []map[string]any{rest, list.Decisions[0], one, ds[0].(map[string]any)}
}

// The four ways to read a decision and the answer of the POST have the same
// fields.
func TestDecisionMultipleReadAndAnswer(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{AskDecision: true})
	bot, cs, alice := en.bearer(tok), en.mcp(tok), en.session("alice")
	body := decisionBody(multipleOf(1, 2))
	out, isErr, text := call(t, cs, "approk_ask_decision", body)
	if isErr {
		t.Fatal(text)
	}
	id := out["decision_id"].(string)
	readAll := func(id string) []map[string]any { t.Helper(); return newestDecision(t, bot, cs, id) }
	limits := func(d map[string]any, multiple bool, lo, hi float64) bool {
		return d["multiple"] == multiple && d["min_choices"] == lo && d["max_choices"] == hi
	}
	for i, d := range readAll(id) {
		if !limits(d, true, 1, 2) || d["state"] != "open" {
			t.Errorf("open, way %d: %v", i, d)
		}
	}

	path := "/api/v1/decisions/" + id + "/answer"
	for name, in := range map[string]map[string]any{
		"both": {"key": "a", "keys": []string{"a"}}, "both, key empty": {"key": "", "keys": []string{"a"}}, "both, keys empty": {"key": "a", "keys": []string{}},
		"no keys": {"keys": []string{}}, "nothing": {}, "too many": {"keys": []string{"a", "b", "c"}}, "twice": {"keys": []string{"a", "a"}},
		"unknown": {"keys": []string{"a", "x"}}, "joined": {"key": "a,b"},
	} {
		var e map[string]any
		if st := alice.do("POST", path, in, &e); st != 400 || e["code"] != "validation_failed" {
			t.Errorf("%s: %d %v, want 400", name, st, e)
		}
	}
	if d := storedDecision(t, en, id); d.State != store.DecisionOpen {
		t.Fatalf("state after refused answers: %s", d.State)
	}

	check := func(d map[string]any, key, label string, keys, labels []any) {
		t.Helper()
		ans, _ := d["answer"].(map[string]any)
		if d["state"] != "answered" || ans["key"] != key || ans["label"] != label || !reflect.DeepEqual(ans["keys"], keys) || !reflect.DeepEqual(ans["labels"], labels) {
			t.Errorf("answered: %v", d)
		}
	}
	var done map[string]any
	if st := alice.do("POST", path, map[string]any{"keys": []string{"c", "a"}, "comment": "ok"}, &done); st != 200 {
		t.Fatalf("answer: %d %v", st, done)
	}
	for _, d := range append(readAll(id), done) {
		check(d, "a,c", "Clean up, then test, Back up", []any{"a", "c"}, []any{"Clean up, then test", "Back up"})
	}
	// The API still checks the input before the state.
	if st := alice.do("POST", path, map[string]any{"keys": []string{"x"}}, nil); st != 400 {
		t.Errorf("wrong input on an answered decision: %d", st)
	}
	if st := alice.do("POST", path, map[string]any{"keys": []string{"a"}}, nil); st != 409 {
		t.Errorf("second answer: %d", st)
	}

	// key is a list of one, and one option has the same fields.
	single := webDecision(t, bot, nil)
	if st := alice.do("POST", "/api/v1/decisions/"+single+"/answer", map[string]any{"key": "a"}, nil); st != 200 {
		t.Fatalf("answer with key: %d", st)
	}
	for i, d := range readAll(single) {
		if !limits(d, false, 1, 1) {
			t.Errorf("single, way %d: %v", i, d)
		}
		check(d, "a", "Variant A", []any{"a"}, []any{"Variant A"})
	}
}

// The answers of the server have the form that api/openapi.yaml describes, and
// the description names the newer fields.
func TestOpenAPIDecisionAnswers(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	k := newContract(t, en)
	bot, alice := en.bearer(en.client("bot", store.Permissions{AskDecision: true})), en.session("alice")
	for _, tt := range []struct {
		tweak  func(map[string]any)
		answer map[string]any
	}{
		{nil, map[string]any{"key": "a"}},
		{multipleOf(1, 3), map[string]any{"keys": []string{"a", "b"}}},
		{func(m map[string]any) { m["allow_other"] = true }, map[string]any{"other": true, "comment": "neither"}},
	} {
		id := map[string]string{"id": field(t, asMap(t, k.do(bot, "askDecision", nil, "", decisionBody(tt.tweak), 201)), "decision_id")}
		k.do(bot, "getDecision", id, "", nil, 200)
		k.do(alice, "answerDecision", id, "", map[string]any{"keys": []string{}}, 400)
		k.do(alice, "answerDecision", id, "", tt.answer, 200)
		k.do(alice, "answerDecision", id, "", tt.answer, 409)
		k.do(bot, "getDecision", id, "", nil, 200)
	}
	id := map[string]string{"id": field(t, asMap(t, k.do(bot, "askDecision", nil, "", decisionBody(nil), 201)), "decision_id")}
	k.do(bot, "cancelDecision", id, "", nil, 200)
	k.do(bot, "getDecision", id, "", nil, 200)
	k.do(alice, "cancelDecision", id, "", nil, 403)
	k.do(bot, "cancelDecision", map[string]string{"id": "nope"}, "", nil, 404)
	k.do(bot, "listDecisions", nil, "", nil, 200)
	k.do(bot, "listDecisions", nil, "state=cancelled", nil, 200)

	undo := newContract(t, undoEnv(t, time.Minute))
	asker, person := undo.en.bearer(undo.en.client("asker", store.Permissions{AskDecision: true})), undo.en.session("alice")
	id = map[string]string{"id": field(t, asMap(t, undo.do(asker, "askDecision", nil, "", decisionBody(nil), 201)), "decision_id")}
	undo.do(person, "undoDecision", id, "", nil, 409)
	undo.do(person, "answerDecision", id, "", map[string]any{"key": "a"}, 200)
	undo.do(person, "getDecision", id, "", nil, 200)
	undo.do(person, "undoDecision", id, "", nil, 200)
	undo.do(asker, "undoDecision", id, "", nil, 403)

	schemas := loadSpec(t).Components.Schemas
	for name, fields := range map[string][]string{
		"DecisionInput": {"multiple", "min_choices", "max_choices", "allow_other"}, "Decision": {"multiple", "min_choices", "max_choices", "allow_other", "undo_until"}, "DecisionAnswer": {"keys", "labels", "other"},
	} {
		for _, f := range fields {
			if schemas[name].Value.Properties[f] == nil {
				t.Errorf("api/openapi.yaml: %s has no %s", name, f)
			}
		}
	}
}

var checkboxRe = regexp.MustCompile(`<input type="checkbox" name="key" value="([^"]*)"([^>]*)>`)

func TestDecisionMultiplePage(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice, victor := webLogin(t, en, "alice"), webLogin(t, en, "victor")
	id := webDecision(t, bot, multipleOf(1, 2))
	path := "/decisions/" + id

	_, body := alice.page(path)
	inOrder(t, body, "Your answer</h2>", `<button type="submit" class="sr-only" disabled hidden`, `name="comment"`, "Choose 1 to 2", `value="c"`, `value="a"`, `value="b"`, `name="auto_next"`, "Send answer</button>")
	lacks(t, body, "checked", `role="alert"`, "autofocus", "aria-invalid", "the tap on an answer sends it", `<button type="submit" name="key"`)
	contains(t, body, `<label class="choice recommended"><input type="checkbox" name="key" value="c"><span class="choice-label">Back up</span> <span class="chip">Recommended</span></label>`)
	if n := strings.Count(strings.ToLower(body), "recommended<"); n != 1 {
		t.Errorf("the page shows Recommended %d times, want once", n)
	}

	// Without the right to answer: the options and how many count.
	_, viewer := victor.page(path)
	contains(t, viewer, "Only an approver can answer.", "Choose 1 to 2")
	lacks(t, viewer, `name="key"`)

	if st, loc, _ := alice.form(path+"/answer", url.Values{"key": {"c", "a"}, "comment": {"both"}}); st != 303 || loc != path {
		t.Fatalf("answer: %d %q", st, loc)
	}
	if d := storedDecision(t, en, id); d.AnswerKey != "a,c" || d.AnswerNote != "both" {
		t.Errorf("stored: %+v", d)
	}
	_, body = alice.page(path)
	contains(t, body, `<ul class="answers"><li><strong>Clean up, then test</strong></li><li><strong>Back up</strong></li></ul>`)
	_, list := alice.page("/decisions")
	contains(t, list, ` · Answer: <strong>Clean up, then test, Back up</strong>`)
}

func TestDecisionMultipleHint(t *testing.T) {
	t.Parallel()
	options := make([]store.DecisionOption, 4)
	for _, tt := range []struct {
		lo, hi int
		want   string
	}{{1, 4, "Choose one or more"}, {2, 4, "Choose at least 2"}, {2, 2, "Choose exactly 2"}, {4, 4, "Choose exactly 4"}, {1, 1, "Choose exactly 1"}, {1, 3, "Choose 1 to 3"}, {2, 3, "Choose 2 to 3"}} {
		if got := choiceHint(&store.Decision{Options: options, MinChoices: tt.lo, MaxChoices: tt.hi}); got != tt.want {
			t.Errorf("%d to %d of 4: %q, want %q", tt.lo, tt.hi, got, tt.want)
		}
	}
}

// checkedKeys lists the ticked options of the form.
func checkedKeys(body string) (out []string) {
	for _, m := range checkboxRe.FindAllStringSubmatch(body, -1) {
		if strings.Contains(m[2], " checked") {
			out = append(out, m[1])
		}
	}
	return out
}

// postDecision sends a form and returns the status, the page and the cookies that the
// answer sets.
func postDecision(t *testing.T, c *caller, id string, v url.Values) (int, string, []string) {
	t.Helper()
	v.Set("csrf", c.csrf)
	resp := c.req("POST", "/decisions/"+id+"/answer", strings.NewReader(v.Encode()), "application/x-www-form-urlencoded")
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Values("Set-Cookie")
}

// Wrong input comes back as the form, filled in as it was sent, with the
// message at the options; nothing is stored and the cookie of the checkbox
// stays.
func TestDecisionMultipleWrongInputKeepsTheForm(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	id := webDecision(t, bot, multipleOf(1, 2))
	const comment = `keep "this" <script>alert(1)</script>`

	st, body, cookies := postDecision(t, alice, id, url.Values{"key": {"a", "b", "c"}, "comment": {comment}, "auto_next": {"1"}})
	if st != http.StatusBadRequest {
		t.Fatalf("too many: %d", st)
	}
	contains(t, body, "<h1>Which variant?</h1>", `<p class="field-error" id="choice-error" role="alert">Choose 1 to 2</p>`,
		`value="keep &#34;this&#34; &lt;script&gt;alert(1)&lt;/script&gt;"`, `name="auto_next" value="1" checked>`,
		`action="/decisions/`+id+`/answer"`)
	lacks(t, body, "<script>alert(1)")
	if got := checkedKeys(body); !reflect.DeepEqual(got, []string{"c", "a", "b"}) {
		t.Errorf("ticked: %q", got)
	}
	inOrder(t, body, `value="b"`, `id="choice-error"`, `name="auto_next"`)
	if n := strings.Count(body, `aria-invalid="true" aria-describedby="choice-error"`); n != 3 {
		t.Errorf("%d options are marked as wrong, want 3", n)
	}
	if n := strings.Count(body, " autofocus"); n != 1 {
		t.Errorf("%d fields want the focus, want 1", n)
	}
	if len(cookies) != 0 {
		t.Errorf("a refused answer sets cookies: %q", cookies)
	}

	// The checkbox is as it was sent, not as in the cookie.
	other := webDecision(t, bot, nil)
	if st, _, _ := alice.form("/decisions/"+other+"/answer", url.Values{"key": {"a"}, "auto_next": {"1"}}); st != 303 {
		t.Fatal(st)
	}
	_, body, _ = postDecision(t, alice, id, url.Values{"comment": {"x"}})
	lacks(t, body, " checked")
	if _, body := alice.page("/decisions/" + id); !strings.Contains(body, `name="auto_next" value="1" checked>`) {
		t.Error("the refused answer changed the remembered checkbox")
	}
	if d := storedDecision(t, en, id); d.State != store.DecisionOpen || d.AnswerNote != "" {
		t.Errorf("stored: %+v", d)
	}

	// The same with one option: only a made-up form gets there.
	single := webDecision(t, bot, nil)
	for _, keys := range [][]string{nil, {"zzz"}, {"a", "b"}} {
		st, body, _ := postDecision(t, alice, single, url.Values{"key": keys, "comment": {"kept"}})
		if st != http.StatusBadRequest {
			t.Errorf("%q: %d", keys, st)
		}
		contains(t, body, `role="alert">Choose one of the options</p>`, `value="kept"`, `aria-describedby="choice-error" autofocus>`)
	}
	silent := webDecision(t, bot, func(m map[string]any) { m["allow_comment"] = false })
	st, body, _ = postDecision(t, alice, silent, url.Values{"key": {"a"}, "comment": {"kept"}})
	if st != http.StatusBadRequest {
		t.Errorf("a comment that is not allowed: %d", st)
	}
	contains(t, body, "This decision takes no comment. Your answer was not recorded.")
}

// When the decision is not open any more, that is the message, whatever was
// sent.
func TestDecisionMultipleWrongInputOnClosedIsConflict(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	id := webDecision(t, bot, multipleOf(1, 2))
	if st, _, _ := alice.form("/decisions/"+id+"/answer", url.Values{"key": {"a"}}); st != 303 {
		t.Fatal(st)
	}
	expired := storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	for id, want := range map[string]string{id: "Already answered. Your answer was not recorded.", expired: "Expired. Your answer was not recorded."} {
		for _, keys := range [][]string{nil, {"zzz"}, {"b"}} {
			st, body, _ := postDecision(t, alice, id, url.Values{"key": keys, "comment": {"lost"}})
			if st != http.StatusConflict {
				t.Errorf("%q: %d, want 409", keys, st)
			}
			contains(t, body, want)
			lacks(t, body, `name="key"`, "field-error")
		}
	}
}

// The tools say when to use multiple.
func TestDecisionMultipleToolText(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tools := toolNames(t, en.mcp(en.client("bot", store.Permissions{AskDecision: true})))
	schema, _ := tools["approk_ask_decision"].InputSchema.(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	for name, want := range map[string]string{"multiple": "ask two questions", "min_choices": "only with multiple", "max_choices": "only with multiple", "options": "at most max_choices"} {
		p, _ := props[name].(map[string]any)
		if text, _ := p["description"].(string); !strings.Contains(text, want) {
			t.Errorf("%s: %q lacks %q", name, text, want)
		}
	}
	if text := tools["approk_get_decision"].Description; !strings.Contains(text, "keys and labels") {
		t.Errorf("approk_get_decision does not name the lists: %s", text)
	}
}
