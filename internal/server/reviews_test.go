package server

import (
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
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
	t.Parallel()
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
	// The review carries the hash of the masked parameters (this action has no
	// secret one, so it is the same as Run.ParamsHash; the engine test has one
	// that is not).
	if made.Review.ParamsHash != store.ParamsViewHash(run.Params) || made.Review.CodeHash != run.CodeHash {
		t.Fatalf("hashes of the review %+v", made.Review)
	}

	// Answers: wrong hashes, missing comment, bad result, someone else.
	good := map[string]any{"result": "failed", "comment": "writes to the wrong host", "code_hash": made.Review.CodeHash, "params_hash": made.Review.ParamsHash}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		maps.Copy(m, good)
		m[k] = v
		return m
	}
	for name, body := range map[string]map[string]any{
		"no comment":   with("comment", " "),
		"bad result":   with("result", "maybe"),
		"other code":   with("code_hash", "x"+run.CodeHash),
		"other params": with("params_hash", "x"+made.Review.ParamsHash),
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
	t.Parallel()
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
	second.do("POST", "/api/v1/reviews/"+list.Reviews[0].ID, map[string]any{"result": "failed", "comment": "<b>bad</b> idea", "code_hash": list.Reviews[0].CodeHash, "params_hash": list.Reviews[0].ParamsHash}, nil)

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
	st, loc, _ := alice.form("/approvals/"+apID+"/approve", url.Values{"confirm_review": {confirmToken(t, body)}})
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
	t.Parallel()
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

var confirmReviewRe = regexp.MustCompile(`name="confirm_review" value="([0-9a-f]{32})"`)

// confirmToken is the value of the hidden field confirm_review of a page.
func confirmToken(t *testing.T, page string) string {
	t.Helper()
	m := confirmReviewRe.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no confirm_review field in the page:\n%s", page)
	}
	return m[1]
}

// answerFailed lets the client (by name) answer its review of the run as
// failed, with the hashes the review shows.
func answerFailed(t *testing.T, en *env, tok, runID, comment string) {
	t.Helper()
	c := en.bearer(tok)
	var list struct{ Reviews []reviewItem }
	if st := c.do("GET", "/api/v1/reviews", nil, &list); st != 200 {
		t.Fatal(st)
	}
	for _, v := range list.Reviews {
		if v.RunID == runID {
			if st := c.do("POST", "/api/v1/reviews/"+v.ID, map[string]any{"result": "failed", "comment": comment, "code_hash": v.CodeHash, "params_hash": v.ParamsHash}, nil); st != 200 {
				t.Fatalf("answer: %d", st)
			}
			return
		}
	}
	t.Fatalf("no review of %s in %+v", runID, list)
}

// With a failed review and an irreversible part the approver passes both
// pages, and the first confirmation covers only the reviews that were on the
// page: a failed review that arrives later brings the page again.
func TestReviewConfirmationAndIrreversibleStepInWeb(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	botTok := en.client("bot", store.Permissions{Actions: []string{"*"}})
	secondTok := en.client("second", store.Permissions{Review: true})
	thirdTok := en.client("third", store.Permissions{Review: true})
	var rr runResponse
	if st := en.bearer(botTok).do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr); st != 201 {
		t.Fatal(st)
	}
	apID := approvalID(t, rr.ApprovalURL)
	alice := webLogin(t, en, "alice")
	for _, name := range []string{"second", "third"} {
		if st, _, _ := alice.form("/approvals/"+apID+"/reviews", url.Values{"reviewer": {name}}); st != 303 {
			t.Fatalf("ask %s: %d", name, st)
		}
	}
	answerFailed(t, en, secondTok, rr.RunID, "first finding")
	cats := url.Values{"cat_probe": {"safe"}, "cat_tweak": {"reversible"}, "cat_wipe": {"irreversible"}}
	approve := func(extra ...string) (int, string, string) {
		v := url.Values{}
		maps.Copy(v, cats)
		for i := 0; i+1 < len(extra); i += 2 {
			v.Set(extra[i], extra[i+1])
		}
		return alice.form("/approvals/"+apID+"/approve", v)
	}
	pending := func() bool {
		r, _ := en.st.GetRun(t.Context(), rr.RunID)
		return r.State == store.StatePendingApproval
	}

	// Page 1: the failed review. Page 2: the irreversible part, which keeps the token.
	st, _, page1 := approve()
	if st != 200 || !strings.Contains(page1, "A review failed") || !strings.Contains(page1, "first finding") {
		t.Fatalf("page 1: %d", st)
	}
	token1 := confirmToken(t, page1)
	st, _, page2 := approve("confirm_review", token1)
	if st != 200 || !strings.Contains(page2, "Confirm irreversible changes") || confirmToken(t, page2) != token1 {
		t.Fatalf("page 2: %d", st)
	}
	if !pending() {
		t.Fatal("the run left pending_approval before the last confirmation")
	}

	// A second failed review arrives while the approver reads page 2.
	answerFailed(t, en, thirdTok, rr.RunID, "second finding")
	st, _, again := approve("confirm_review", token1, "confirm", "irreversible")
	if st != 200 || !strings.Contains(again, "A review failed") || !strings.Contains(again, "second finding") {
		t.Fatalf("a confirmation of the old reviews covered a new one: %d", st)
	}
	if !pending() {
		t.Fatal("approved with a confirmation that did not cover the new review")
	}
	token2 := confirmToken(t, again)
	if token2 == token1 {
		t.Fatal("the token did not change with the new review")
	}
	// A wrong token never counts.
	if st, _, body := approve("confirm_review", "00000000000000000000000000000000", "confirm", "irreversible"); st != 200 || !strings.Contains(body, "A review failed") || !pending() {
		t.Fatalf("a made-up token: %d", st)
	}
	if st, loc, _ := approve("confirm_review", token2, "confirm", "irreversible"); st != 303 || !strings.HasPrefix(loc, "/runs/"+rr.RunID) {
		t.Fatalf("approve with both confirmations: %d %q", st, loc)
	}
	en.waitRun(rr.RunID)
}

// addFailedReview asks the new client "second" for a review of the run and
// lets it fail the run, so that the approval page shows a review and still
// offers to ask another client ("third").
func addFailedReview(t *testing.T, en *env, runID, apID string) {
	t.Helper()
	tok := en.client("second", store.Permissions{Review: true})
	en.client("third", store.Permissions{Review: true})
	if st, _, _ := en.session("alice").form("/approvals/"+apID+"/reviews", url.Values{"reviewer": {"second"}}); st != 303 {
		t.Fatalf("ask for a review: %d", st)
	}
	answerFailed(t, en, tok, runID, "The second part changes more than the title says.")
}

// putReview stores a review of the run by the client with this name (created
// when it is new). A review that is not valid was asked about other code.
func putReview(t *testing.T, en *env, runID, client, state, comment string, valid bool) {
	t.Helper()
	c, err := en.st.ActiveClientByName(t.Context(), client)
	if err != nil {
		en.client(client, store.Permissions{Review: true})
		if c, err = en.st.ActiveClientByName(t.Context(), client); err != nil {
			t.Fatal(err)
		}
	}
	run, err := en.st.GetRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	v := &store.Review{ID: runID + "-" + client, RunID: runID, ReviewerClientID: c.ID, CodeHash: run.CodeHash, ParamsHash: store.ParamsViewHash(run.Params), RequestedBy: "user:alice"}
	if !valid {
		v.CodeHash = "other"
	}
	if err := en.st.CreateReview(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if state != store.ReviewRequested {
		if err := en.st.DecideReview(t.Context(), v.ID, state, comment); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReviewStatus(t *testing.T) {
	t.Parallel()
	rev := func(name, state string, valid bool) reviewEntry {
		v := reviewEntry{ReviewerName: name, State: state, Valid: valid}
		if state == store.ReviewFailed {
			v.Comment = "comment of " + name
		}
		return v
	}
	okA, okB := rev("a", store.ReviewOK, true), rev("b", store.ReviewOK, true)
	failedA, failedB := rev("a", store.ReviewFailed, true), rev("b", store.ReviewFailed, true)
	openA := rev("a", store.ReviewRequested, true)
	for _, c := range []struct {
		name    string
		reviews []reviewEntry
		want    *reviewStatus
	}{
		{"none", nil, nil},
		{"failed", []reviewEntry{failedA}, &reviewStatus{Class: "failed", Head: "Review: failed", Extra: "by a", Badge: "review: failed", Link: "Read review", Comment: "comment of a"}},
		{"requested", []reviewEntry{openA}, &reviewStatus{Class: "queued", Head: "Review: no answer yet", Extra: "asked a", Badge: "review: no answer yet", Link: "Show details"}},
		{"invalid ok", []reviewEntry{rev("a", store.ReviewOK, false)}, &reviewStatus{Class: "stale", Head: "Review: invalid", Extra: "the run is not what was reviewed", Badge: "review: invalid", Link: "Read review"}},
		{"invalid requested", []reviewEntry{rev("a", store.ReviewRequested, false)}, &reviewStatus{Class: "stale", Head: "Review: invalid", Extra: "the run is not what was reviewed", Badge: "review: invalid", Link: "Show details"}},
		{"ok", []reviewEntry{okA}, &reviewStatus{Class: "succeeded", Head: "Review: ok", Extra: "by a", Badge: "review: ok", Link: "Read review", OK: true}},
		{"failed and ok", []reviewEntry{okA, failedB}, &reviewStatus{Class: "failed", Head: "Reviews: 1 of 2 failed", Extra: "1 failed, 1 ok", Badge: "reviews: 1 of 2 failed", Link: "Read reviews", Comment: "comment of b"}},
		{"two failed", []reviewEntry{failedA, failedB}, &reviewStatus{Class: "failed", Head: "Reviews: 2 of 2 failed", Extra: "2 failed", Badge: "reviews: 2 of 2 failed", Link: "Read reviews", Comment: "comment of a"}},
		{"requested and ok", []reviewEntry{openA, okB}, &reviewStatus{Class: "queued", Head: "Reviews: 1 of 2 answered", Extra: "1 no answer yet, 1 ok", Badge: "reviews: 1 of 2 answered", Link: "Read reviews"}},
		{"two requested", []reviewEntry{openA, openA}, &reviewStatus{Class: "queued", Head: "Reviews: 0 of 2 answered", Extra: "2 no answer yet", Badge: "reviews: 0 of 2 answered", Link: "Show details"}},
		{"requested and invalid", []reviewEntry{openA, rev("b", store.ReviewOK, false)}, &reviewStatus{Class: "queued", Head: "Reviews: 0 of 2 answered", Extra: "1 no answer yet, 1 invalid", Badge: "reviews: 0 of 2 answered", Link: "Read reviews"}},
		{"invalid and ok", []reviewEntry{rev("a", store.ReviewOK, false), okB}, &reviewStatus{Class: "stale", Head: "Reviews: 1 of 2 invalid", Extra: "1 invalid, 1 ok", Badge: "reviews: 1 of 2 invalid", Link: "Read reviews"}},
		{"failed and requested", []reviewEntry{openA, failedB}, &reviewStatus{Class: "failed", Head: "Reviews: 1 of 2 failed", Extra: "1 failed, 1 no answer yet", Badge: "reviews: 1 of 2 failed", Link: "Read reviews", Comment: "comment of b"}},
		{"invalid failed and ok", []reviewEntry{rev("a", store.ReviewFailed, false), okB}, &reviewStatus{Class: "stale", Head: "Reviews: 1 of 2 invalid", Extra: "1 invalid, 1 ok", Badge: "reviews: 1 of 2 invalid", Link: "Read reviews"}},
		{"two ok", []reviewEntry{okA, okB}, &reviewStatus{Class: "succeeded", Head: "Reviews: 2 of 2 ok", Extra: "2 ok", Badge: "reviews: 2 of 2 ok", Link: "Read reviews", OK: true}},
		{"no name", []reviewEntry{rev("", store.ReviewOK, true)}, &reviewStatus{Class: "succeeded", Head: "Review: ok", Badge: "review: ok", Link: "Read review", OK: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := newReviewStatus(c.reviews); !reflect.DeepEqual(got, c.want) {
				t.Errorf("got  %+v\nwant %+v", got, c.want)
			}
		})
	}
}

// The approval page says what the reviews say under the title, in every state
// and for everybody, and again at the buttons while not everything is ok.
func TestReviewStatusOnApprovalPage(t *testing.T) {
	t.Parallel()
	const upper, lower = `<div class="reviewbox `, `<a class="reviewbox reviewlink `
	// bar is the decision bar of the page, up to the button Deny.
	bar := func(t *testing.T, page string) string {
		t.Helper()
		_, rest, ok := strings.Cut(page, `class="actionbar"`)
		if !ok {
			t.Fatal("no decision bar")
		}
		rest, _, _ = strings.Cut(rest, ">Deny<")
		return rest
	}
	for _, c := range []struct {
		name, state string
		valid       bool
		class, head string
		extra, link string
		atButtons   bool
	}{
		{"failed", store.ReviewFailed, true, "failed", "Review: failed", "by second", "Read review", true},
		{"requested", store.ReviewRequested, true, "queued", "Review: no answer yet", "asked second", "Show details", true},
		{"invalid", store.ReviewOK, false, "stale", "Review: invalid", "the run is not what was reviewed", "Read review", true},
		{"ok", store.ReviewOK, true, "succeeded", "Review: ok", "by second", "Read review", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			en, _, _, rr, apID := reviewSetup(t)
			alice, victor := webLogin(t, en, "alice"), webLogin(t, en, "victor")
			_, page := alice.page("/approvals/" + apID)
			lacks(t, page, upper, lower)

			putReview(t, en, rr.RunID, "second", c.state, "<b>bad</b> \u202eidea", c.valid)
			head := `</svg>` + c.head + `</span>`
			line := `<a class="reviewlink" href="#reviews"><span class="go">` + c.link + `</span></a>`
			by := `<p class="muted reviewby">` + c.extra + `</p>`
			_, page = alice.page("/approvals/" + apID)
			inOrder(t, page, `<h1>`, `<dt>Status</dt>`, upper+c.class+`"`, head, by, line, `<h2 class="section">Parts</h2>`, `<h2 class="section" id="reviews">`)
			if c.atButtons {
				contains(t, bar(t, page), lower+c.class+`" href="#reviews"><span class="state `+c.class+`">`+c.head+`</span> <span class="go">`+c.link+`</span></a>`)
			} else {
				lacks(t, page, lower)
			}
			const comment = `<p class="reviewcomment">&lt;b&gt;bad&lt;/b&gt; &lt;U&#43;202E&gt;idea</p>`
			if c.state == store.ReviewFailed {
				contains(t, page, comment)
			} else {
				lacks(t, page, "reviewcomment")
			}
			lacks(t, page, "<b>bad</b>")

			// A viewer cannot decide, and after the decision nobody can.
			_, page = victor.page("/approvals/" + apID)
			contains(t, page, head, line)
			lacks(t, page, lower)
			if st := en.session("alice").do("POST", "/api/v1/approvals/"+apID+"/deny", map[string]any{}, nil); st != 200 {
				t.Fatalf("deny: %d", st)
			}
			_, page = alice.page("/approvals/" + apID)
			contains(t, page, head, line)
			lacks(t, page, lower)
		})
	}
}

// The warnings and the review card stand below the status, in this order, and
// the reason follows them.
func TestReviewStatusBelowStatusAndWarnings(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("runner", store.Permissions{SubmitAdhoc: true}))
	run := deploy(1, "order")
	part := run["parts"].([]any)[0].(map[string]any)
	part["code"] = part["code"].(string) + "rm -rf ./old\n"
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", run, &rr); st != 201 {
		t.Fatal(st)
	}
	putReview(t, en, rr.RunID, "second", store.ReviewFailed, "no", true)
	_, page := en.session("alice").page("/approvals/" + approvalID(t, rr.ApprovalURL))
	inOrder(t, page, `<dt>Status</dt>`, `</dl>`, `<div class="warn warnbox">`, `<div class="reviewbox failed">`, `<p class="reviewcomment">no</p>`, `<h2 class="section">Parts</h2>`)
}
