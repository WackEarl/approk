package server

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// withOther turns allow_other on, after another change of the body if there is
// one.
func withOther(tweak func(map[string]any)) func(map[string]any) {
	return func(m map[string]any) {
		if tweak != nil {
			tweak(m)
		}
		m["allow_other"] = true
	}
}

func TestDecisionOtherReadAndAnswer(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{AskDecision: true})
	bot, cs, alice := en.bearer(tok), en.mcp(tok), en.session("alice")

	noComment := decisionBody(func(m map[string]any) { m["allow_other"], m["allow_comment"] = true, false })
	var e map[string]any
	if st := bot.do("POST", "/api/v1/decisions", noComment, &e); st != 400 || !strings.Contains(fmt.Sprint(e), "allow_other needs the comment field") {
		t.Errorf("without a comment field: %d %v", st, e)
	}
	if msg := callErr(t, cs, "approk_ask_decision", noComment); !strings.Contains(msg, "allow_other needs the comment field") {
		t.Errorf("without a comment field over MCP: %q", msg)
	}

	plain := webDecision(t, bot, nil)
	for i, d := range newestDecision(t, bot, cs, plain) {
		if d["allow_other"] != false {
			t.Errorf("without allow_other, way %d: %v", i, d)
		}
	}
	if st := alice.do("POST", "/api/v1/decisions/"+plain+"/answer", map[string]any{"other": true, "comment": "x"}, nil); st != 400 {
		t.Errorf("other without allow_other: %d", st)
	}

	for name, tweak := range map[string]func(map[string]any){"one": nil, "several": multipleOf(2, 3)} {
		out, isErr, text := call(t, cs, "approk_ask_decision", decisionBody(withOther(tweak)))
		if isErr {
			t.Fatal(text)
		}
		id := out["decision_id"].(string)
		for i, d := range newestDecision(t, bot, cs, id) {
			if d["allow_other"] != true || d["answer"] != nil {
				t.Errorf("%s: open, way %d: %v", name, i, d)
			}
		}
		path := "/api/v1/decisions/" + id + "/answer"
		for what, in := range map[string]map[string]any{
			"no text": {"other": true}, "blank text": {"other": true, "comment": " \n"}, "too long": {"other": true, "comment": strings.Repeat("x", engine.MaxCommentLength+1)},
			"with key": {"other": true, "key": "a", "comment": "x"}, "with keys": {"other": true, "keys": []string{"a", "b"}, "comment": "x"},
			"with an empty key": {"other": true, "key": "", "comment": "x"}, "with an empty list": {"other": true, "keys": []string{}, "comment": "x"},
			"other false": {"other": false, "comment": "x"},
		} {
			var e map[string]any
			if st := alice.do("POST", path, in, &e); st != 400 || e["code"] != "validation_failed" {
				t.Errorf("%s, %s: %d %v, want 400", name, what, st, e)
			}
		}
		if d := storedDecision(t, en, id); d.State != store.DecisionOpen {
			t.Fatalf("%s: state after refused answers: %s", name, d.State)
		}
		var done map[string]any
		if st := alice.do("POST", path, map[string]any{"other": true, "comment": "wait until Monday"}, &done); st != 200 {
			t.Fatalf("%s: %d %v", name, st, done)
		}
		for i, d := range append(newestDecision(t, bot, cs, id), done) {
			ans, _ := d["answer"].(map[string]any)
			if d["state"] != "answered" || ans["other"] != true || ans["comment"] != "wait until Monday" || ans["key"] != "" || ans["label"] != "" ||
				!reflect.DeepEqual(ans["keys"], []any{}) || !reflect.DeepEqual(ans["labels"], []any{}) {
				t.Errorf("%s: answered, way %d: %v", name, i, d)
			}
		}
	}

	// other: false is the same as not sent, and an option has no other.
	id := webDecision(t, bot, withOther(nil))
	if st := alice.do("POST", "/api/v1/decisions/"+id+"/answer", map[string]any{"other": false, "key": "a", "comment": "fine"}, nil); st != 200 {
		t.Fatalf("other false with a key: %d", st)
	}
	for i, d := range newestDecision(t, bot, cs, id) {
		ans, _ := d["answer"].(map[string]any)
		if _, ok := ans["other"]; ok || ans["key"] != "a" || ans["comment"] != "fine" {
			t.Errorf("an option, way %d: %v", i, d)
		}
	}
}

const noneButton = `<button type="submit" name="other" value="1">None of these</button>`

func TestDecisionOtherPage(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")

	// Without a comment field and without allow_other there is no text field.
	silent := webDecision(t, bot, func(m map[string]any) { m["allow_comment"] = false })
	_, body := alice.page("/decisions/" + silent)
	lacks(t, body, `name="comment"`, "None of these", "Write the comment first")

	// One text field, above the options, and the button below them.
	single, multi := webDecision(t, bot, withOther(nil)), webDecision(t, bot, withOther(multipleOf(2, 3)))
	_, body = alice.page("/decisions/" + single)
	inOrder(t, body, "Your answer</h2>", "Comment (required for None of these)", `<textarea name="comment" maxlength="2000"`, `name="key" value="a"`, `name="key" value="b"`, noneButton)
	lacks(t, body, " required>", ` required `, "autofocus", `role="alert"`, "Comment (optional)")
	_, body = alice.page("/decisions/" + multi)
	inOrder(t, body, `<textarea name="comment"`, "Choose at least 2", `value="c"`, `value="a"`, `value="b"`, "Send answer</button>", noneButton)
	if n := strings.Count(body, `name="comment"`); n != 1 {
		t.Errorf("%d text fields, want 1", n)
	}

	// A tap on an option sends the text as its comment.
	if st, _, _ := alice.form("/decisions/"+single+"/answer", url.Values{"key": {"b"}, "comment": {"but later"}}); st != 303 {
		t.Fatal(st)
	}
	if d := storedDecision(t, en, single); d.AnswerKey != "b" || d.AnswerNote != "but later" {
		t.Errorf("stored: %+v", d)
	}
	_, body = alice.page("/decisions/" + single)
	contains(t, body, "<dt>Comment</dt>")
	lacks(t, body, "None of these", "Own answer")

	// The answer in own words is shown as it was written, escaped.
	if st, loc, _ := alice.form("/decisions/"+multi+"/answer", url.Values{"other": {"1"}, "comment": {"first <script>alert(1)</script>\r\nsecond"}}); st != 303 || loc != "/decisions/"+multi {
		t.Fatalf("own answer: %d %q", st, loc)
	}
	_, body = alice.page("/decisions/" + multi)
	contains(t, body, `class="answer-text">Answered: <strong>None of these</strong></p>`,
		"<dt>Own answer</dt><dd class=\"comment-text\">first &lt;script&gt;alert(1)&lt;/script&gt;\nsecond</dd>")
	lacks(t, body, "<script>alert(1)", "<dt>Comment</dt>", `class="answers"`)
	_, list := alice.page("/decisions")
	contains(t, list, ` · Answer: <strong>None of these</strong>`)
}

// Wrong input comes back as the form with the text, the ticks and the checkbox
// as they were sent, and nothing is stored.
func TestDecisionOtherWrongInputKeepsTheForm(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	single, multi := webDecision(t, bot, withOther(nil)), webDecision(t, bot, withOther(multipleOf(1, 2)))
	long := strings.Repeat("x", engine.MaxCommentLength+1)
	atText := func(msg string) string {
		return `</textarea></label>` + "\n  " + `<p class="field-error" id="text-error" role="alert">` + msg + `</p>`
	}
	const missing, tooLong = "Write what should happen instead.", "Your answer is too long. Write at most 2000 characters."
	for _, tt := range []struct {
		name, id, comment string
		keys              []string
		want              []string
	}{
		{"one: no text", single, "", nil, []string{atText(missing), `aria-describedby="text-error" autofocus>`}},
		{"one: too long", single, long, nil, []string{atText(tooLong), ">\n" + long + "</textarea>", `aria-describedby="text-error" autofocus>`}},
		{"several: no text", multi, " ", nil, []string{atText(missing)}},
		{"several: too long", multi, long, nil, []string{atText(tooLong), long + "</textarea>"}},
		{"several: ticks", multi, "\n<script>alert(1)</script>", []string{"b", "c"}, []string{
			`id="choice-error" role="alert">Untick the options, or send them with your comment.</p>`,
			">\n\n&lt;script&gt;alert(1)&lt;/script&gt;</textarea>", `aria-describedby="choice-error" autofocus>`,
		}},
		{"several: ticks and no text", multi, "", []string{"c"}, []string{"Untick the options, or send them with your comment."}},
	} {
		st, body, cookies := postDecision(t, alice, tt.id, url.Values{"other": {"1"}, "comment": {tt.comment}, "key": tt.keys, "auto_next": {"1"}})
		if st != http.StatusBadRequest || len(cookies) != 0 {
			t.Errorf("%s: %d, cookies %q", tt.name, st, cookies)
		}
		contains(t, body, append(tt.want, `name="auto_next" value="1" checked>`)...)
		lacks(t, body, "<script>alert(1)")
		if a, f := strings.Count(body, `role="alert"`), strings.Count(body, " autofocus"); a != 1 || f != 1 {
			t.Errorf("%s: %d messages and %d fields with the focus, want one of each", tt.name, a, f)
		}
		if got := checkedKeys(body); len(got) != len(tt.keys) {
			t.Errorf("%s: ticked %q, want %q", tt.name, got, tt.keys)
		}
		if d := storedDecision(t, en, tt.id); d.State != store.DecisionOpen || d.AnswerNote != "" {
			t.Fatalf("%s: stored %+v", tt.name, d)
		}
	}
	// Made-up forms: other where it is not allowed.
	plain := webDecision(t, bot, nil)
	if st, _, _ := postDecision(t, alice, plain, url.Values{"other": {"1"}, "comment": {"x"}}); st != http.StatusBadRequest || storedDecision(t, en, plain).State != store.DecisionOpen {
		t.Errorf("other without allow_other: %d", st)
	}
}

// The tools say when to use allow_other and how to read the answer.
func TestDecisionOtherToolText(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tools := toolNames(t, en.mcp(en.client("bot", store.Permissions{AskDecision: true})))
	schema, _ := tools["approk_ask_decision"].InputSchema.(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	p, _ := props["allow_other"].(map[string]any)
	text, _ := p["description"].(string)
	contains(t, text, "default false", "Leave it off for yes or no", "other: true", "the text is in comment")
	contains(t, tools["approk_get_decision"].Description, "other: true")
}
