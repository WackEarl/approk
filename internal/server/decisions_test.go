package server

import (
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

type decisionCreated struct {
	ID        string    `json:"decision_id"`
	State     string    `json:"state"`
	ExpiresAt time.Time `json:"expires_at"`
	ViewURL   string    `json:"view_url"`
}

type decisionRead struct {
	ID                string `json:"id"`
	State             string `json:"state"`
	Question          string `json:"question"`
	ContextDocumentID string `json:"context_document_id"`
	TicketURL         string `json:"ticket_url"`
	AllowComment      bool   `json:"allow_comment"`
	Options           []struct {
		Key         string `json:"key"`
		Label       string `json:"label"`
		Recommended bool   `json:"recommended"`
	} `json:"options"`
	Answer *struct {
		Key        string  `json:"key"`
		Label      string  `json:"label"`
		Comment    string  `json:"comment"`
		AnsweredBy *string `json:"answered_by"`
		AnsweredAt string  `json:"answered_at"`
	} `json:"answer"`
}

func decisionBody(tweak func(map[string]any)) map[string]any {
	m := map[string]any{
		"question": "Which variant?",
		"options":  []map[string]any{{"key": "a", "label": "Variant A", "recommended": true}, {"key": "b", "label": "Variant B"}},
	}
	if tweak != nil {
		tweak(m)
	}
	return m
}

func withoutCSRF(c *caller) *caller { cp := *c; cp.csrf = ""; return &cp }

func TestDecisionAskNeedsTheRight(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	plain := en.bearer(en.client("plain", store.Permissions{}))
	var e map[string]any
	if st := plain.do("POST", "/api/v1/decisions", decisionBody(nil), &e); st != 403 || e["code"] != "forbidden" {
		t.Fatalf("client without ask_decision: %d %v", st, e)
	}
	if st := plain.do("GET", "/api/v1/decisions", nil, nil); st != 403 {
		t.Errorf("list without the right: %d", st)
	}
	if st := en.session("alice").do("POST", "/api/v1/decisions", decisionBody(nil), nil); st != 403 {
		t.Errorf("a user asked: %d", st)
	}
	if st := en.bearer("").do("POST", "/api/v1/decisions", decisionBody(nil), nil); st != 401 {
		t.Errorf("anonymous: %d", st)
	}
}

func TestDecisionAskReadAnswerFlow(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	other := en.bearer(en.client("other", store.Permissions{AskDecision: true}))
	alice, victor := en.session("alice"), en.session("victor")

	var made decisionCreated
	body := decisionBody(func(m map[string]any) { m["ticket_url"], m["ttl"] = "https://vikunja.example/tasks/543", "2h" })
	if st := bot.do("POST", "/api/v1/decisions", body, &made); st != 201 {
		t.Fatalf("ask: %d", st)
	}
	if made.ID == "" || made.State != "open" || made.ViewURL != "https://approk.example/decisions/"+made.ID ||
		time.Until(made.ExpiresAt) < time.Hour+50*time.Minute || time.Until(made.ExpiresAt) > 2*time.Hour {
		t.Fatalf("created = %+v", made)
	}
	path := "/api/v1/decisions/" + made.ID

	// Reading: the asking client and every user; another client sees nothing.
	var got decisionRead
	if st := bot.do("GET", path, nil, &got); st != 200 || got.State != "open" || got.Question != "Which variant?" || len(got.Options) != 2 ||
		!got.Options[0].Recommended || got.TicketURL != "https://vikunja.example/tasks/543" || !got.AllowComment || got.Answer != nil {
		t.Fatalf("read: %d %+v", st, got)
	}
	if st := other.do("GET", path, nil, nil); st != 404 {
		t.Errorf("another client read it: %d", st)
	}
	if st := victor.do("GET", path, nil, nil); st != 200 {
		t.Errorf("a viewer reads: %d", st)
	}

	// Answering: no token, no viewer, no session without the CSRF token.
	ans := map[string]any{"key": "b", "comment": "B please"}
	var e map[string]any
	if st := bot.do("POST", path+"/answer", ans, &e); st != 403 || e["code"] != "user_session_required" {
		t.Fatalf("client token on /answer: %d %v", st, e)
	}
	if st := victor.do("POST", path+"/answer", ans, nil); st != 403 {
		t.Fatalf("viewer: %d", st)
	}
	if st := withoutCSRF(alice).do("POST", path+"/answer", ans, &e); st != 403 || e["code"] != "csrf" {
		t.Fatalf("without CSRF: %d %v", st, e)
	}
	if st := alice.do("POST", path+"/answer", map[string]any{"key": "zzz"}, nil); st != 400 {
		t.Fatalf("unknown key: %d", st)
	}
	var done decisionRead
	if st := alice.do("POST", path+"/answer", ans, &done); st != 200 || done.State != "answered" || done.Answer == nil ||
		done.Answer.Key != "b" || done.Answer.Label != "Variant B" || done.Answer.Comment != "B please" || done.Answer.AnsweredBy == nil || *done.Answer.AnsweredBy != "alice" {
		t.Fatalf("answer: %d %+v", st, done)
	}
	if st := alice.do("POST", path+"/answer", map[string]any{"key": "a"}, &e); st != 409 || e["code"] != "conflict" {
		t.Fatalf("second answer: %d %v", st, e)
	}

	// The client sees the answer and the time, not who gave it.
	var after decisionRead
	if st := bot.do("GET", path, nil, &after); st != 200 || after.State != "answered" || after.Answer == nil || after.Answer.Key != "b" ||
		after.Answer.AnsweredBy != nil || after.Answer.AnsweredAt == "" {
		t.Fatalf("client read after the answer: %d %+v", st, after)
	}
	var list struct {
		Decisions []decisionRead `json:"decisions"`
	}
	if st := bot.do("GET", "/api/v1/decisions?state=answered", nil, &list); st != 200 || len(list.Decisions) != 1 {
		t.Fatalf("list answered: %d %+v", st, list)
	}
	if st := bot.do("GET", "/api/v1/decisions?state=open", nil, &list); st != 200 || len(list.Decisions) != 0 {
		t.Fatalf("list open: %d %+v", st, list)
	}
	if st := bot.do("GET", "/api/v1/decisions?state=bogus", nil, nil); st != 400 {
		t.Errorf("bogus state: %d", st)
	}
	other.do("POST", "/api/v1/decisions", decisionBody(nil), nil)
	if st := victor.do("GET", "/api/v1/decisions", nil, &list); st != 200 || len(list.Decisions) != 2 {
		t.Fatalf("a user lists all: %d %d", st, len(list.Decisions))
	}
	if st := victor.do("GET", "/api/v1/decisions/nope", nil, nil); st != 404 {
		t.Errorf("unknown id: %d", st)
	}
	if st := alice.do("POST", "/api/v1/decisions/nope/answer", ans, nil); st != 404 {
		t.Errorf("answer of an unknown id: %d", st)
	}
}

func TestDecisionAskRefusesBadInput(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	set := func(k string, v any) map[string]any { return decisionBody(func(m map[string]any) { m[k] = v }) }
	for name, body := range map[string]map[string]any{
		"ticket http":       set("ticket_url", "http://x"),
		"ticket javascript": set("ticket_url", "javascript:alert(1)"),
		"ticket user info":  set("ticket_url", "https://u:p@x"),
		"ttl 30s":           set("ttl", "30s"),
		"ttl 200h":          set("ttl", "200h"),
		"no question":       set("question", ""),
		"one option":        set("options", []map[string]any{{"key": "a", "label": "A"}}),
		"context and doc":   decisionBody(func(m map[string]any) { m["context"], m["document_id"] = "# c", "x" }),
		"foreign document":  set("document_id", "01NOSUCHDOCUMENT"),
		"unknown field":     set("wait_seconds", 5),
	} {
		var e map[string]any
		if st := bot.do("POST", "/api/v1/decisions", body, &e); st != 400 {
			t.Errorf("%s: %d %v, want 400", name, st, e)
		}
	}
}

func TestDecisionContextAndCommentRules(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	alice := en.session("alice")
	var made decisionCreated
	if st := bot.do("POST", "/api/v1/decisions", decisionBody(func(m map[string]any) {
		m["context"], m["allow_comment"] = "## Draft\n\nText", false
	}), &made); st != 201 {
		t.Fatal(st)
	}
	var got decisionRead
	bot.do("GET", "/api/v1/decisions/"+made.ID, nil, &got)
	if got.ContextDocumentID == "" || got.AllowComment {
		t.Fatalf("read = %+v", got)
	}
	if d, err := en.st.DocumentByID(t.Context(), got.ContextDocumentID); err != nil || d.Format != "markdown" || d.Title != "Which variant?" {
		t.Fatalf("document = %+v, %v", d, err)
	}
	if st := alice.do("POST", "/api/v1/decisions/"+made.ID+"/answer", map[string]any{"key": "a", "comment": "x"}, nil); st != 400 {
		t.Errorf("comment although allow_comment is false: %d", st)
	}
	if st := alice.do("POST", "/api/v1/decisions/"+made.ID+"/answer", map[string]any{"key": "a"}, nil); st != 200 {
		t.Errorf("answer without comment: %d", st)
	}
}

func TestDecisionLimitOfOpenOnes(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{AskDecision: true}))
	for range en.cfg.Decisions.MaxOpenPerClient {
		if st := bot.do("POST", "/api/v1/decisions", decisionBody(nil), nil); st != 201 {
			t.Fatal(st)
		}
	}
	var e map[string]any
	if st := bot.do("POST", "/api/v1/decisions", decisionBody(nil), &e); st != 429 || e["code"] != "rate_limited" {
		t.Fatalf("one over the limit: %d %v", st, e)
	}
}
