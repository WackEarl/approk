package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// The vote of a user who is disabled afterwards does not count for a storage
// review either, and the three places that show the progress agree: the API
// answer, the review page and the approval inbox.
func TestMinApprovalsDisabledVoterOfAStorageReviewDoesNotCount(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	def := map[string]any{"id": "saved-y", "title": "Saved", "parts": []any{map[string]any{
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
	if st := alice.do("POST", "/api/v1/action-submissions/"+sub.ID+"/approve", map[string]any{}, nil); st != 200 {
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
		Given    int          `json:"approvals_given"`
		Required int          `json:"approvals_required"`
		Votes    []store.Vote `json:"votes"`
	}
	if st := adm.do("GET", "/api/v1/action-submissions/"+sub.ID, nil, &out); st != 200 || out.Given != 0 || out.Required != 2 || len(out.Votes) != 1 || out.Votes[0].Counts {
		t.Errorf("API answer: %d %+v (the vote of a disabled user must not count)", st, out)
	}
	if _, page := adm.page("/submissions/" + sub.ID); !strings.Contains(page, "0 of 2 approved") {
		t.Errorf("the review page counts the vote of a disabled user:\n%s", page)
	}
	var inbox struct{ Approvals []approvalItem }
	if st := adm.do("GET", "/api/v1/approvals", nil, &inbox); st != 200 || len(inbox.Approvals) != 1 || inbox.Approvals[0].Type != "action_submission" || inbox.Approvals[0].Given != 0 {
		t.Errorf("inbox: %d %+v", st, inbox)
	}
}
