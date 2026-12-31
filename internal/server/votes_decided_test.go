package server

import (
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// Only an open storage review leaves out the vote of a user who is no active
// approver any more. After the decision the votes are history: the answer
// counts every approval that was given.
func TestMinApprovalsDecidedStorageReviewKeepsItsCount(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.cfg.Approvals.MinApprovals = 2
	def := map[string]any{"id": "saved-z", "title": "Saved", "parts": []any{map[string]any{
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
	for _, s := range []*caller{alice, adm} {
		if st := s.do("POST", "/api/v1/action-submissions/"+sub.ID+"/approve", map[string]any{}, nil); st != 200 {
			t.Fatalf("approval: %d", st)
		}
	}
	u, err := en.st.UserByName(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := en.st.SetUserDisabled(t.Context(), u.ID, true); err != nil {
		t.Fatal(err)
	}

	var out struct {
		Submission struct {
			State string `json:"state"`
		} `json:"submission"`
		Given    int `json:"approvals_given"`
		Required int `json:"approvals_required"`
	}
	if st := adm.do("GET", "/api/v1/action-submissions/"+sub.ID, nil, &out); st != 200 || out.Submission.State != store.VersionActive || out.Given != 2 || out.Required != 2 {
		t.Errorf("decided review: %d %+v (both approvals were given and count in the history)", st, out)
	}
}
