package server

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// holdPolicy asks the client "second" for a review of every run of hello (the
// hold is on, as by default). Pass the result to newEnvWith.
func holdPolicy(t *testing.T, hold *bool) envOptions {
	t.Helper()
	var opts envOptions
	opts.beforeStart = func(_ *engine.Engine, cfg *config.Config, _ *store.Store) {
		cfg.Review.RequiredFor = []string{"hello"}
		cfg.Review.Reviewers = []string{"second"}
		cfg.Review.HoldUntilAnswered = hold
	}
	return opts
}

type holdSetup struct {
	en      *env
	bot     *caller
	second  *caller
	alice   *caller
	rr      runResponse
	apID    string
	reviews struct{ Reviews []reviewItem }
}

func newHoldSetup(t *testing.T, hold *bool) *holdSetup {
	t.Helper()
	h := &holdSetup{en: newEnvWith(t, holdPolicy(t, hold), hello())}
	en := h.en
	h.bot = en.bearer(en.client("bot", store.Permissions{Actions: []string{"hello"}}))
	h.second = en.bearer(en.client("second", store.Permissions{Review: true}))
	h.alice = en.session("alice")
	if st := h.bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "test"}, &h.rr); st != 201 {
		t.Fatal(st)
	}
	h.apID = approvalID(t, h.rr.ApprovalURL)
	return h
}

func (h *holdSetup) inboxIDs(t *testing.T) []string {
	t.Helper()
	var list struct {
		Approvals []struct {
			ID string `json:"id"`
		} `json:"approvals"`
	}
	if st := h.alice.do("GET", "/api/v1/approvals", nil, &list); st != 200 {
		t.Fatal(st)
	}
	var ids []string
	for _, a := range list.Approvals {
		ids = append(ids, a.ID)
	}
	return ids
}

// While the reviewer has not answered, the approval is not in the inbox (the
// API list, the page and its counter), and the requester can see that it is
// held. The page of the approval itself still opens, with a banner, and the
// request is announced (and listed) with the answer.
func TestHeldApprovalIsNotInTheInbox(t *testing.T) {
	t.Parallel()
	h := newHoldSetup(t, nil)

	if h.rr.State != store.StatePendingApproval || h.rr.ReviewHoldUntil == nil || h.rr.ApprovalURL == "" {
		t.Fatalf("answer to the request: %+v", h.rr)
	}
	if ids := h.inboxIDs(t); len(ids) != 0 {
		t.Fatalf("the API list has the held approval: %v", ids)
	}
	web := webLogin(t, h.en, "alice")
	_, inbox := web.page("/")
	if strings.Contains(inbox, "/approvals/"+h.apID) || strings.Contains(inbox, "Say hello") {
		t.Fatalf("the inbox page shows the held approval:\n%s", inbox)
	}

	// The approval itself opens and says why it is not in the inbox.
	var ad approvalDetail
	if st := h.alice.do("GET", "/api/v1/approvals/"+h.apID, nil, &ad); st != 200 || ad.Approval.HoldUntil.IsZero() || !ad.Approval.Held() {
		t.Fatalf("approval detail: %d %+v", st, ad.Approval)
	}
	code, page := web.page("/approvals/" + h.apID)
	if code != 200 || !strings.Contains(page, `id="review-hold"`) || !strings.Contains(page, "Waiting for the reviews") {
		t.Fatalf("approval page %d without the banner:\n%s", code, page)
	}
	_, runPage := web.page("/runs/" + h.rr.RunID)
	if !strings.Contains(runPage, "held until the reviews are answered") {
		t.Errorf("run page does not say that the approval is held")
	}

	// A second request, so that both are listed when the reviews are answered.
	var rr2 runResponse
	if st := h.bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "two", "params": map[string]any{"who": "moon"}}, &rr2); st != 201 {
		t.Fatal(st)
	}

	// The reviewer answers: the approval is in the inbox and the banner is gone.
	if st := h.second.do("GET", "/api/v1/reviews", nil, &h.reviews); st != 200 || len(h.reviews.Reviews) != 2 {
		t.Fatalf("reviews of the reviewer: %d %+v", st, h.reviews)
	}
	for _, v := range h.reviews.Reviews {
		body := map[string]any{"result": "ok", "code_hash": v.CodeHash, "params_hash": v.ParamsHash}
		if st := h.second.do("POST", "/api/v1/reviews/"+v.ID, body, nil); st != 200 {
			t.Fatalf("answer: %d", st)
		}
	}
	if ids := h.inboxIDs(t); len(ids) != 2 {
		t.Fatalf("after the answers the list has %v", ids)
	}
	_, inbox = web.page("/")
	if !strings.Contains(inbox, "/approvals/"+h.apID) {
		t.Errorf("the inbox page does not show the released approval")
	}
	if _, page = web.page("/approvals/" + h.apID); strings.Contains(page, `id="review-hold"`) {
		t.Errorf("banner after the hold ended")
	}
}

// review.hold_until_answered: false is the old behaviour: in the inbox at once.
func TestHoldOffShowsTheApprovalAtOnce(t *testing.T) {
	t.Parallel()
	off := false
	h := newHoldSetup(t, &off)
	if h.rr.ReviewHoldUntil != nil {
		t.Errorf("the answer says the approval is held: %v", h.rr.ReviewHoldUntil)
	}
	if ids := h.inboxIDs(t); len(ids) != 1 || ids[0] != h.apID {
		t.Fatalf("the API list has %v", ids)
	}
	web := webLogin(t, h.en, "alice")
	if _, page := web.page("/approvals/" + h.apID); strings.Contains(page, "review-hold") {
		t.Error("banner without a hold")
	}
}

// A person who has the link can decide a held request: a review is a hint.
func TestHeldApprovalCanBeDecided(t *testing.T) {
	t.Parallel()
	h := newHoldSetup(t, nil)
	if st := h.alice.do("POST", "/api/v1/approvals/"+h.apID+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatalf("approve a held approval: %d", st)
	}
	ap, err := h.en.st.ApprovalByRun(t.Context(), h.rr.RunID)
	if err != nil || ap.State != "approved" {
		t.Fatalf("approval %+v: %v", ap, err)
	}
	h.en.waitRun(h.rr.RunID) // the run ends before the test does
}

// The requester reads the hold in approk_get_approval and in the answer to
// its own request, until the hold ends.
func TestHoldIsVisibleToTheRequesterOverMCP(t *testing.T) {
	t.Parallel()
	en := newEnvWith(t, holdPolicy(t, nil), hello())
	botTok := en.client("bot", store.Permissions{Actions: []string{"hello"}})
	en.client("second", store.Permissions{Review: true})
	cs := en.mcp(botTok)
	call := func(name string, args map[string]any) string {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	out := call("action_hello", map[string]any{"reason": "test"})
	if !strings.Contains(out, `"review_hold_until"`) {
		t.Fatalf("the answer to the request does not say that it is held: %s", out)
	}
	run := en.lastRun(t)
	if got := call("approk_get_approval", map[string]any{"run_id": run.ID}); !strings.Contains(got, `"review_hold_until"`) {
		t.Fatalf("approk_get_approval: %s", got)
	}
	ap, err := en.st.ApprovalByRun(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := en.st.ReleaseHold(t.Context(), ap.ID, ap.CreatedAt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := call("approk_get_approval", map[string]any{"run_id": run.ID}); strings.Contains(got, `"review_hold_until"`) {
		t.Fatalf("approk_get_approval after the hold: %s", got)
	} else if !strings.Contains(got, `"review_released_at"`) {
		t.Fatalf("approk_get_approval after the hold does not say when it ended: %s", got)
	}
}

func (en *env) lastRun(t *testing.T) *store.Run {
	t.Helper()
	runs, err := en.st.ListRuns(t.Context(), store.RunFilter{Limit: 1})
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs: %v %v", runs, err)
	}
	return runs[0]
}

// The banner of a hold whose time has passed (the sweeper has not released it
// yet) must not say "expired": the deadline of the approval is another time
// and may still be far away.
func TestHeldApprovalBannerAfterTheHoldTime(t *testing.T) {
	t.Parallel()
	h := newHoldSetup(t, nil)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(h.en.cfg.Paths.Data, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	over := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	if _, err := db.ExecContext(t.Context(), `UPDATE approvals SET hold_until = ? WHERE id = ?`, over, h.apID); err != nil {
		t.Fatal(err)
	}
	web := webLogin(t, h.en, "alice")
	code, page := web.page("/approvals/" + h.apID)
	if code != 200 || !strings.Contains(page, `id="review-hold"`) {
		t.Fatalf("approval page %d without the banner:\n%s", code, page)
	}
	_, banner, _ := strings.Cut(page, `id="review-hold"`)
	banner, _, _ = strings.Cut(banner, "</div>")
	if strings.Contains(banner, "expired") || !strings.Contains(banner, "that time is over") {
		t.Errorf("banner after the hold time: %s", banner)
	}
	// While the hold runs, the banner counts down as before.
	if got := funcs["holdleft"].(func(time.Time) string)(time.Now().Add(5 * time.Minute)); !strings.HasPrefix(got, "in ") {
		t.Errorf("holdleft of a future time: %q", got)
	}
}
