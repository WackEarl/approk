package server

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

func windowAction(until time.Time) action.Action {
	a := auto()
	a.ApprovalUntil = until
	return a
}

// The window and its end show in the API and the pages; a person can revoke
// the standing approval and restore it, a client can do neither.
func TestStandingApprovalRevokeAndRestore(t *testing.T) {
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	tok := en.client("bot", store.Permissions{Actions: []string{"*"}})
	bot := en.bearer(tok)
	alice, viewer := en.session("alice"), en.session("victor")

	var one struct {
		Summary actionSummary `json:"summary"`
	}
	if st := bot.do("GET", "/api/v1/actions/auto", nil, &one); st != 200 || one.Summary.Standing != "active" || !one.Summary.NoApproval || one.Summary.ApprovalUntil == nil {
		t.Fatalf("%d %+v", st, one.Summary)
	}
	_, page := alice.page("/actions/auto")
	if !strings.Contains(page, "no approval until") || !strings.Contains(page, "Revoke: require approval now") {
		t.Errorf("action page:\n%s", page)
	}
	if _, list := alice.page("/actions"); !strings.Contains(list, "no approval until") {
		t.Errorf("list: %s", list)
	}

	for name, c := range map[string]*caller{"client": bot, "viewer": viewer} {
		if st := c.do("POST", "/api/v1/actions/auto/standing/revoke", nil, nil); st != 401 && st != 403 {
			t.Fatalf("%s revoked: %d", name, st)
		}
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/restore", nil, nil); st != 409 {
		t.Fatalf("restore without a revocation: %d, want 409", st)
	}
	var out struct {
		Summary actionSummary `json:"summary"`
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, &out); st != 200 || out.Summary.Standing != "revoked" || out.Summary.NoApproval || out.Summary.RevokedBy != "user:alice" {
		t.Fatalf("revoke: %d %+v", st, out.Summary)
	}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/auto/runs", map[string]any{}, &rr); st != 201 || rr.State != store.StatePendingApproval || rr.ApprovalURL == "" {
		t.Fatalf("a request after the revocation: %d %+v", st, rr)
	}
	_, page = alice.page("/actions/auto")
	if !strings.Contains(page, "approval required again: revoked by user:alice") || !strings.Contains(page, "Restore the standing approval") {
		t.Errorf("revoked page:\n%s", page)
	}
	if tl := toolNames(t, en.mcp(tok))["action_auto"]; tl == nil || !strings.Contains(tl.Description, "required (the standing approval revoked)") {
		t.Errorf("tool description: %+v", tl)
	}

	if st := alice.do("POST", "/api/v1/approvals/"+approvalID(t, rr.ApprovalURL)+"/deny", map[string]any{}, nil); st != 200 {
		t.Fatalf("deny: %d", st)
	}
	st, loc, body := alice.form("/actions/auto/standing", url.Values{"op": {"restore"}})
	if st != 303 || !strings.HasPrefix(loc, "/actions/auto") {
		t.Fatalf("restore: %d %q %s", st, loc, body)
	}
	var again runResponse
	if st := bot.do("POST", "/api/v1/actions/auto/runs", map[string]any{}, &again); st != 201 || again.ApprovalURL != "" {
		t.Fatalf("a request after the restore: %d %+v", st, again)
	}
	if r := en.waitRun(again.RunID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
	if st, _, _ := alice.form("/actions/auto/standing", url.Values{"op": {"nonsense"}}); st != 400 {
		t.Fatalf("unknown op: %d", st)
	}
}

// After approval_until the page and the API say that an approval is needed.
func TestStandingApprovalExpired(t *testing.T) {
	en := newEnv(t, windowAction(time.Now().Add(-time.Minute)))
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	alice := en.session("alice")
	var one struct {
		Summary actionSummary `json:"summary"`
	}
	if st := bot.do("GET", "/api/v1/actions/auto", nil, &one); st != 200 || one.Summary.Standing != "expired" || one.Summary.NoApproval || one.Summary.Approval != "none" {
		t.Fatalf("%d %+v", st, one.Summary)
	}
	_, page := alice.page("/actions/auto")
	if !strings.Contains(page, "approval required again: the window ended") || strings.Contains(page, "Revoke: require approval now") {
		t.Errorf("page:\n%s", page)
	}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/auto/runs", map[string]any{}, &rr); st != 201 || rr.State != store.StatePendingApproval {
		t.Fatalf("%d %+v", st, rr)
	}
}
