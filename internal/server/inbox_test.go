package server

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// The inbox shows what waits for the user: approvals, open decisions and new
// documents, then the active runs (internal/server/templates/inbox.html).

var (
	inboxBadgeRe   = regexp.MustCompile(`class="inbox-badge" aria-label="Inbox: (\d+) waiting for you"`)
	inboxDecCardRe = regexp.MustCompile(`href="/decisions/([^"]+)"`)
	inboxDocCardRe = regexp.MustCompile(`href="/documents/([^"]+)"`)
	menuDecisionRe = regexp.MustCompile(`Decisions <span class="count">(\d+)<`)
	metaLeftRe     = regexp.MustCompile(`in \d+ (h \d+ )?min|in \d+ h`)
)

// inboxBadge is the number in the header of a page (0 when there is none).
func inboxBadge(t *testing.T, page string) string {
	t.Helper()
	if m := inboxBadgeRe.FindStringSubmatch(page); m != nil {
		return m[1]
	}
	return ""
}

// inboxSection is the part of the page from the h2 with the given text to the
// next h2 (empty when the section is not there).
func inboxSection(page, h2 string) string {
	i := strings.Index(page, "<h2>"+h2)
	if i < 0 {
		return ""
	}
	rest := page[i+4:]
	if j := strings.Index(rest, "<h2>"); j >= 0 {
		return page[i : i+4+j]
	}
	return page[i:]
}

func cardIDs(re *regexp.Regexp, section string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(section, -1) {
		out = append(out, m[1])
	}
	return out
}

// cardOf is the markup of the card (an a element) that links to href.
func cardOf(t *testing.T, page, href string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `href="`+href+`"`)
	if !ok {
		t.Fatalf("no card for %s", href)
	}
	card, _, _ := strings.Cut(rest, "</a>")
	return card
}

// adhocApproval makes a client ask for an ad-hoc run: one approval waits.
func adhocApproval(t *testing.T, en *env) {
	t.Helper()
	bot := en.bearer(en.client("runner", store.Permissions{SubmitAdhoc: true}))
	sub := map[string]any{"title": "probe", "parts": []any{map[string]any{
		"id": "echo", "title": "echo", "purpose": "p", "category": "safe", "executor": "local",
		"language": "bash", "code": "# --- echo ---\necho probe"}}}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
		t.Fatal(st, rr)
	}
}

func TestInboxShowsOpenDecision(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true, ShareDocument: true}))
	alice := webLogin(t, en, "alice")
	id := webDecision(t, bot, func(m map[string]any) { m["question"] = "Ship <it>?" })

	st, page := alice.page("/")
	if st != 200 {
		t.Fatal(st)
	}
	contains(t, page, `href="/decisions/`+id+`"`, `Ship &lt;it&gt;?`, `<span class="chip">decision</span>`, "<h1>Inbox</h1>", "<h2>Decisions")
	lacks(t, page, "Nothing waiting for you.", `<span class="chip">document</span>`)
	if !metaLeftRe.MatchString(page) {
		t.Errorf("the card shows no time left")
	}
	if n := inboxBadge(t, page); n != "1" {
		t.Errorf("header counter = %q, want 1", n)
	}
	card := cardOf(t, page, "/decisions/"+id)
	contains(t, card, `<span>bot</span><span>in `)
	lacks(t, card, id+`</`, "item-id") // no id line

	// With a document the card has the second chip.
	doc := shareDoc(t, bot, "# Context")
	with := webDecision(t, bot, func(m map[string]any) { m["question"] = "With context?"; m["document_id"] = doc })
	_, page = alice.page("/")
	c2 := cardOf(t, page, "/decisions/"+with)
	contains(t, c2, `<span class="chip">decision</span><span class="chip">document</span>`)
}

func TestInboxDecisionAnsweredOrExpiredDisappears(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	answered := webDecision(t, bot, nil)
	expired := storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })

	_, page := alice.page("/")
	contains(t, page, `href="/decisions/`+answered+`"`)
	lacks(t, page, `href="/decisions/`+expired+`"`)
	if st, _, _ := alice.form("/decisions/"+answered+"/answer", map[string][]string{"key": {"a"}}); st != 303 {
		t.Fatalf("answer: %d", st)
	}
	_, page = alice.page("/")
	lacks(t, page, `href="/decisions/`, "<h2>Decisions")
	contains(t, page, "Nothing waiting for you.")
	if n := inboxBadge(t, page); n != "" {
		t.Errorf("header counter = %q, want none", n)
	}
}

// The decisions come in the order they were submitted, whatever their
// deadlines are.
func TestInboxDecisionOrder(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	var ids []string
	for _, ttl := range []string{"24h", "5h", "1h"} { // the later the submission, the sooner the deadline
		ids = append(ids, webDecision(t, bot, func(m map[string]any) { m["ttl"] = ttl }))
	}
	_, page := alice.page("/")
	if got := cardIDs(inboxDecCardRe, inboxSection(page, "Decisions")); strings.Join(got, ",") != strings.Join(ids, ",") {
		t.Errorf("order = %v, want the order of submission %v", got, ids)
	}
	// The same order with the deadlines the other way round.
	en2 := newEnv(t)
	bot2 := en2.bearer(en2.client("bot", store.Permissions{AskDecision: true}))
	alice2 := webLogin(t, en2, "alice")
	var ids2 []string
	for _, ttl := range []string{"1h", "5h", "24h"} {
		ids2 = append(ids2, webDecision(t, bot2, func(m map[string]any) { m["ttl"] = ttl }))
	}
	_, page = alice2.page("/")
	if got := cardIDs(inboxDecCardRe, inboxSection(page, "Decisions")); strings.Join(got, ",") != strings.Join(ids2, ",") {
		t.Errorf("order = %v, want %v", got, ids2)
	}
}

// At the same time the smaller ID comes first (the order is a pure function).
func TestOrderDecisionsTieBreaksByID(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	ds := []*store.Decision{
		{ID: "c", CreatedAt: at.Add(time.Minute), ExpiresAt: at.Add(time.Hour)},
		{ID: "b", CreatedAt: at, ExpiresAt: at.Add(5 * time.Hour)},
		{ID: "a", CreatedAt: at, ExpiresAt: at.Add(10 * time.Hour)},
	}
	orderDecisions(ds)
	var got []string
	for _, d := range ds {
		got = append(got, d.ID)
	}
	if strings.Join(got, ",") != "a,b,c" {
		t.Errorf("order = %v, want a, b, c", got)
	}
}

func TestInboxCountsApprovalsAndDecisions(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true, ShareDocument: true}))
	alice := webLogin(t, en, "alice")
	adhocApproval(t, en)
	webDecision(t, bot, nil)
	webDecision(t, bot, nil)
	shareDoc(t, bot, "# New") // an unread document does not count

	_, page := alice.page("/")
	if n := inboxBadge(t, page); n != "3" {
		t.Errorf("header counter = %q, want 3 (one approval, two decisions)", n)
	}
	if m := menuDecisionRe.FindStringSubmatch(page); m == nil || m[1] != "2" {
		t.Errorf("menu badge of Decisions = %v, want 2", m)
	}
	contains(t, page, "<h2>Approvals", "<h2>Decisions", "<h2>New documents")
	contains(t, page, `<span class="count">3<span class="sr-only"> waiting for you</span></span>`)
}

func TestInboxEmptyState(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/")
	contains(t, page, "Nothing waiting for you.", "<h1>Inbox</h1>")
	lacks(t, page, "<h2>Approvals", "<h2>Decisions", "<h2>New documents", "<h2>Active runs", "Nothing to approve.")
	if n := inboxBadge(t, page); n != "" {
		t.Errorf("header counter = %q, want none", n)
	}
}

func TestInboxNewDocuments(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true, ShareDocument: true, SubmitAdhoc: true, Actions: []string{"*"}}))
	alice := webLogin(t, en, "alice")
	victor := webLogin(t, en, "victor")
	fresh := shareDoc(t, bot, "# Fresh")
	old := shareDoc(t, bot, "# Old")
	ctxDoc := shareDoc(t, bot, "# Context of a question")
	webDecision(t, bot, func(m map[string]any) { m["document_id"] = ctxDoc })

	// A document older than 7 days is not listed.
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE documents SET created_at = ? WHERE id = ?`, time.Now().Add(-8*24*time.Hour).UTC().Format("2006-01-02T15:04:05.000000000Z"), old); err != nil {
		t.Fatal(err)
	}

	_, page := alice.page("/")
	if got := cardIDs(inboxDocCardRe, inboxSection(page, "New documents")); strings.Join(got, ",") != fresh {
		t.Fatalf("new documents = %v, want only %s (not the old one, not the context of the decision)", got, fresh)
	}
	contains(t, inboxSection(page, "New documents"), `<span class="chip">markdown</span>`, `<span>bot</span><span>`, "Mark all as read", `action="/inbox/documents/seen"`)
	lacks(t, page, `href="/documents/`+ctxDoc+`"`)

	// Opening the page reads it, for this user only.
	if st, _ := alice.page("/documents/" + fresh); st != 200 {
		t.Fatal(st)
	}
	_, page = alice.page("/")
	lacks(t, page, "<h2>New documents", `href="/documents/`+fresh+`"`)
	_, page = victor.page("/")
	contains(t, page, `href="/documents/`+fresh+`"`)

	// The raw bytes are no reading.
	second := shareDoc(t, bot, "# Second")
	alice.page("/documents/" + second + "/raw")
	_, page = alice.page("/")
	contains(t, page, `href="/documents/`+second+`"`)

	// Mark all as read needs the token; with it the section is gone. A viewer may do it too.
	if st, _, _ := withoutCSRF(alice).form("/inbox/documents/seen", nil); st != 403 {
		t.Errorf("mark all without csrf: %d, want 403", st)
	}
	_, page = alice.page("/")
	contains(t, page, `href="/documents/`+second+`"`)
	if st, loc, _ := alice.form("/inbox/documents/seen", nil); st != 303 || loc != "/" {
		t.Fatalf("mark all: %d %q", st, loc)
	}
	_, page = alice.page("/")
	lacks(t, page, "<h2>New documents", "Mark all as read")
	_, page = victor.page("/")
	contains(t, page, `href="/documents/`+second+`"`)
	if st, loc, _ := victor.form("/inbox/documents/seen", nil); st != 303 || loc != "/" {
		t.Fatalf("viewer mark all: %d %q", st, loc)
	}
	_, page = victor.page("/")
	lacks(t, page, "<h2>New documents")

	var views int
	if err := db.QueryRow(`SELECT COUNT(*) FROM document_views WHERE document_id = ?`, old).Scan(&views); err != nil || views != 0 {
		t.Errorf("mark all recorded %d views of the document older than 7 days, %v; want none", views, err)
	}

	// A document attached to a run is not a card either.
	att := shareDoc(t, bot, "# Attachment")
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", map[string]any{"title": "probe", "document_id": att, "parts": []any{map[string]any{
		"id": "echo", "title": "echo", "purpose": "p", "category": "safe", "executor": "local",
		"language": "bash", "code": "# --- echo ---\necho probe"}}}, &rr); st != 201 {
		t.Fatal(st, rr)
	}
	_, page = alice.page("/")
	lacks(t, page, `href="/documents/`+att+`"`)
}

// The section of the new documents has its counter like the other sections,
// but documents do not count in the header. With only new documents the inbox
// does not say that nothing is waiting.
func TestInboxDocumentsCounterAndLimit(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	alice := webLogin(t, en, "alice")
	var ids []string
	for range inboxDocumentLimit + 1 {
		ids = append(ids, shareDoc(t, bot, "# Doc"))
	}
	_, page := alice.page("/")
	section := inboxSection(page, "New documents")
	got := cardIDs(inboxDocCardRe, section)
	if len(got) != 20 || got[0] != ids[20] || got[19] != ids[1] {
		t.Errorf("%d cards, want the newest 20 without the oldest of 21: %v", len(got), got)
	}
	contains(t, section, `<h2>New documents <span class="count">20<span class="sr-only"> unread</span></span></h2>`)
	lacks(t, page, "Nothing waiting for you.")
	if n := inboxBadge(t, page); n != "" {
		t.Errorf("header counter = %q, want none: documents do not count", n)
	}
}

// Invisible and direction-changing characters of a title are shown, not obeyed
// (values written straight into the store).
func TestInboxShowsHiddenControls(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.client("bot", store.Permissions{})
	alice := webLogin(t, en, "alice")
	dec := storeDecision(t, en, "bot", func(d *store.Decision) { d.Question = "Ship\u202egnp?" })
	if err := en.st.CreateDocument(t.Context(), &store.Document{ID: "hidden-doc", ClientID: "c", Title: "Re\u202eport", Format: "text"}); err != nil {
		t.Fatal(err)
	}
	_, page := alice.page("/")
	contains(t, cardOf(t, page, "/decisions/"+dec), "Ship&lt;U&#43;202E&gt;gnp?")
	contains(t, cardOf(t, page, "/documents/hidden-doc"), "Re&lt;U&#43;202E&gt;port")
	lacks(t, page, "\u202e")
}

// The API list of approvals stays a list of approvals.
func TestInboxApiUnchanged(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true, ShareDocument: true}))
	adhocApproval(t, en)
	webDecision(t, bot, nil)
	shareDoc(t, bot, "# New")
	alice := en.session("alice")
	var list map[string]any
	if st := alice.do("GET", "/api/v1/approvals", nil, &list); st != 200 {
		t.Fatal(st)
	}
	items, _ := list["approvals"].([]any)
	if len(items) != 1 {
		t.Fatalf("approvals = %v, want only the one approval", list)
	}
	for _, k := range []string{"decisions", "documents"} {
		if _, ok := list[k]; ok {
			t.Errorf("the list has a %q key", k)
		}
	}
	it, _ := items[0].(map[string]any)
	if it["type"] != "run" {
		t.Fatalf("item = %v, want a run approval", items[0])
	}

	// The reviews of a run are a badge of the page, not a field of the list.
	putReview(t, en, it["run_id"].(string), "second", store.ReviewFailed, "no", true)
	var after map[string]any
	if st := alice.do("GET", "/api/v1/approvals", nil, &after); st != 200 {
		t.Fatal(st)
	}
	if !reflect.DeepEqual(after, list) {
		t.Errorf("with a review the list is %v, want %v", after, list)
	}
}

// The card of a run approval says what its reviews say; no other card has the
// badge.
func TestInboxReviewBadge(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true, ShareDocument: true, SubmitAdhoc: true, SubmitAction: true}))
	alice := webLogin(t, en, "alice")
	type review struct {
		state string
		valid bool
	}
	for i, c := range []struct {
		name    string
		reviews []review
		badge   string
	}{
		{"plain", nil, ""},
		{"failed", []review{{store.ReviewFailed, true}}, `<span class="state failed">review: failed</span>`},
		{"requested", []review{{store.ReviewRequested, true}}, `<span class="state queued">review: no answer yet</span>`},
		{"invalid", []review{{store.ReviewFailed, false}}, `<span class="state stale">review: invalid</span>`},
		{"ok", []review{{store.ReviewOK, true}}, `<span class="state succeeded">review: ok</span>`},
		{"several", []review{{store.ReviewOK, true}, {store.ReviewRequested, true}}, `<span class="state queued">reviews: 1 of 2 answered</span>`},
	} {
		var rr runResponse
		run := deploy(i+1, c.name)
		run["title"] = "Run " + c.name
		if st := bot.do("POST", "/api/v1/runs", run, &rr); st != 201 {
			t.Fatalf("%s: %d", c.name, st)
		}
		for j, v := range c.reviews {
			putReview(t, en, rr.RunID, []string{"second", "third"}[j], v.state, "comment", v.valid)
		}
		_, page := alice.page("/")
		card := cardOf(t, page, "/approvals/"+approvalID(t, rr.ApprovalURL))
		if c.badge == "" {
			lacks(t, card, `class="state`, "review")
		} else {
			contains(t, card, c.badge+"</div>")
		}
	}

	sub := map[string]any{"id": "saved", "title": "Saved", "parts": []any{map[string]any{
		"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash",
		"code": "# --- a ---\necho saved", "test": map[string]any{"run": "true"}}}}
	var saved struct {
		ID string `json:"submission_id"`
	}
	if st := bot.do("POST", "/api/v1/action-submissions", sub, &saved); st != 201 {
		t.Fatalf("submit: %d", st)
	}
	dec := webDecision(t, bot, nil)
	doc := shareDoc(t, bot, "# New")
	_, page := alice.page("/")
	for _, href := range []string{"/submissions/" + saved.ID, "/decisions/" + dec, "/documents/" + doc} {
		lacks(t, cardOf(t, page, href), `class="state`)
	}
}
