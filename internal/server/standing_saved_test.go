package server

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// A saved action with a standing approval: with four eyes the page and the
// 409 point to a new storage review, not to a file the action does not have.
func TestStandingRestoreFourEyesOfASavedAction(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	def := map[string]any{"id": "saved-window", "title": "Saved window", "approval": "none",
		"approval_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"parts": []any{map[string]any{
			"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash",
			"code": "# --- a ---\necho saved", "test": map[string]any{"run": "true"}}}}
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAction: true}))
	var sub struct {
		ID string `json:"submission_id"`
	}
	if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
		t.Fatalf("submit: %d", st)
	}
	alice := en.session("alice")
	if st := alice.do("POST", "/api/v1/action-submissions/"+sub.ID+"/approve", map[string]any{}, nil); st != 200 {
		t.Fatalf("approve: %d", st)
	}
	if st := alice.do("POST", "/api/v1/actions/saved-window/standing/revoke", nil, nil); st != 200 {
		t.Fatalf("revoke: %d", st)
	}
	en.cfg.Approvals.MinApprovals = 2

	var e map[string]any
	if st := alice.do("POST", "/api/v1/actions/saved-window/standing/restore", nil, &e); st != 409 || !strings.Contains(fmt.Sprint(e), "a new storage review needs 2 approvals") || strings.Contains(fmt.Sprint(e), "in its file") {
		t.Fatalf("restore: %d %v", st, e)
	}
	if st, _, _ := alice.form("/actions/saved-window/standing", url.Values{"op": {"restore"}}); st != 409 {
		t.Fatalf("restore form: %d", st)
	}
	_, page := alice.page("/actions/saved-window")
	if !strings.Contains(page, "One person cannot restore it: approvals.min_approvals is 2") || !strings.Contains(page, "a new storage review") || strings.Contains(page, "edit its file") || strings.Contains(page, `value="restore"`) {
		t.Errorf("the action page of a saved action:\n%s", page)
	}
}
