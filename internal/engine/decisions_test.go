package engine

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/store"
)

func (en *env) decisionClient(id string, right bool) *store.Client {
	en.t.Helper()
	c := &store.Client{ID: id, Name: "bot-" + id, TokenPrefix: "p" + id, TokenHash: "h" + id, Permissions: store.Permissions{AskDecision: right}}
	if err := en.st.CreateClient(context.Background(), c); err != nil {
		en.t.Fatal(err)
	}
	return c
}

func abOptions() []store.DecisionOption {
	return []store.DecisionOption{{Key: "a", Label: "Variant A", Recommended: true}, {Key: "b", Label: "Variant B"}}
}

func (en *env) ask(c *store.Client, tweak func(*DecisionRequest)) (*store.Decision, error) {
	in := DecisionRequest{Question: "A or B?", Options: abOptions()}
	if tweak != nil {
		tweak(&in)
	}
	return en.e.AskDecision(context.Background(), c, in)
}

func isValidation(err error) bool {
	var ve *action.ValidationError
	return errors.As(err, &ve)
}

func (en *env) decisionAudit(event string) []store.AuditEntry {
	en.t.Helper()
	es, err := en.st.SearchAudit(context.Background(), store.AuditFilter{Event: event, Limit: 100})
	if err != nil {
		en.t.Fatal(err)
	}
	return es
}

func TestDecisionAskAndAnswer(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	log := en.events()
	d, err := en.ask(c, func(in *DecisionRequest) { in.TicketURL = "https://t.example/543" })
	if err != nil {
		t.Fatal(err)
	}
	if d.State != store.DecisionOpen || !d.AllowComment || time.Until(d.ExpiresAt) < 23*time.Hour {
		t.Fatalf("decision = %+v", d)
	}
	got, err := en.e.AnswerDecision(context.Background(), d.ID, DecisionAnswer{Keys: []string{"b"}, Comment: "  fine "}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.DecisionAnswered || got.AnswerKey != "b" || got.AnswerNote != "fine" || got.AnsweredBy != "alice" {
		t.Fatalf("answered = %+v", got)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.got) != 2 || log.got[0].Name != EventDecisionRequested || log.got[1].Name != EventDecisionAnswered || log.got[1].DecisionID != d.ID {
		t.Errorf("events = %+v", log.got)
	}
	if a := en.decisionAudit("decision_asked"); len(a) != 1 || a[0].Actor != "client:bot-c1" || a[0].Details != "decision="+d.ID+" options=2 document=-" {
		t.Errorf("asked audit = %+v", a)
	}
	a := en.decisionAudit("decision_answered")
	if len(a) != 1 || a[0].Actor != "user:alice" || a[0].Details != "decision="+d.ID+" key=b comment_chars=4" || strings.Contains(a[0].Details, "fine") {
		t.Errorf("answered audit = %+v", a)
	}
}

func TestDecisionSecondAnswerIsConflict(t *testing.T) {
	en := newEnv(t, nil)
	d, _ := en.ask(en.decisionClient("c1", true), nil)
	if _, err := en.e.AnswerDecision(context.Background(), d.ID, DecisionAnswer{Keys: []string{"a"}}, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.AnswerDecision(context.Background(), d.ID, DecisionAnswer{Keys: []string{"b"}}, "bob"); !errors.Is(err, ErrConflict) {
		t.Fatalf("second answer: %v", err)
	}
	if got, _ := en.e.Decision(context.Background(), d.ID, ""); got.AnswerKey != "a" {
		t.Errorf("answer key = %q", got.AnswerKey)
	}
}

func TestDecisionAnswerAfterExpiryIsConflict(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	old := &store.Decision{ID: "old", ClientID: c.ID, Question: "q", Options: abOptions(), AllowComment: true, ExpiresAt: time.Now().Add(-time.Minute)}
	if err := en.st.CreateDecision(context.Background(), old, 0, 0); err != nil {
		t.Fatal(err)
	}
	// Not swept yet: it reads as expired and cannot be answered.
	if got, _ := en.e.Decision(context.Background(), "old", c.ID); got.State != store.DecisionExpired {
		t.Errorf("state = %s", got.State)
	}
	if _, err := en.e.AnswerDecision(context.Background(), "old", DecisionAnswer{Keys: []string{"a"}}, "alice"); !errors.Is(err, ErrConflict) {
		t.Fatalf("answer after expiry: %v", err)
	}
	if _, err := en.e.AnswerDecision(context.Background(), "nope", DecisionAnswer{Keys: []string{"a"}}, "alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown decision: %v", err)
	}
}

func TestDecisionExpireSweep(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	log := en.events()
	for id, ttl := range map[string]time.Duration{"late": -time.Minute, "fresh": time.Hour} {
		d := &store.Decision{ID: id, ClientID: c.ID, Question: "q", Options: abOptions(), AllowComment: true, ExpiresAt: time.Now().Add(ttl)}
		if err := en.st.CreateDecision(context.Background(), d, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	en.e.ExpireDecisions(context.Background())
	en.e.ExpireDecisions(context.Background()) // twice: one event
	log.mu.Lock()
	defer log.mu.Unlock()
	if len(log.got) != 1 || log.got[0].Name != EventDecisionExpired || log.got[0].DecisionID != "late" {
		t.Fatalf("events = %+v", log.got)
	}
	if a := en.decisionAudit("decision_expired"); len(a) != 1 || a[0].Actor != "system" || a[0].Details != "decision=late" {
		t.Errorf("audit = %+v", a)
	}
	if d, _ := en.st.DecisionByID(context.Background(), "fresh"); d.State != store.DecisionOpen {
		t.Errorf("fresh = %s", d.State)
	}
}

func TestDecisionInvalidKey(t *testing.T) {
	en := newEnv(t, nil)
	d, _ := en.ask(en.decisionClient("c1", true), nil)
	if _, err := en.e.AnswerDecision(context.Background(), d.ID, DecisionAnswer{Keys: []string{"zzz"}}, "alice"); !isValidation(err) {
		t.Fatalf("invalid key: %v", err)
	}
	if got, _ := en.e.Decision(context.Background(), d.ID, ""); got.State != store.DecisionOpen {
		t.Errorf("state = %s", got.State)
	}
}

func TestDecisionCommentRules(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	no := false
	closed, _ := en.ask(c, func(in *DecisionRequest) { in.AllowComment = &no })
	if _, err := en.e.AnswerDecision(context.Background(), closed.ID, DecisionAnswer{Keys: []string{"a"}, Comment: "hello"}, "alice"); !isValidation(err) {
		t.Fatalf("comment with allow_comment false: %v", err)
	}
	if _, err := en.e.AnswerDecision(context.Background(), closed.ID, DecisionAnswer{Keys: []string{"a"}, Comment: "  "}, "alice"); err != nil {
		t.Fatalf("empty comment with allow_comment false: %v", err)
	}
	open, _ := en.ask(c, nil)
	got, err := en.e.AnswerDecision(context.Background(), open.ID, DecisionAnswer{Keys: []string{"a"}, Comment: strings.Repeat("x", MaxCommentLength+50)}, "alice")
	if err != nil || len([]rune(got.AnswerNote)) != MaxCommentLength {
		t.Fatalf("long comment: %v, %d characters", err, len([]rune(got.AnswerNote)))
	}
}

func TestDecisionValidation(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	opt := func(k string, rec bool) store.DecisionOption {
		return store.DecisionOption{Key: k, Label: "L" + k, Recommended: rec}
	}
	cases := map[string]func(*DecisionRequest){
		"question empty":     func(in *DecisionRequest) { in.Question = "  " },
		"question too long":  func(in *DecisionRequest) { in.Question = strings.Repeat("q", 301) },
		"question two lines": func(in *DecisionRequest) { in.Question = "a\nb" },
		"question control":   func(in *DecisionRequest) { in.Question = "a\x07b" },
		"question bidi":      func(in *DecisionRequest) { in.Question = "a\u202eb" },
		"one option":         func(in *DecisionRequest) { in.Options = []store.DecisionOption{opt("a", false)} },
		"seven options": func(in *DecisionRequest) {
			in.Options = []store.DecisionOption{opt("a", false), opt("b", false), opt("c", false), opt("d", false), opt("e", false), opt("f", false), opt("g", false)}
		},
		"recommended twice": func(in *DecisionRequest) { in.Options = []store.DecisionOption{opt("a", true), opt("b", true)} },
		"duplicate key":     func(in *DecisionRequest) { in.Options = []store.DecisionOption{opt("a", false), opt("a", false)} },
		"key upper case":    func(in *DecisionRequest) { in.Options = []store.DecisionOption{opt("A", false), opt("b", false)} },
		"key too long": func(in *DecisionRequest) {
			in.Options = []store.DecisionOption{opt(strings.Repeat("a", 33), false), opt("b", false)}
		},
		"label empty":        func(in *DecisionRequest) { in.Options[0].Label = "" },
		"label too long":     func(in *DecisionRequest) { in.Options[0].Label = strings.Repeat("l", 81) },
		"context and doc":    func(in *DecisionRequest) { in.Context, in.DocumentID = "# c", "x" },
		"ticket http":        func(in *DecisionRequest) { in.TicketURL = "http://x" },
		"ticket javascript":  func(in *DecisionRequest) { in.TicketURL = "javascript:alert(1)" },
		"ticket user info":   func(in *DecisionRequest) { in.TicketURL = "https://u:p@x" },
		"ticket fragment":    func(in *DecisionRequest) { in.TicketURL = "https://x/y#z" },
		"ticket long":        func(in *DecisionRequest) { in.TicketURL = "https://x/" + strings.Repeat("a", 500) },
		"ticket no host":     func(in *DecisionRequest) { in.TicketURL = "https:///path" },
		"ttl 30s":            func(in *DecisionRequest) { in.TTL = "30s" },
		"ttl 200h":           func(in *DecisionRequest) { in.TTL = "200h" },
		"ttl not a duration": func(in *DecisionRequest) { in.TTL = "soon" },
	}
	for name, tweak := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := en.ask(c, tweak); !isValidation(err) {
				t.Fatalf("error = %v, want a validation error", err)
			}
		})
	}
	if _, err := en.ask(c, func(in *DecisionRequest) { in.TTL, in.TicketURL = "1m", "https://t.example/1?x=1" }); err != nil {
		t.Fatalf("valid input: %v", err)
	}
	if _, err := en.ask(c, func(in *DecisionRequest) { in.TTL = "168h" }); err != nil {
		t.Fatalf("ttl at the maximum: %v", err)
	}
}

func TestDecisionNeedsTheRight(t *testing.T) {
	en := newEnv(t, nil)
	if _, err := en.ask(en.decisionClient("c1", false), nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("without the right: %v", err)
	}
}

func TestDecisionContextBecomesADocument(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	d, err := en.ask(c, func(in *DecisionRequest) {
		in.Question = strings.Repeat("q", 250)
		in.Context = "## Draft\n\nText"
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := en.st.DocumentByID(context.Background(), d.DocumentID)
	if err != nil || doc.ClientID != c.ID || doc.Format != docs.FormatMarkdown || len([]rune(doc.Title)) != 200 {
		t.Fatalf("document = %+v, %v", doc, err)
	}
	if a := en.decisionAudit("decision_asked"); len(a) != 1 || !strings.HasSuffix(a[0].Details, "document="+doc.ID) {
		t.Errorf("audit = %+v", a)
	}
	// Too large: refused, and no document is left.
	big := strings.Repeat("x", en.cfg.Documents.MaxBytes+1)
	if _, err := en.ask(c, func(in *DecisionRequest) { in.Context = big }); !isValidation(err) {
		t.Fatalf("too large context: %v", err)
	}
	if ds, _ := en.st.Documents(context.Background(), 10); len(ds) != 1 {
		t.Errorf("%d documents", len(ds))
	}
}

func TestDecisionDocumentOfAnotherClientIsUnknown(t *testing.T) {
	en := newEnv(t, nil)
	mine, other := en.decisionClient("c1", true), en.decisionClient("c2", true)
	doc, err := en.e.docs.Create(context.Background(), other.ID, docs.Input{Title: "t", Format: docs.FormatText, Content: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, errForeign := en.ask(mine, func(in *DecisionRequest) { in.DocumentID = doc.ID })
	if !isValidation(errForeign) {
		t.Fatalf("error: %v", errForeign)
	}
	_, errNone := en.ask(mine, func(in *DecisionRequest) { in.DocumentID = "01NOSUCHDOCUMENT" })
	normal := func(err error, id string) string { return strings.ReplaceAll(err.Error(), id, "ID") }
	if normal(errForeign, doc.ID) != normal(errNone, "01NOSUCHDOCUMENT") {
		t.Errorf("foreign %q, unknown %q", errForeign, errNone)
	}
	// Its own document works and is kept as it is.
	own, _ := en.e.docs.Create(context.Background(), mine.ID, docs.Input{Title: "t", Format: docs.FormatText, Content: "x"})
	d, err := en.ask(mine, func(in *DecisionRequest) { in.DocumentID = own.ID })
	if err != nil || d.DocumentID != own.ID {
		t.Fatalf("own document: %v %+v", err, d)
	}
}

func TestDecisionLimitOfOpenPerClient(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Decisions.MaxOpenPerClient = 2 })
	c := en.decisionClient("c1", true)
	for range 2 {
		if _, err := en.ask(c, nil); err != nil {
			t.Fatal(err)
		}
	}
	_, err := en.ask(c, func(in *DecisionRequest) { in.Context = "left over?" })
	if !errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "too many open decisions (2)") {
		t.Fatalf("third decision: %v", err)
	}
	if a := en.decisionAudit("rate_limited"); len(a) != 1 || a[0].Actor != "client:bot-c1" {
		t.Errorf("audit = %+v", a)
	}
	if ds, _ := en.st.Documents(context.Background(), 10); len(ds) != 0 {
		t.Errorf("a refused decision left %d documents", len(ds))
	}
	if _, err := en.ask(en.decisionClient("c2", true), nil); err != nil {
		t.Errorf("other client: %v", err)
	}
}

func TestDecisionReadIsScopedToTheClient(t *testing.T) {
	en := newEnv(t, nil)
	c1, c2 := en.decisionClient("c1", true), en.decisionClient("c2", true)
	d, _ := en.ask(c1, nil)
	if _, err := en.e.Decision(context.Background(), d.ID, c2.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other client: %v", err)
	}
	if got, err := en.e.Decision(context.Background(), d.ID, c1.ID); err != nil || got.ID != d.ID {
		t.Errorf("owner: %v", err)
	}
	en.ask(c2, nil)
	if ds, _ := en.e.Decisions(context.Background(), c1.ID, ""); len(ds) != 1 {
		t.Errorf("c1 sees %d", len(ds))
	}
	if ds, _ := en.e.Decisions(context.Background(), "", store.DecisionOpen); len(ds) != 2 {
		t.Errorf("user sees %d open", len(ds))
	}
	if _, err := en.e.Decisions(context.Background(), "", "bogus"); !isValidation(err) {
		t.Errorf("bogus state: %v", err)
	}
}

// Two answers at once: exactly one wins, and its key is kept.
func TestDecisionConcurrentAnswers(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	for i := range 40 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			d, err := en.ask(c, nil)
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			var mu sync.Mutex
			won := map[string]bool{}
			for _, key := range []string{"a", "b", "a", "b"} {
				wg.Go(func() {
					_, err := en.e.AnswerDecision(context.Background(), d.ID, DecisionAnswer{Keys: []string{key}}, "u"+key)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case err == nil:
						won[key] = true
					case !errors.Is(err, ErrConflict):
						t.Errorf("answer: %v", err)
					}
				})
			}
			wg.Wait()
			got, _ := en.e.Decision(context.Background(), d.ID, "")
			if got.State != store.DecisionAnswered || len(won) != 1 || !won[got.AnswerKey] {
				t.Errorf("winners %v, stored %q", won, got.AnswerKey)
			}
		})
	}
}

func TestDecisionTicketLimitRunes(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c1", true)
	fits := strings.Repeat("ä", maxRunText)
	d, err := en.ask(c, func(in *DecisionRequest) { in.Ticket = fits })
	if err != nil {
		t.Fatalf("%d characters: %v", maxRunText, err)
	}
	if d.TicketURL != fits {
		t.Errorf("stored %d bytes, want %d", len(d.TicketURL), len(fits))
	}
	if _, err := en.ask(c, func(in *DecisionRequest) { in.Ticket = fits + "ä" }); !isValidation(err) {
		t.Errorf("%d characters: %v, want a validation error", maxRunText+1, err)
	}
}

// The closed ones of the page are those that are not open: an open decision
// neither shows twice nor takes a place of a closed one.
func TestDecisionPageSeparatesOpenAndClosed(t *testing.T) {
	en := newEnv(t, nil)
	c := en.decisionClient("c", true)
	old, err := en.ask(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := en.st.CancelDecision(t.Context(), old.ID, c.ID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	time.Sleep(2 * time.Millisecond)
	waiting, err := en.ask(c, func(in *DecisionRequest) { in.Question = "Still open?" })
	if err != nil {
		t.Fatal(err)
	}
	open, closed, more, err := en.e.DecisionPage(t.Context(), "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].ID != waiting.ID || len(closed) != 1 || closed[0].ID != old.ID || more {
		t.Fatalf("open %v, closed %v, more %v", open, closed, more)
	}
}
