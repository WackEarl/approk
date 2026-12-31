package server

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// The web pages of decisions (internal/server/decisions_web.go).

// webDecision asks a decision as a client and returns its ID.
func webDecision(t *testing.T, bot *caller, tweak func(map[string]any)) string {
	t.Helper()
	var made decisionCreated
	if st := bot.do("POST", "/api/v1/decisions", decisionBody(tweak), &made); st != 201 {
		t.Fatalf("ask: %d", st)
	}
	return made.ID
}

// storeDecision writes a decision straight into the store, with values that
// the API would refuse (a ticket address with another scheme, a time that
// has passed).
func storeDecision(t *testing.T, en *env, clientName string, tweak func(*store.Decision)) string {
	t.Helper()
	cs, err := en.st.Clients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d := &store.Decision{
		ID: ulid.New(), Question: "Stored?", AllowComment: true, ExpiresAt: time.Now().Add(time.Hour),
		Options: []store.DecisionOption{{Key: "a", Label: "A"}, {Key: "b", Label: "B"}},
	}
	for _, c := range cs {
		if c.Name == clientName {
			d.ClientID = c.ID
		}
	}
	if d.ClientID == "" {
		t.Fatalf("no client %q", clientName)
	}
	if tweak != nil {
		tweak(d)
	}
	if err := en.st.CreateDecision(t.Context(), d, 0, 0); err != nil {
		t.Fatal(err)
	}
	return d.ID
}

func storedDecision(t *testing.T, en *env, id string) *store.Decision {
	t.Helper()
	d, err := en.st.DecisionByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func contains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("the page lacks %q", w)
		}
	}
}

func lacks(t *testing.T, body string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(body, w) {
			t.Errorf("the page has %q", w)
		}
	}
}

func noFollow() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

var (
	decisionButtonRe = regexp.MustCompile(`(?s)<button type="submit" name="key" value="([^"]*)" class="([^"]*)">(.*?)</button>`)
	srOnlySpanRe     = regexp.MustCompile(`<span class="sr-only">[^<]*</span>`)
)

// decisionButtonsAreQuiet checks the answer buttons of an open decision: the
// recommended one is marked by its class (the highlight) and by screen reader
// text only, never by a visible word; the others carry no mark at all; the
// inert default button is out of sight even without a style sheet.
func decisionButtonsAreQuiet(t *testing.T, body string) {
	t.Helper()
	// (a) the old visible tag is gone.
	lacks(t, body, "choice-tag", "Recommended")
	buttons := decisionButtonRe.FindAllStringSubmatch(body, -1)
	if len(buttons) == 0 {
		t.Fatal("no answer button on the page")
	}
	for _, b := range buttons {
		key, class, inner := b[1], b[2], b[3]
		if strings.Contains(class, "recommended") {
			// (b) the screen reader text is there, and nothing else says "recommended" outside sr-only.
			if n := strings.Count(inner, `<span class="sr-only"> (recommended)</span>`); n != 1 {
				t.Errorf("button %s: %d screen reader marks, want 1: %s", key, n, inner)
			}
			if visible := srOnlySpanRe.ReplaceAllString(inner, ""); strings.Contains(strings.ToLower(visible), "recommended") {
				t.Errorf("button %s shows the word recommended: %s", key, visible)
			}
		} else if strings.Contains(strings.ToLower(inner), "recommended") {
			// (c) a button without a recommendation says nothing about it.
			t.Errorf("button %s is not recommended but says so: %s", key, inner)
		}
	}
	// (d) the inert default button is not shown even when the style sheet lacks button[hidden].
	if !strings.Contains(body, `<button type="submit" class="sr-only" disabled hidden tabindex="-1" aria-hidden="true"></button>`) {
		t.Error("the inert default button has no sr-only class")
	}
}

// The page shows the question, the requester, every option as a button, the
// recommended one first and marked by its highlight and screen reader text
// (not by a visible word), and the comment field.
func TestDecisionWebPageShowsQuestionAndOptions(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	id := webDecision(t, bot, func(m map[string]any) {
		m["options"] = []map[string]any{{"key": "no", "label": "Variant B"}, {"key": "yes", "label": "Variant A", "recommended": true}, {"key": "mid", "label": "Variant C"}}
		m["ttl"] = "3h"
	})
	alice := webLogin(t, en, "alice")
	st, body := alice.page("/decisions/" + id)
	if st != 200 {
		t.Fatalf("page: %d", st)
	}
	contains(t, body, "<h1>Which variant?</h1>", "Requested by", "bot", `name="comment"`, `action="/decisions/`+id+`/answer"`,
		`name="csrf" value="`+alice.csrf+`"`)
	decisionButtonsAreQuiet(t, body)
	if !regexp.MustCompile(`in 2 h \d+ min`).MatchString(body) {
		t.Errorf("no deadline in hours: %s", body)
	}
	a, b, c := strings.Index(body, "Variant A"), strings.Index(body, "Variant B"), strings.Index(body, "Variant C")
	if a < 0 || b < 0 || c < 0 || a > b || b > c {
		t.Errorf("order of the options: A %d, B %d, C %d (recommended first, then as asked)", a, b, c)
	}
	if n := strings.Count(body, `<button type="submit" name="key"`); n != 3 {
		t.Errorf("%d answer buttons, want 3", n)
	}
	// No preselection and nothing happens on a GET.
	lacks(t, body, "checked", "selected")
	if d := storedDecision(t, en, id); d.State != store.DecisionOpen {
		t.Errorf("state after GET: %s", d.State)
	}

	// The list and the counter in the header.
	st, list := alice.page("/decisions")
	if st != 200 {
		t.Fatalf("list: %d", st)
	}
	contains(t, list, `href="/decisions/`+id+`"`, "Which variant?", `href="/decisions" aria-current="page">Decisions <span class="count">1<span class="sr-only"> open</span>`)

	if st, _ := alice.page("/decisions/nope"); st != 404 {
		t.Errorf("unknown decision: %d", st)
	}
	if st, loc, _ := (&caller{en: en, hc: noFollow()}).form("/decisions/"+id+"/answer", url.Values{"key": {"yes"}}); st != 303 || loc != "/login" {
		t.Errorf("signed out POST: %d %q", st, loc)
	}
}

func TestDecisionWebListIsEmptyAndOrdered(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	_, empty := alice.page("/decisions")
	contains(t, empty, "No open decisions")
	lacks(t, empty, "<table", `class="count">0`)

	done := webDecision(t, bot, func(m map[string]any) { m["question"] = "Done question" })
	if st, _, _ := alice.form("/decisions/"+done+"/answer", url.Values{"key": {"a"}}); st != 303 {
		t.Fatalf("answer: %d", st)
	}
	first := webDecision(t, bot, func(m map[string]any) { m["question"] = "First open" })
	second := webDecision(t, bot, func(m map[string]any) { m["question"] = "Second open" })
	_, list := alice.page("/decisions")
	contains(t, list, `<span class="state answered quiet">answered</span>`, `<h2 class="day">Open</h2>`)
	lacks(t, list, "No open decisions")
	i1, i2, i3 := strings.Index(list, first), strings.Index(list, second), strings.Index(list, done)
	if i1 < 0 || i2 < 0 || i3 < 0 || i2 >= i1 || i1 >= i3 {
		t.Errorf("order: second open %d, first open %d, answered %d (open first, newest first)", i2, i1, i3)
	}
}

// Of the finished decisions the list shows the last 50.
func TestDecisionWebListShowsFiftyFinished(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.client("bot", store.Permissions{AskDecision: true})
	for i := range 55 {
		storeDecision(t, en, "bot", func(d *store.Decision) {
			d.Question = fmt.Sprintf("Old %02d", i)
			d.ExpiresAt = time.Now().Add(-time.Hour)
		})
	}
	_, list := webLogin(t, en, "alice").page("/decisions")
	if n := strings.Count(list, `href="/decisions/`); n != 50 {
		t.Errorf("%d rows, want 50", n)
	}
	contains(t, list, `<span class="state expired">expired</span>`, "No open decisions")
}

// One tap answers: the key and the comment are recorded, the page then shows
// the answer without buttons. The second answer shows "Already answered" and
// changes nothing.
func TestDecisionWebAnswerOnceAndSecondShowsNote(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	id := webDecision(t, bot, nil)
	alice := webLogin(t, en, "alice")
	path := "/decisions/" + id

	st, loc, _ := alice.form(path+"/answer", url.Values{"key": {"b"}, "comment": {"B, because <i>cheap</i>"}})
	if st != 303 || loc != path {
		t.Fatalf("answer: %d %q", st, loc)
	}
	d := storedDecision(t, en, id)
	if d.State != store.DecisionAnswered || d.AnswerKey != "b" || d.AnswerNote != "B, because <i>cheap</i>" || d.AnsweredBy != "alice" {
		t.Fatalf("stored: %+v", d)
	}
	_, body := alice.page(path)
	contains(t, body, `role="status" aria-live="polite"`, "Answered: <strong>Variant B</strong>", "alice", `B, because &lt;i&gt;cheap&lt;/i&gt;`, `<span class="state answered">answered</span>`)
	lacks(t, body, `<button type="submit" name="key"`, `<i>cheap</i>`)

	// The asking client reads the same answer.
	var got decisionRead
	if st := bot.do("GET", "/api/v1"+path, nil, &got); st != 200 || got.State != "answered" || got.Answer == nil || got.Answer.Key != "b" || got.Answer.Comment != "B, because <i>cheap</i>" {
		t.Fatalf("client read: %d %+v", st, got)
	}

	st, _, again := alice.form(path+"/answer", url.Values{"key": {"a"}, "comment": {"changed my mind"}})
	if st != http.StatusConflict {
		t.Fatalf("second answer: %d", st)
	}
	contains(t, again, "Already answered", "Answered: <strong>Variant B</strong>")
	lacks(t, again, `<button type="submit" name="key"`, "changed my mind")
	if d := storedDecision(t, en, id); d.AnswerKey != "b" || d.AnswerNote != "B, because <i>cheap</i>" {
		t.Errorf("the second answer changed the first: %+v", d)
	}
}

func TestDecisionWebPostNeedsCSRF(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	id := webDecision(t, bot, nil)
	alice := webLogin(t, en, "alice")
	for name, v := range map[string]url.Values{"no token": {"key": {"a"}, "csrf": {""}}, "wrong token": {"key": {"a"}, "csrf": {"0000"}}} {
		st, _, body := alice.form("/decisions/"+id+"/answer", v)
		if st != 403 {
			t.Errorf("%s: %d", name, st)
		}
		contains(t, body, "the form expired")
	}
	if d := storedDecision(t, en, id); d.State != store.DecisionOpen {
		t.Errorf("answered without CSRF: %+v", d)
	}
}

// A viewer reads the page without buttons and cannot answer; a client token
// is no session and gets the sign-in page.
func TestDecisionWebRoles(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{AskDecision: true})
	bot := en.bearer(tok)
	id := webDecision(t, bot, nil)
	path := "/decisions/" + id

	victor := webLogin(t, en, "victor")
	st, body := victor.page(path)
	if st != 200 {
		t.Fatalf("viewer page: %d", st)
	}
	contains(t, body, "Which variant?", "Variant A", "Only an approver can answer")
	lacks(t, body, `<button type="submit" name="key"`, `name="comment"`)
	if st, _, _ := victor.form(path+"/answer", url.Values{"key": {"a"}}); st != 403 {
		t.Errorf("viewer POST: %d", st)
	}

	apiClient := &caller{en: en, token: tok, hc: noFollow()}
	if st, loc, _ := apiClient.form(path+"/answer", url.Values{"key": {"a"}}); st != 303 || loc != "/login" {
		t.Errorf("client token POST: %d %q (no session: sign-in page)", st, loc)
	}
	if d := storedDecision(t, en, id); d.State != store.DecisionOpen {
		t.Errorf("answered by a viewer or a token: %+v", d)
	}
}

func TestDecisionWebExpiredHasNoButtons(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.client("bot", store.Permissions{AskDecision: true})
	id := storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	alice := webLogin(t, en, "alice")
	_, body := alice.page("/decisions/" + id)
	contains(t, body, "Expired", `<span class="state expired">expired</span>`)
	lacks(t, body, `<button type="submit" name="key"`, `name="comment"`)
	st, _, again := alice.form("/decisions/"+id+"/answer", url.Values{"key": {"a"}})
	if st != http.StatusConflict {
		t.Fatalf("POST after the deadline: %d", st)
	}
	contains(t, again, "Expired. Your answer was not recorded.")
	if d := storedDecision(t, en, id); d.State == store.DecisionAnswered {
		t.Errorf("answered after the deadline: %+v", d)
	}
}

// Question, labels, comment and the requester are text, never markup.
func TestDecisionWebEscapesEverything(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	id := webDecision(t, bot, func(m map[string]any) {
		m["question"] = "<script>alert(1)</script>"
		m["options"] = []map[string]any{{"key": "a", "label": "<b>Bold</b>", "recommended": true}, {"key": "b", "label": `"><img src=x onerror=alert(2)>`}}
	})
	alice := webLogin(t, en, "alice")
	check := func(where, body string) {
		t.Helper()
		lacks(t, body, "<script>alert(1)", "<b>Bold</b>", "<img src=x")
		contains(t, body, "&lt;script&gt;alert(1)&lt;/script&gt;")
		if t.Failed() {
			t.Fatalf("%s is not escaped", where)
		}
	}
	_, body := alice.page("/decisions/" + id)
	contains(t, body, "&lt;b&gt;Bold&lt;/b&gt;")
	check("the page", body)
	_, list := alice.page("/decisions")
	check("the list", list)
	if st, _, _ := alice.form("/decisions/"+id+"/answer", url.Values{"key": {"a"}, "comment": {"<script>alert(3)</script>"}}); st != 303 {
		t.Fatalf("answer: %d", st)
	}
	_, body = alice.page("/decisions/" + id)
	check("the answered page", body)
	lacks(t, body, "<script>alert(3)")
	contains(t, body, "&lt;script&gt;alert(3)&lt;/script&gt;")
}

// The ticket is a link only for an https address, whatever the database holds;
// anything else is text.
func TestDecisionWebTicketLink(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.client("bot", store.Permissions{AskDecision: true})
	alice := webLogin(t, en, "alice")
	page := func(ticket string) string {
		t.Helper()
		id := storeDecision(t, en, "bot", func(d *store.Decision) { d.TicketURL = ticket })
		st, body := alice.page("/decisions/" + id)
		if st != 200 {
			t.Fatalf("%q: %d", ticket, st)
		}
		return body
	}
	good := page("https://vikunja.example/tasks/543")
	contains(t, good, `<dt>Ticket</dt><dd><a href="https://vikunja.example/tasks/543" rel="noopener noreferrer">vikunja.example/tasks/543</a>`)
	lacks(t, good, `target=`, ">https://vikunja")
	long := page("https://vikunja.example/tasks/" + strings.Repeat("x", 120))
	if m := regexp.MustCompile(`rel="noopener noreferrer">([^<]*)</a>`).FindStringSubmatch(long); m == nil || len([]rune(m[1])) > 48 || !strings.HasSuffix(m[1], "…") {
		t.Errorf("the visible text of a long address: %q", m)
	}
	for _, bad := range []string{"http://vikunja.example/tasks/1", "javascript:alert(1)", "JAVASCRIPT:alert(1)", "HTTPS://vikunja.example/1", "https:///nohost", "data:text/html,<b>x</b>", " https://vikunja.example/1", "//vikunja.example/1", "https://user:pw@vikunja.example/tasks/1"} {
		body := page(bad)
		contains(t, body, "<dt>Ticket</dt><dd>"+html.EscapeString(bad)+"</dd>")
		lacks(t, body, `href="http`, `href="javascript`, `href="JAVASCRIPT`, `href="data`, `href="//`)
		if t.Failed() {
			t.Fatalf("ticket %q", bad)
		}
	}
	none := page("")
	lacks(t, none, "<dt>Ticket</dt>")
}

// The context document is shown as on the approval page, with its own
// sentence; the approval page keeps its sentence.
func TestDecisionWebShowsContextDocument(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true, ShareDocument: true, Actions: []string{"hello"}}))
	id := webDecision(t, bot, func(m map[string]any) { m["context"] = "## Why\n\nBecause of <b>reasons</b>." })
	alice := webLogin(t, en, "alice")
	_, body := alice.page("/decisions/" + id)
	contains(t, body, `<h2 id="attached-h" class="section">Document</h2>`, "Preview", "Why</h2>", "approk has not checked it. It is the context of the question")
	lacks(t, body, "not part of what you approve", "<b>reasons</b>")

	// A document that the retention removed.
	d := storedDecision(t, en, id)
	doc, err := en.st.DocumentByID(t.Context(), d.DocumentID)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.s.docs.Remove(t.Context(), doc); err != nil {
		t.Fatal(err)
	}
	st, gone := alice.page("/decisions/" + id)
	if st != 200 {
		t.Fatalf("page without its document: %d", st)
	}
	contains(t, gone, "is not available any more", "Which variant?")

	// The approval page does not change.
	approval := requestWithDocument(t, en)
	_, ap := alice.page("/approvals/" + approval)
	contains(t, ap, "approk has not checked it, and it is not part of what you approve: the code, the parameters and the hash below are.</p>")
}

func TestDecisionWebAdminCanGiveTheRight(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := webLogin(t, en, "admin")
	_, page := adm.page("/admin")
	contains(t, page, `<input type="checkbox" name="ask_decision" checked> ask_decision`)
	st, _, body := adm.form("/admin/clients", url.Values{"confirm_password": {password}, "name": {"asker"}, "ask_decision": {"on"}})
	if st != 200 {
		t.Fatalf("create client: %d", st)
	}
	contains(t, body, "Token for asker", `<li class="chip">ask_decision</li>`)
	cs, _ := en.st.Clients(t.Context())
	found := false
	for _, c := range cs {
		if c.Name == "asker" {
			found = c.Permissions.AskDecision
		}
	}
	if !found {
		t.Error("the client has no ask_decision right")
	}
	if st, _, _ := adm.form("/admin/clients", url.Values{"confirm_password": {password}, "name": {"plain"}}); st != 200 {
		t.Fatalf("create client without the right: %d", st)
	}
	cs, _ = en.st.Clients(t.Context())
	for _, c := range cs {
		if c.Name == "plain" && c.Permissions.AskDecision {
			t.Error("the right is on without the checkbox")
		}
	}
	if st, _, _ := webLogin(t, en, "alice").form("/admin/clients", url.Values{"confirm_password": {password}, "name": {"x"}, "ask_decision": {"on"}}); st != 403 {
		t.Errorf("approver creates a client: %d", st)
	}
}

// Enter in the comment field must not answer with the first option: the first
// button of the form is an inert default button (disabled, no name), so the
// implicit submission of the browser has nothing to press. ui.mjs proves it in
// a real browser; this test keeps the markup in place.
func TestDecisionWebFormStartsWithAnInertDefaultButton(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	id := webDecision(t, bot, func(m map[string]any) { m["allow_comment"] = true })
	alice := webLogin(t, en, "alice")
	_, body := alice.page("/decisions/" + id)
	form := strings.Index(body, `<form method="post" action="/decisions/`+id+`/answer"`)
	if form < 0 {
		t.Fatalf("no answer form: %s", body)
	}
	rest := body[form:]
	end := strings.Index(rest, "</form>")
	if end < 0 {
		t.Fatalf("form not closed: %s", rest)
	}
	rest = rest[:end]
	btn := regexp.MustCompile(`<button\b[^>]*>`).FindString(rest)
	if want := `<button type="submit" class="sr-only" disabled hidden tabindex="-1" aria-hidden="true">`; btn != want {
		t.Errorf("the first button of the form is %q, want %q", btn, want)
	}
	if strings.Contains(btn, "name=") {
		t.Errorf("the default button has a name and would send a key: %q", btn)
	}
	// It comes before the comment field and before every answer.
	first := strings.Index(rest, "<button")
	if c := strings.Index(rest, `name="comment"`); c < 0 || first > c {
		t.Errorf("the default button (%d) is not before the comment field (%d)", first, c)
	}
	if n := strings.Count(rest, "<button"); n != 4 {
		t.Errorf("%d buttons in the form, want 4 (two default buttons and two answers)", n)
	}
	// Enter on a checkbox skips the disabled button and presses the second one.
	btns := regexp.MustCompile(`<button\b[^>]*>`).FindAllString(rest, 2)
	if want := `<button type="submit" formmethod="dialog" class="sr-only" hidden tabindex="-1" aria-hidden="true">`; len(btns) != 2 || btns[1] != want {
		t.Errorf("the first buttons of the form are %q, want the second to be %q", btns, want)
	}
}

// A key that is no option and a comment on a decision without comments are
// refused with 400, and nothing is stored.
func TestDecisionWebRefusesBadKeyAndComment(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")

	id := webDecision(t, bot, nil)
	for _, key := range []string{"zzz", "", "A"} {
		if st, _, _ := alice.form("/decisions/"+id+"/answer", url.Values{"key": {key}}); st != http.StatusBadRequest {
			t.Errorf("key %q: %d, want 400", key, st)
		}
	}
	if d := storedDecision(t, en, id); d.State != store.DecisionOpen || d.AnswerKey != "" || d.AnswerNote != "" {
		t.Errorf("a bad key was stored: %+v", d)
	}

	no := webDecision(t, bot, func(m map[string]any) { m["allow_comment"] = false })
	st, _, body := alice.form("/decisions/"+no+"/answer", url.Values{"key": {"a"}, "comment": {"hello"}})
	if st != http.StatusBadRequest {
		t.Errorf("comment without allow_comment: %d, want 400 (%s)", st, body)
	}
	if d := storedDecision(t, en, no); d.State != store.DecisionOpen || d.AnswerKey != "" || d.AnswerNote != "" {
		t.Errorf("a comment was stored although allow_comment is false: %+v", d)
	}
	// The same decision still takes an answer without a comment.
	if st, _, _ := alice.form("/decisions/"+no+"/answer", url.Values{"key": {"a"}}); st != http.StatusSeeOther {
		t.Errorf("answer without a comment: %d", st)
	}
}

// The counter in the header counts the open decisions only: an answered and an
// expired one do not count, and with none open there is no counter at all.
func TestDecisionWebHeaderCountsOpenOnly(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	count := func() string {
		t.Helper()
		st, body := alice.page("/decisions")
		if st != 200 {
			t.Fatalf("list: %d", st)
		}
		if m := regexp.MustCompile(`Decisions <span class="count">(\d+)<span class="sr-only"> open</span>`).FindStringSubmatch(body); m != nil {
			return m[1]
		}
		if strings.Contains(body, `class="count"`) {
			t.Errorf("a counter that is not the open decisions: %s", body)
		}
		return ""
	}
	if c := count(); c != "" {
		t.Errorf("no decision, counter %q", c)
	}
	first := webDecision(t, bot, nil)
	second := webDecision(t, bot, nil)
	storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	if c := count(); c != "2" {
		t.Errorf("two open and one expired: counter %q, want 2", c)
	}
	if st, _, _ := alice.form("/decisions/"+first+"/answer", url.Values{"key": {"a"}}); st != http.StatusSeeOther {
		t.Fatalf("answer: %d", st)
	}
	if c := count(); c != "1" {
		t.Errorf("one answered, one open, one expired: counter %q, want 1", c)
	}
	if st, _, _ := alice.form("/decisions/"+second+"/answer", url.Values{"key": {"a"}}); st != http.StatusSeeOther {
		t.Fatalf("answer: %d", st)
	}
	if c := count(); c != "" {
		t.Errorf("nothing open: counter %q, want none", c)
	}
}
