package server

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// undoEnv is newEnv where an answer can be taken back for the time window.
func undoEnv(t *testing.T, window time.Duration) *env {
	t.Helper()
	var opts envOptions
	opts.configure = func(c *config.Config) { c.Decisions.UndoWindow = new(config.Duration(window)) }
	return newEnvWith(t, opts)
}

// While an answer can be taken back every client sees an open decision, over
// REST and MCP, alone and in lists, also with read_all_decisions; a user sees
// the answer and until when.
func TestDecisionUndoWhoSeesTheAnswer(t *testing.T) {
	t.Parallel()
	en := undoEnv(t, time.Minute)
	owner := en.client("bot", store.Permissions{AskDecision: true})
	reader := en.client("reader", store.Permissions{ReadAllDecisions: true})
	alice := en.session("alice")
	id := webDecision(t, en.bearer(owner), nil)
	path := "/api/v1/decisions/" + id
	var answered map[string]any
	if st := alice.do("POST", path+"/answer", map[string]any{"key": "b", "comment": "typo"}, &answered); st != 200 || answered["state"] != "answered" || answered["undo_until"] == nil {
		t.Fatalf("answer: %d %v", st, answered)
	}
	for name, tok := range map[string]string{"owner": owner, "reader": reader} {
		c, cs := en.bearer(tok), en.mcp(tok)
		for i, d := range newestDecision(t, c, cs, id) {
			if d["state"] != "open" || d["answer"] != nil || d["undo_until"] != nil {
				t.Errorf("%s, way %d: %v", name, i, d)
			}
		}
		for state, want := range map[string]int{"open": 1, "answered": 0, "expired": 0, "": 1} {
			for _, more := range []string{"", "&limit=5"} {
				var l struct{ Decisions []map[string]any }
				if st := c.do("GET", "/api/v1/decisions?state="+state+more, nil, &l); st != 200 || len(l.Decisions) != want {
					t.Errorf("%s, state %q%s: %d, %d decisions, want %d", name, state, more, st, len(l.Decisions), want)
				}
				for _, d := range l.Decisions {
					if d["state"] != "open" || d["answer"] != nil || d["undo_until"] != nil {
						t.Errorf("%s, state %q%s: %v", name, state, more, d)
					}
				}
			}
			if state == "" {
				continue
			}
			if out, _, text := call(t, cs, "approk_list_decisions", map[string]any{"state": state}); len(out["decisions"].([]any)) != want {
				t.Errorf("%s over MCP, state %q: %s", name, state, text)
			}
		}
	}
	for _, who := range []string{"alice", "admin", "victor"} {
		u := en.session(who)
		var d map[string]any
		u.do("GET", path, nil, &d)
		if a, _ := d["answer"].(map[string]any); d["state"] != "answered" || a["key"] != "b" || a["answered_by"] != "alice" || d["undo_until"] != answered["undo_until"] {
			t.Errorf("%s reads %v", who, d)
		}
		for state, want := range map[string]int{"open": 0, "answered": 1, "": 1} {
			for _, more := range []string{"", "&limit=5"} {
				var l struct{ Decisions []map[string]any }
				if st := u.do("GET", "/api/v1/decisions?state="+state+more, nil, &l); st != 200 || len(l.Decisions) != want || (want == 1 && l.Decisions[0]["undo_until"] == nil) {
					t.Errorf("%s, state %q%s: %d %v", who, state, more, st, l.Decisions)
				}
			}
		}
	}
}

// Once the answer is final the client reads it and undo_until is gone.
func TestDecisionUndoWindowOver(t *testing.T) {
	t.Parallel()
	en := undoEnv(t, 300*time.Millisecond)
	bot, alice := en.bearer(en.client("bot", store.Permissions{AskDecision: true})), en.session("alice")
	path := "/api/v1/decisions/" + webDecision(t, bot, nil)
	if st := alice.do("POST", path+"/answer", map[string]any{"key": "a"}, nil); st != 200 {
		t.Fatal(st)
	}
	var d map[string]any
	for end := time.Now().Add(5 * time.Second); d["state"] != "answered"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never answered: %v", d)
		}
		d = nil
		bot.do("GET", path, nil, &d)
	}
	d = nil
	if alice.do("GET", path, nil, &d); d["undo_until"] != nil {
		t.Errorf("a final answer has undo_until: %v", d)
	}
	var e map[string]any
	if st := alice.do("POST", path+"/undo", nil, &e); st != 409 || !strings.Contains(fmt.Sprint(e["error"]), "Too late. The answer has been sent.") {
		t.Errorf("late undo: %d %v", st, e)
	}
	st, page, _ := webLogin(t, en, "alice").undo(d["id"].(string))
	if st != http.StatusConflict {
		t.Errorf("late undo on the page: %d", st)
	}
	contains(t, page, "Too late. The answer has been sent.", "Answered: <strong>Variant A</strong>")
	lacks(t, page, "undo-bar")
}

// undo sends the form of the notice.
func (c *caller) undo(id string) (int, string, string) {
	st, loc, body := c.form("/decisions/"+id+"/undo", url.Values{})
	return st, body, loc
}

func TestDecisionUndoRefusedOverREST(t *testing.T) {
	t.Parallel()
	en := undoEnv(t, time.Minute)
	tok := en.client("bot", store.Permissions{AskDecision: true, ReadAllDecisions: true})
	bot, alice := en.bearer(tok), en.session("alice")
	id := webDecision(t, bot, nil)
	path := "/api/v1/decisions/" + id
	open := "/api/v1/decisions/" + webDecision(t, bot, nil)
	if st := alice.do("POST", path+"/answer", map[string]any{"key": "a"}, nil); st != 200 {
		t.Fatal(st)
	}
	for _, tt := range []struct {
		name string
		c    *caller
		path string
		want int
		text string
	}{
		{"a token", bot, path, 403, ""},
		{"a viewer", en.session("victor"), path, 403, ""},
		{"no CSRF token", withoutCSRF(alice), path, 403, ""},
		{"another person", en.session("admin"), path, 403, "only the person who answered"},
		{"unknown", alice, "/api/v1/decisions/nope", 404, ""},
		{"open", alice, open, 409, "There is no answer to undo."},
	} {
		var e map[string]any
		if st := tt.c.do("POST", tt.path+"/undo", nil, &e); st != tt.want || !strings.Contains(fmt.Sprint(e["error"]), tt.text) {
			t.Errorf("%s: %d %v, want %d %q", tt.name, st, e, tt.want, tt.text)
		}
	}
	web := webLogin(t, en, "alice")
	if st, _, _ := withoutCSRF(web).undo(id); st != 403 {
		t.Errorf("the page without CSRF token: %d", st)
	}
	if st, _, _ := webLogin(t, en, "admin").undo(id); st != 403 {
		t.Errorf("the page, another person: %d", st)
	}
	if st, _, _ := webLogin(t, en, "victor").undo(id); st != 403 {
		t.Errorf("the page, a viewer: %d", st)
	}
	st, page, _ := web.undo(strings.TrimPrefix(open, "/api/v1/decisions/"))
	if st != 409 {
		t.Errorf("the page, nothing to undo: %d", st)
	}
	contains(t, page, "There is no answer to undo.", "answer-form")
	// The client cannot withdraw it now, over REST and MCP.
	var e map[string]any
	if st := bot.do("POST", path+"/cancel", nil, &e); st != 409 || !strings.Contains(fmt.Sprint(e["error"]), "a person has just answered") {
		t.Errorf("cancel: %d %v", st, e)
	}
	if msg := callErr(t, en.mcp(tok), "approk_cancel_decision", map[string]any{"decision_id": id}); !strings.Contains(msg, "a person has just answered") {
		t.Errorf("cancel over MCP: %q", msg)
	}
	if st := en.session("admin").do("POST", path+"/answer", map[string]any{"key": "b"}, nil); st != 409 {
		t.Errorf("second answer: %d", st)
	}
	if d := storedDecision(t, en, id); !d.Provisional() || d.AnswerKey != "a" {
		t.Errorf("after the refusals: %+v", d)
	}
	var d map[string]any
	if st := alice.do("POST", path+"/undo", nil, &d); st != 200 || d["state"] != "open" || d["answer"] != nil || d["undo_until"] != nil || d["client"] != "bot" {
		t.Errorf("undo: %d %v", st, d)
	}
}

var undoRowRe = regexp.MustCompile(`(?s)<form method="post" action="/decisions/([^"/]+)/undo" class="undo-row" data-undo-ms="(\d+)">(.*?)</form>`)
var tagRe = regexp.MustCompile(`<[^>]*>`)

// undoNotice lists the rows of the notice: the decision, and the visible text.
func undoNotice(page string) (ids, texts []string) {
	for _, m := range undoRowRe.FindAllStringSubmatch(page, -1) {
		ids = append(ids, m[1])
		body := regexp.MustCompile(`(?s)<span class="sr-only">.*?</span>`).ReplaceAllString(m[3], "")
		texts = append(texts, strings.Join(strings.Fields(tagRe.ReplaceAllString(body, "")), " "))
	}
	return ids, texts
}

// The notice is on the three pages for the person who answered, the newest
// answer first, and for nobody else. The inbox and the counter go on.
func TestDecisionUndoNotice(t *testing.T) {
	t.Parallel()
	en := undoEnv(t, time.Minute)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	long := strings.Repeat("Long question ", 12)
	one := webDecision(t, bot, func(m map[string]any) { m["question"] = long })
	two := webDecision(t, bot, multipleOf(1, 3))
	three := webDecision(t, bot, withOther(nil))
	left := webDecision(t, bot, func(m map[string]any) { m["question"] = "Still open" })

	// With "go to the next open decision" the notice comes with the next page
	// and says more than the flash "Answered.", which is left out.
	st, loc, _ := alice.form("/decisions/"+one+"/answer", url.Values{"key": {"b"}, "auto_next": {"1"}})
	if st != 303 || !strings.HasPrefix(loc, "/decisions/"+two+"?") {
		t.Fatalf("answer: %d %q", st, loc)
	}
	_, page := alice.page(loc)
	ids, texts := undoNotice(page)
	if len(ids) != 1 || ids[0] != one || !strings.HasSuffix(texts[0], "Answered: Variant B. Sent in 60 s. Undo") || !strings.Contains(texts[0], "\u2026") || len(texts[0]) > 120 {
		t.Errorf("notice = %q %q", ids, texts)
	}
	lacks(t, page, `</span>Answered.</p>`)
	contains(t, page, `<body class="has-undo">`, `role="status"`, `Sent in 60 seconds.`)

	alice.form("/decisions/"+two+"/answer", url.Values{"key": {"a", "c"}})
	alice.form("/decisions/"+three+"/answer", url.Values{"other": {"1"}, "comment": {"my own secret text"}})
	for _, p := range []string{"/decisions/" + left, "/decisions", "/", "/decisions/" + one} {
		_, page := alice.page(p)
		ids, texts := undoNotice(page)
		if len(ids) != 3 || ids[0] != three || ids[1] != two || ids[2] != one {
			t.Fatalf("%s: rows %q, want the newest first", p, ids)
		}
		if !strings.Contains(texts[0], "Answered: None of these. Sent in") || !strings.Contains(texts[1], "Answered: Clean up, then test, Back up. Sent in") {
			t.Errorf("%s: %q", p, texts)
		}
		if strings.Contains(strings.Join(texts, ""), "secret") {
			t.Errorf("%s: the notice has the own answer", p)
		}
	}
	for _, p := range []string{"/runs", "/account"} {
		if _, page := alice.page(p); strings.Contains(page, "undo-bar") {
			t.Errorf("%s has the notice", p)
		}
	}
	if _, err := admin.CreateUser(t.Context(), en.st, "test", "carol", password, auth.RoleApprover); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"admin", "carol", "victor"} {
		u := webLogin(t, en, who)
		for _, p := range []string{"/decisions/" + one + "?undo=" + one, "/decisions", "/"} {
			if _, page := u.page(p); strings.Contains(page, "undo-bar") || strings.Contains(page, "has-undo") {
				t.Errorf("%s sees the notice on %s", who, p)
			}
		}
	}

	// Nobody has to answer them any more: inbox, counter, list and Next.
	_, inbox := alice.page("/")
	contains(t, inbox, "Still open", `Decisions <span class="count">1<`)
	lacks(t, inbox, `<strong class="item-title">Long question`)
	_, list := alice.page("/decisions")
	contains(t, list, `Decisions <span class="count">1<`)
	if n := strings.Count(list, `<span class="state answered quiet">`); n != 3 {
		t.Errorf("the list has %d answered decisions, want 3", n)
	}
	_, page = alice.page("/decisions/" + one)
	if id, _, _ := nextOf(page); id != left {
		t.Errorf("next = %q, want the one that is open", id)
	}
}

// The page after an undo is the form with the answer that was taken back.
func TestDecisionUndoPrefill(t *testing.T) {
	t.Parallel()
	en := undoEnv(t, time.Minute)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	undone := func(tweak func(map[string]any), v url.Values) string {
		t.Helper()
		id := webDecision(t, bot, tweak)
		if st, _, _ := alice.form("/decisions/"+id+"/answer", v); st != 303 {
			t.Fatalf("answer: %d", st)
		}
		st, page, _ := alice.undo(id)
		if st != 200 {
			t.Fatalf("undo: %d", st)
		}
		contains(t, page, `action="/decisions/`+id+`/answer"`, `<span class="state open">open</span>`)
		lacks(t, page, "/decisions/"+id+"/undo")
		if d := storedDecision(t, en, id); d.State != store.DecisionOpen || d.Provisional() {
			t.Errorf("stored: %+v", d)
		}
		// The new answer is recorded as any other.
		if st, _, _ := alice.form("/decisions/"+id+"/answer", url.Values{"key": {"b"}}); st != 303 {
			t.Errorf("new answer: %d", st)
		}
		if d := storedDecision(t, en, id); d.AnswerKey != "b" || d.AnswerNote != "" {
			t.Errorf("new answer: %+v", d)
		}
		return page
	}
	page := undone(nil, url.Values{"key": {"a"}, "comment": {"my <b> note"}})
	contains(t, page, "Undone. Nothing was sent. Your answer was: Variant A.", `value="my &lt;b&gt; note"`)
	lacks(t, page, " checked", "autofocus")

	page = undone(multipleOf(1, 3), url.Values{"key": {"a", "c"}, "comment": {"both"}})
	contains(t, page, "Undone. Nothing was sent.<", `value="both"`)
	if got := checkedKeys(page); len(got) != 2 {
		t.Errorf("ticked = %q, want a and c", got)
	}

	page = undone(withOther(nil), url.Values{"other": {"1"}, "comment": {"do it later"}})
	contains(t, page, "Undone. Nothing was sent.<", "\ndo it later</textarea>")
	lacks(t, page, "Your answer was")
}

// undoBrowserWindow is long enough to answer five decisions and to measure the
// page before the first row ends.
const undoBrowserWindow = 20 * time.Second

// TestDecisionUndoBrowser: the notice at the bottom at 390 px, with and
// without JavaScript: it covers no control at the end of the page, nothing
// moves when it ends, and Undo is large enough and never covered.
// Not parallel: drives a real browser, which needs the machine to itself.
func TestDecisionUndoBrowser(t *testing.T) {
	var opts envOptions
	opts.configure = func(c *config.Config) { c.Decisions.UndoWindow = new(config.Duration(undoBrowserWindow)) }
	uiBrowserOn(t, opts, browserActions(), "undo", func(en *env) []string {
		bot := en.bearer(en.client("browser-bot", store.Permissions{AskDecision: true}))
		paths := []string{"/decisions/" + webDecision(t, bot, func(m map[string]any) {
			multipleOf(1, 3)(m)
			m["question"], m["allow_other"] = "Which steps are left?", true
			m["context"] = strings.Repeat("A paragraph of the background.\n\n", 30)
		})}
		for i := range 13 {
			paths = append(paths, "/decisions/"+storeDecision(t, en, "browser-bot", func(d *store.Decision) {
				d.Question = fmt.Sprintf("Question %d: which of the two variants shall it be for the next release of the service?", i)
			}))
		}
		return paths
	})
}
