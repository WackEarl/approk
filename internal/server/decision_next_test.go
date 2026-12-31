package server

import (
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// The "Next decision" button of the decision page (decisions_web.go): the
// order is the order of submission, the deadline does not matter.

var (
	nextButtonRe = regexp.MustCompile(`<a class="button( primary)?" href="/decisions/([^"]+)">Next decision</a>`)
)

// askDecisions asks three decisions in this order, with the deadlines the
// other way round (24 h, 5 h, 1 h), and returns their IDs.
func askDecisions(t *testing.T, bot *caller) []string {
	t.Helper()
	var ids []string
	for _, ttl := range []string{"24h", "5h", "1h"} {
		ids = append(ids, webDecision(t, bot, func(m map[string]any) { m["ttl"] = ttl }))
	}
	return ids
}

// nextOf is the target of the Next button on a page: its ID, whether it is
// the primary button, and whether there is a button at all.
func nextOf(page string) (id string, primary, ok bool) {
	m := nextButtonRe.FindStringSubmatch(page)
	if m == nil {
		return "", false, false
	}
	return m[2], m[1] != "", true
}

// follow answers a decision and loads the page the answer redirects to.
func answerAndFollow(t *testing.T, c *caller, id string, extra url.Values) string {
	t.Helper()
	v := url.Values{"key": {"a"}}
	maps.Copy(v, extra)
	st, loc, _ := c.form("/decisions/"+id+"/answer", v)
	if st != http.StatusSeeOther {
		t.Fatalf("answer: %d", st)
	}
	st, page := c.page(loc)
	if st != 200 {
		t.Fatalf("page %s: %d", loc, st)
	}
	return page
}

func TestDecisionNextAfterAnswer(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot) // A, B, C; the deadlines are 24 h, 5 h, 1 h
	page := answerAndFollow(t, alice, ids[0], nil)
	id, primary, ok := nextOf(page)
	if !ok || id != ids[1] || !primary {
		t.Fatalf("next after A = %q primary=%v ok=%v, want B %s as the primary button", id, primary, ok, ids[1])
	}
	contains(t, page, `class="button primary" href="/decisions/`+ids[1]+`"`, "Next decision")
	lacks(t, page, "No more open decisions")
	// Directly under the answer card, before "All decisions".
	if a, n, all := strings.Index(page, `id="answer-h"`), strings.Index(page, "Next decision"), strings.Index(page, "All decisions"); a >= n || n >= all {
		t.Errorf("order answer card %d, next %d, all decisions %d", a, n, all)
	}
	// Answering the youngest first: the target is the oldest open one, not the one after.
	page = answerAndFollow(t, alice, ids[2], nil)
	if id, _, _ := nextOf(page); id != ids[1] {
		t.Errorf("next after C = %q, want %s (the oldest open)", id, ids[1])
	}
}

// The chain of Next buttons from the answered pages is the order of the cards
// in the inbox, and that is the order of submission.
func TestDecisionNextOrderMatchesInbox(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot)
	_, inbox := alice.page("/")
	cards := cardIDs(inboxDecCardRe, inboxSection(inbox, "Decisions"))
	if strings.Join(cards, ",") != strings.Join(ids, ",") {
		t.Fatalf("inbox order %v, want the order of submission %v", cards, ids)
	}
	var chain []string
	cur := cards[0]
	for range cards {
		chain = append(chain, cur)
		page := answerAndFollow(t, alice, cur, nil)
		next, _, ok := nextOf(page)
		if !ok {
			break
		}
		cur = next
	}
	if strings.Join(chain, ",") != strings.Join(cards, ",") {
		t.Errorf("chain of next buttons %v, want the order of the inbox %v", chain, cards)
	}
}

func TestDecisionNextLastShowsEmptyState(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	id := webDecision(t, bot, nil)
	page := answerAndFollow(t, alice, id, nil)
	contains(t, page, `<p class="muted" role="status">No more open decisions. <a href="/">Inbox</a></p>`, `<a href="/decisions">All decisions</a>`)
	if _, _, ok := nextOf(page); ok {
		t.Error("a Next button with no other open decision")
	}
}

func TestDecisionNextOnOpenDecision(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	ids := askDecisions(t, bot)
	for i, id := range ids {
		_, page := alice.page("/decisions/" + id)
		next, primary, ok := nextOf(page)
		want := ids[(i+1)%len(ids)] // C goes back to A
		if !ok || next != want {
			t.Errorf("next of %d = %q ok=%v, want %s", i, next, ok, want)
		}
		if primary {
			t.Errorf("the Next button of an open decision is primary")
		}
		if next == id {
			t.Errorf("the Next button of %s leads to itself", id)
		}
		// After the answer form, not in it.
		n := strings.Index(page, "Next decision")
		fs := strings.Index(page, `class="answer-form"`)
		if fs < 0 {
			t.Fatal("no answer form")
		}
		if fe := strings.Index(page[fs:], "</form>"); fe < 0 || fs+fe > n {
			t.Errorf("the Next button is not after the end of the answer form")
		}
		contains(t, page, "Your answer")
		lacks(t, page, "No more open decisions")
	}
	// Only one open: no button.
	for _, id := range ids[1:] {
		answerAndFollow(t, alice, id, nil)
	}
	_, page := alice.page("/decisions/" + ids[0])
	if _, _, ok := nextOf(page); ok {
		t.Error("a Next button on the only open decision")
	}
	lacks(t, page, "No more open decisions")
}

func TestDecisionNextSkipsAnsweredAndExpired(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	gone := storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	done := webDecision(t, bot, nil)
	cur := webDecision(t, bot, nil)
	live := webDecision(t, bot, nil)
	if st, _, _ := alice.form("/decisions/"+done+"/answer", url.Values{"key": {"a"}}); st != 303 {
		t.Fatal(st)
	}
	_, page := alice.page("/decisions/" + cur)
	if next, _, _ := nextOf(page); next != live {
		t.Errorf("next = %q, want %s (not the answered %s or the expired %s)", next, live, done, gone)
	}
	_, page = alice.page("/decisions/" + gone) // the expired one points at the oldest open one
	if next, primary, _ := nextOf(page); next != cur || !primary {
		t.Errorf("next of the expired = %q primary=%v, want %s as the primary button", next, primary, cur)
	}
	_, page = alice.page("/decisions/" + done)
	if next, _, _ := nextOf(page); next != cur {
		t.Errorf("next of the answered = %q, want %s", next, cur)
	}
}

// The order at the same time is the smaller ID first (see also
// TestOrderDecisionsTieBreaksByID) and a decision is never its own target.
func TestNextDecisionIDPure(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	open := []*store.Decision{{ID: "a", State: store.DecisionOpen, CreatedAt: at}, {ID: "b", State: store.DecisionOpen, CreatedAt: at}, {ID: "c", State: store.DecisionOpen, CreatedAt: at}}
	for _, c := range []struct {
		cur  *store.Decision
		want string
	}{
		{open[0], "b"}, {open[1], "c"}, {open[2], "a"},
		{&store.Decision{ID: "x", State: store.DecisionAnswered}, "a"},
		{&store.Decision{ID: "x", State: store.DecisionExpired}, "a"},
	} {
		if got := nextDecisionID(open, c.cur); got != c.want {
			t.Errorf("next of %s (%s) = %q, want %q", c.cur.ID, c.cur.State, got, c.want)
		}
	}
	if got := nextDecisionID(open[:1], open[0]); got != "" {
		t.Errorf("the only open decision points at %q", got)
	}
	if got := nextDecisionID(nil, &store.Decision{ID: "x", State: store.DecisionAnswered}); got != "" {
		t.Errorf("nothing open points at %q", got)
	}
}

func TestDecisionNextViewerAndConflict(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := webLogin(t, en, "alice")
	victor := webLogin(t, en, "victor")
	ids := askDecisions(t, bot)
	if st, _, _ := alice.form("/decisions/"+ids[0]+"/answer", url.Values{"key": {"a"}}); st != 303 {
		t.Fatal(st)
	}
	// A viewer sees the button on the answered page and on an open one (navigation only).
	_, page := victor.page("/decisions/" + ids[0])
	if next, primary, ok := nextOf(page); !ok || next != ids[1] || !primary {
		t.Errorf("viewer, answered: next=%q primary=%v ok=%v, want %s primary", next, primary, ok, ids[1])
	}
	_, page = victor.page("/decisions/" + ids[1])
	if next, primary, ok := nextOf(page); !ok || next != ids[2] || primary {
		t.Errorf("viewer, open: next=%q primary=%v ok=%v, want %s secondary", next, primary, ok, ids[2])
	}
	lacks(t, page, `class="answer-form"`)

	// The second answer is refused with the page, which has the button too.
	st, _, body := alice.form("/decisions/"+ids[0]+"/answer", url.Values{"key": {"b"}})
	if st != 409 {
		t.Fatalf("second answer: %d, want 409", st)
	}
	contains(t, body, "Already answered")
	if next, primary, ok := nextOf(body); !ok || next != ids[1] || !primary {
		t.Errorf("409 page: next=%q primary=%v ok=%v, want %s primary", next, primary, ok, ids[1])
	}
}
