package server

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

type reviewResp struct {
	Review reviewEntry `json:"review"`
}

// reviewSetup has a run of the client "bot" that waits for approval and the
// client "second" that may review.
func reviewSetup(t *testing.T) (en *env, bot, second *caller, rr runResponse, apID string) {
	t.Helper()
	en = newEnv(t, hello())
	bot = en.bearer(en.client("bot", store.Permissions{Actions: []string{"hello"}, Review: true}))
	second = en.bearer(en.client("second", store.Permissions{Review: true}))
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "test"}, &rr); st != 201 {
		t.Fatal(st)
	}
	return en, bot, second, rr, approvalID(t, rr.ApprovalURL)
}

func TestReviewAPIFlow(t *testing.T) {
	en, bot, second, rr, apID := reviewSetup(t)
	alice := en.session("alice")

	// Only an approver asks; clients cannot, the requester cannot be asked.
	var e map[string]any
	if st := bot.do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "second"}, &e); st != 403 {
		t.Fatalf("a client asked for a review: %d %v", st, e)
	}
	if st := en.session("victor").do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "second"}, nil); st != 403 {
		t.Fatal("a viewer asked for a review")
	}
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "bot"}, &e); st != 409 && st != 400 {
		t.Fatalf("the requesting client was asked: %d %v", st, e)
	}
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "nobody"}, nil); st != 409 {
		t.Fatalf("unknown reviewer: %d", st)
	}
	var made reviewResp
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "second"}, &made); st != 201 {
		t.Fatal(st)
	}
	if made.Review.State != store.ReviewRequested || made.Review.ReviewerName != "second" || made.Review.RequestedBy != "user:alice" {
		t.Fatalf("%+v", made)
	}
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "second"}, nil); st != 409 {
		t.Fatalf("asked twice: %d", st)
	}
	id := made.Review.ID

	// The reviewer sees it, others do not.
	var list struct{ Reviews []reviewItem }
	if st := second.do("GET", "/api/v1/reviews", nil, &list); st != 200 || len(list.Reviews) != 1 || list.Reviews[0].ID != id ||
		list.Reviews[0].Action != "hello" || list.Reviews[0].RunState != store.StatePendingApproval {
		t.Fatal(st, list)
	}
	if st := bot.do("GET", "/api/v1/reviews", nil, &list); st != 200 || len(list.Reviews) != 0 {
		t.Fatalf("the requester sees the review of another client: %d %+v", st, list)
	}
	if st := bot.do("GET", "/api/v1/reviews/"+id, nil, nil); st != 404 {
		t.Fatalf("another client read the review: %d", st)
	}
	if st := alice.do("GET", "/api/v1/reviews", nil, nil); st != 403 {
		t.Fatalf("a user session listed client reviews: %d", st)
	}
	noRight := en.bearer(en.client("plain", store.Permissions{Actions: []string{"hello"}}))
	if st := noRight.do("GET", "/api/v1/reviews", nil, nil); st != 403 {
		t.Fatalf("a client without the right: %d", st)
	}
	var detail struct {
		Review reviewItem     `json:"review"`
		Valid  bool           `json:"valid"`
		Run    map[string]any `json:"run"`
		Action map[string]any `json:"action"`
	}
	if st := second.do("GET", "/api/v1/reviews/"+id, nil, &detail); st != 200 || !detail.Valid || detail.Action == nil || detail.Run == nil {
		t.Fatal(st, detail)
	}
	run, _ := en.st.GetRun(t.Context(), rr.RunID)

	// Answers: wrong hashes, missing comment, bad result, someone else.
	good := map[string]any{"result": "failed", "comment": "writes to the wrong host", "code_hash": run.CodeHash, "params_hash": run.ParamsHash}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for kk, vv := range good {
			m[kk] = vv
		}
		m[k] = v
		return m
	}
	for name, body := range map[string]map[string]any{
		"no comment":   with("comment", " "),
		"bad result":   with("result", "maybe"),
		"other code":   with("code_hash", "x"+run.CodeHash),
		"other params": with("params_hash", "x"+run.ParamsHash),
		"no hash":      with("code_hash", ""),
		"long comment": with("comment", strings.Repeat("a", engine.MaxReviewComment+1)),
	} {
		if st := second.do("POST", "/api/v1/reviews/"+id, body, &e); st < 400 || st >= 500 {
			t.Errorf("%s: %d %v", name, st, e)
		}
	}
	if st := bot.do("POST", "/api/v1/reviews/"+id, good, nil); st != 404 {
		t.Fatalf("another client answered: %d", st)
	}
	var done reviewResp
	if st := second.do("POST", "/api/v1/reviews/"+id, good, &done); st != 200 || done.Review.State != store.ReviewFailed {
		t.Fatal(st, done)
	}
	if st := second.do("GET", "/api/v1/reviews", nil, &list); st != 200 || len(list.Reviews) != 0 {
		t.Fatalf("an answered review is still open: %+v", list)
	}
	if st := second.do("GET", "/api/v1/reviews?all=true", nil, &list); st != 200 || len(list.Reviews) != 1 || list.Reviews[0].State != store.ReviewFailed {
		t.Fatalf("all: %+v", list)
	}

	// The approver sees it, and approving needs the extra confirmation.
	var ad approvalDetail
	if st := alice.do("GET", "/api/v1/approvals/"+apID, nil, &ad); st != 200 || len(ad.Reviews) != 1 || !ad.Reviews[0].Valid || ad.Reviews[0].Comment != "writes to the wrong host" {
		t.Fatal(st, ad.Reviews)
	}
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, &e); st != 409 || !strings.Contains(fmt.Sprint(e["error"]), "writes to the wrong host") {
		t.Fatalf("approved over a failed review: %d %v", st, e)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Fatal("the run left pending_approval")
	}
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{"confirm_failed_review": true}, nil); st != 200 {
		t.Fatalf("confirmed approval: %d", st)
	}
	en.waitRun(rr.RunID)
	if es, _ := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "approved_despite_failed_review", Limit: 5}); len(es) != 1 {
		t.Fatalf("audit entries: %v", es)
	}
	// After the decision nothing can be answered any more.
	if st := second.do("POST", "/api/v1/reviews/"+id, with("result", "ok"), nil); st != 409 && st != 404 {
		t.Fatalf("answered after the run ran: %d", st)
	}
}

func TestReviewWebPages(t *testing.T) {
	en, _, second, rr, apID := reviewSetup(t)
	alice := webLogin(t, en, "alice")

	_, view := alice.page("/approvals/" + apID)
	if !strings.Contains(view, "Request review") || !strings.Contains(view, `value="`) {
		t.Fatal("the approval page offers no review request")
	}
	if st, _, _ := alice.form("/approvals/"+apID+"/reviews", url.Values{"reviewer": {"second"}}); st != 303 {
		t.Fatal(st)
	}
	var list struct{ Reviews []reviewItem }
	second.do("GET", "/api/v1/reviews", nil, &list)
	if len(list.Reviews) != 1 {
		t.Fatalf("%+v", list)
	}
	run, _ := en.st.GetRun(t.Context(), rr.RunID)
	second.do("POST", "/api/v1/reviews/"+list.Reviews[0].ID, map[string]any{"result": "failed", "comment": "<b>bad</b> idea", "code_hash": run.CodeHash, "params_hash": run.ParamsHash}, nil)

	_, view = alice.page("/approvals/" + apID)
	if !strings.Contains(view, "second") || !strings.Contains(view, "failed") || strings.Contains(view, "<b>bad</b>") {
		t.Fatalf("the approval page shows the review wrongly (the comment must be escaped)")
	}
	// A failed review: a page of its own first, then the approval.
	st, _, body := alice.form("/approvals/"+apID+"/approve", nil)
	if st != 200 || !strings.Contains(body, "A review failed") || !strings.Contains(body, "&lt;b&gt;bad&lt;/b&gt; idea") {
		t.Fatalf("no confirmation for a failed review: %d", st)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Fatal("ran before the confirmation")
	}
	st, loc, _ := alice.form("/approvals/"+apID+"/approve", url.Values{"confirm_review": {"failed"}})
	if st != 303 || !strings.HasPrefix(loc, "/runs/"+rr.RunID) {
		t.Fatal(st, loc)
	}
	en.waitRun(rr.RunID)

	// A viewer cannot ask for reviews.
	if st, _, _ := webLogin(t, en, "victor").form("/approvals/"+apID+"/reviews", url.Values{"reviewer": {"second"}}); st != 403 {
		t.Fatalf("viewer: %d", st)
	}
}

// A review that was asked about other code or parameters than the run now
// has is shown as invalid and does not stop the approval.
func TestInvalidReviewDoesNotCount(t *testing.T) {
	en, _, _, rr, apID := reviewSetup(t)
	alice := en.session("alice")
	c, err := en.st.ActiveClientByName(t.Context(), "second")
	if err != nil {
		t.Fatal(err)
	}
	v := &store.Review{ID: "stale", RunID: rr.RunID, ReviewerClientID: c.ID, CodeHash: "other", ParamsHash: "other", RequestedBy: "user:alice"}
	if err := en.st.CreateReview(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if err := en.st.DecideReview(t.Context(), "stale", store.ReviewFailed, "old finding"); err != nil {
		t.Fatal(err)
	}
	var ad approvalDetail
	alice.do("GET", "/api/v1/approvals/"+apID, nil, &ad)
	if len(ad.Reviews) != 1 || ad.Reviews[0].Valid {
		t.Fatalf("%+v", ad.Reviews)
	}
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatalf("an invalid failed review blocked the approval: %d", st)
	}
}
