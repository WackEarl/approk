package server

import (
	"net/url"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// requestHello asks for a run of the action hello with the given caller and
// returns the run and approval IDs.
func requestHello(t *testing.T, c *caller) (runID, apID string) {
	t.Helper()
	var rr runResponse
	if st := c.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr); st != 200 && st != 201 && st != 202 {
		t.Fatalf("request run: %d", st)
	}
	return rr.RunID, approvalID(t, rr.ApprovalURL)
}

// approvals.min_approvals 2: one approval leaves the run waiting, the page
// and the API say how many are in, the second user's approval starts it.
func TestMinApprovalsWebAndAPI(t *testing.T) {
	t.Parallel()
	needLandlock(t)
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	runID, apID := requestHello(t, bot)
	alice, adm := en.session("alice"), en.session("admin")

	// A client can never approve, with or without the second user.
	if st := bot.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 401 && st != 403 {
		t.Fatalf("client approve: %d", st)
	}

	var out struct {
		Approval store.Approval `json:"approval"`
	}
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, &out); st != 200 {
		t.Fatalf("first approval: %d", st)
	}
	if a := out.Approval; a.State != "pending" || a.Given != 1 || a.Required != 2 || len(a.Votes) != 1 || a.Votes[0].Username != "alice" {
		t.Fatalf("%+v", a)
	}
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 409 {
		t.Fatalf("the same user twice: %d, want 409", st)
	}
	if r, _ := en.st.GetRun(t.Context(), runID); r.State != store.StatePendingApproval {
		t.Fatalf("run %s after one approval", r.State)
	}

	// The inbox shows the progress; the client sees the state and the counts.
	var inbox struct {
		Approvals []approvalItem `json:"approvals"`
	}
	if st := adm.do("GET", "/api/v1/approvals", nil, &inbox); st != 200 || len(inbox.Approvals) != 1 || inbox.Approvals[0].Given != 1 || inbox.Approvals[0].Required != 2 {
		t.Fatalf("inbox %d %+v", st, inbox)
	}
	if _, page := adm.page("/"); !strings.Contains(page, "1 of 2 approved") {
		t.Errorf("the inbox page lacks the progress:\n%s", page)
	}
	var run map[string]any
	if st := bot.do("GET", "/api/v1/runs/"+runID, nil, &run); st != 200 {
		t.Fatalf("client reads run: %d", st)
	}
	if ap, _ := run["approval"].(map[string]any); ap["approvals_given"] != float64(1) || ap["approvals_required"] != float64(2) || ap["state"] != "pending" {
		t.Fatalf("approval as the client sees it: %v", ap)
	}

	// Alice's page says she approved and offers no decision; the admin's does.
	if _, page := alice.page("/approvals/" + apID); !strings.Contains(page, "You approved this run") || strings.Contains(page, `class="primary" form="approve"`) {
		t.Errorf("page of the user who approved:\n%s", page)
	}
	_, page := adm.page("/approvals/" + apID)
	if !strings.Contains(page, `class="primary" form="approve"`) || !strings.Contains(page, "1 of 2 approvals are in") || !strings.Contains(page, "alice: approve") {
		t.Errorf("page of the second approver:\n%s", page)
	}
	st, loc, body := adm.form("/approvals/"+apID+"/approve", url.Values{})
	if st != 303 || !strings.HasPrefix(loc, "/runs/"+runID) {
		t.Fatalf("second approval: %d %q %s", st, loc, body)
	}
	if r := en.waitRun(runID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
	ap, _ := en.st.GetApproval(t.Context(), apID)
	if ap.DecidedBy != "user:alice,user:admin" || ap.Given != 2 {
		t.Fatalf("%+v", ap)
	}
}

// The first approval in the UI keeps the person on the approval page.
func TestMinApprovalsWebRedirectAfterFirstApproval(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	_, apID := requestHello(t, bot)
	st, loc, body := en.session("alice").form("/approvals/"+apID+"/approve", url.Values{})
	if st != 303 || !strings.HasPrefix(loc, "/approvals/"+apID+"?msg=") {
		t.Fatalf("%d %q %s", st, loc, body)
	}
}

// Whoever requested a run cannot approve it when two approvals are needed,
// and the page does not offer it.
func TestMinApprovalsRequesterCannotApproveOwnRun(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	alice := en.session("alice")
	runID, apID := requestHello(t, alice)
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 403 {
		t.Fatalf("own run: %d, want 403", st)
	}
	if _, page := alice.page("/approvals/" + apID); !strings.Contains(page, "You requested this run") || strings.Contains(page, `class="primary" form="approve"`) {
		t.Errorf("page of the requester:\n%s", page)
	}
	if r, _ := en.st.GetRun(t.Context(), runID); r.State != store.StatePendingApproval {
		t.Fatalf("run %s", r.State)
	}
}

// A storage review shows its approvals and activates with the last one.
func TestMinApprovalsStorageReviewPage(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	def := map[string]any{"id": "saved-x", "title": "Saved", "parts": []any{map[string]any{
		"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash",
		"code": "# --- a ---\necho saved", "test": map[string]any{"run": "true"}}}}
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAction: true}))
	var sub struct {
		ID string `json:"submission_id"`
	}
	if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
		t.Fatalf("submit: %d", st)
	}
	alice, adm := en.session("alice"), en.session("admin")
	st, loc, body := alice.form("/submissions/"+sub.ID+"/approve", nil)
	if st != 303 || !strings.HasPrefix(loc, "/submissions/"+sub.ID) {
		t.Fatalf("first approval: %d %q %s", st, loc, body)
	}
	if v, _ := en.st.SavedVersionByID(t.Context(), sub.ID); v.State != store.VersionPending {
		t.Fatalf("state %s", v.State)
	}
	_, page := alice.page("/submissions/" + sub.ID)
	if !strings.Contains(page, "1 of 2 approved") || !strings.Contains(page, "You approved this version") {
		t.Errorf("page of the first approver:\n%s", page)
	}
	var out map[string]any
	if st := adm.do("GET", "/api/v1/action-submissions/"+sub.ID, nil, &out); st != 200 || out["approvals_given"] != float64(1) || out["approvals_required"] != float64(2) {
		t.Fatalf("api %d %v", st, out)
	}
	if st, loc, _ := adm.form("/submissions/"+sub.ID+"/approve", nil); st != 303 || loc != "/?msg=Action+saved." {
		t.Fatalf("second approval: %d %q", st, loc)
	}
	if v, _ := en.st.SavedVersionByID(t.Context(), sub.ID); v.State != store.VersionActive {
		t.Fatalf("state %s", v.State)
	}
}

// A vote of a user who is disabled afterwards does not count: the progress
// goes back, the page says so, and the next approval does not complete it.
func TestMinApprovalsDisabledVoterDoesNotCount(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	runID, apID := requestHello(t, bot)
	alice, adm := en.session("alice"), en.session("admin")
	if st := alice.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatalf("first approval: %d", st)
	}
	u, err := en.st.UserByName(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := en.st.SetUserDisabled(t.Context(), u.ID, true); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Approval store.Approval `json:"approval"`
	}
	if st := adm.do("GET", "/api/v1/approvals/"+apID, nil, &out); st != 200 || out.Approval.Given != 0 || len(out.Approval.Votes) != 1 || out.Approval.Votes[0].Counts {
		t.Fatalf("approval %d %+v", st, out.Approval)
	}
	if _, page := adm.page("/approvals/" + apID); !strings.Contains(page, "0 of 2 approved") || !strings.Contains(page, "does not count") {
		t.Errorf("the approval page does not say that the vote does not count:\n%s", page)
	}
	if st := adm.do("POST", "/api/v1/approvals/"+apID+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatalf("second approval: %d", st)
	}
	if r, _ := en.st.GetRun(t.Context(), runID); r.State != store.StatePendingApproval {
		t.Fatalf("run %s: one active approver started it", r.State)
	}
}
