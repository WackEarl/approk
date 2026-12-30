package server

import (
	"fmt"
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
	t.Parallel()
	needLandlock(t)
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
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, nil); st != 409 {
		t.Fatalf("a second revoke: %d, want 409", st)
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
	t.Parallel()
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

// Only a person reads who revoked; a client sees that it was revoked and when.
// Restore takes the version the caller saw: another one is a conflict.
func TestStandingRevocationDetails(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	alice := en.session("alice")

	var out struct {
		Summary  actionSummary `json:"summary"`
		OpenRuns []openRun     `json:"open_runs"`
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, &out); st != 200 || out.Summary.RevokedBy != "user:alice" || out.OpenRuns == nil || len(out.OpenRuns) != 0 {
		t.Fatalf("revoke: %d %+v", st, out)
	}
	var one struct {
		Summary actionSummary `json:"summary"`
	}
	if st := bot.do("GET", "/api/v1/actions/auto", nil, &one); st != 200 || one.Summary.Standing != "revoked" || one.Summary.RevokedAt == nil || one.Summary.RevokedBy != "" {
		t.Fatalf("a client sees %d %+v", st, one.Summary)
	}
	var list struct {
		Actions []actionSummary `json:"actions"`
	}
	if st := bot.do("GET", "/api/v1/actions", nil, &list); st != 200 || len(list.Actions) == 0 {
		t.Fatalf("%d", st)
	}
	for _, a := range list.Actions {
		if a.RevokedBy != "" {
			t.Errorf("a client sees who revoked %s", a.ID)
		}
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/restore", map[string]any{"version": "not-the-version"}, nil); st != 409 {
		t.Fatalf("restore of another version: %d, want 409", st)
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/restore", map[string]any{"version": one.Summary.Version}, nil); st != 200 {
		t.Fatalf("restore of the version that was seen: %d", st)
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/restore", nil, nil); st != 409 {
		t.Fatalf("second restore: %d, want 409", st)
	}
	// The page form carries the version it showed.
	if st, _, _ := alice.form("/actions/auto/standing", url.Values{"op": {"revoke"}}); st != 303 {
		t.Fatalf("revoke form: %d", st)
	}
	if _, page := alice.page("/actions/auto"); !strings.Contains(page, `name="version" value="`+one.Summary.Version+`"`) {
		t.Errorf("the restore form does not carry the version:\n%s", page)
	}
	if st, _, _ := alice.form("/actions/auto/standing", url.Values{"op": {"restore"}, "version": {"old"}}); st != 409 {
		t.Fatalf("restore form with another version: %d, want 409", st)
	}
}

// A revocation does not stop a run that was queued before it: the answer and
// the action page name it and offer to cancel it.
func TestStandingRevocationNamesQueuedRuns(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	alice := en.session("alice")
	q := &store.Run{ID: "queued-run-1", ActionID: "auto", Kind: "fixed", ActionVersion: "v", Title: "Auto check", Category: "safe",
		ClientID: "c1", Params: map[string]string{}, ParamsHash: "ph", State: store.StateQueued, CodeHash: "ch", ArchivePath: t.TempDir(),
		Parts: []*store.RunPart{{Idx: 0, PartID: "check", Category: "safe", Executor: "local", State: "pending"}}}
	if err := en.st.CreateRun(t.Context(), q, nil); err != nil {
		t.Fatal(err)
	}
	var out struct {
		OpenRuns []openRun `json:"open_runs"`
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, &out); st != 200 || len(out.OpenRuns) != 1 || out.OpenRuns[0].ID != q.ID || out.OpenRuns[0].State != store.StateQueued {
		t.Fatalf("revoke: %d %+v", st, out)
	}
	_, page := alice.page("/actions/auto")
	if !strings.Contains(page, "Open runs") || !strings.Contains(page, `action="/runs/`+q.ID+`/cancel"`) {
		t.Errorf("the action page does not offer to cancel the queued run:\n%s", page)
	}
}

// With approvals.min_approvals 2 a person can revoke but not restore (409).
func TestStandingRestoreRefusedWithFourEyes(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	en.cfg.Approvals.MinApprovals = 2
	alice := en.session("alice")
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, nil); st != 200 {
		t.Fatalf("revoke: %d", st)
	}
	var e map[string]any
	if st := alice.do("POST", "/api/v1/actions/auto/standing/restore", nil, &e); st != 409 || !strings.Contains(fmt.Sprint(e), "min_approvals") {
		t.Fatalf("restore: %d %v", st, e)
	}
	// The action comes from a file: the message does not point to a storage review.
	if s := fmt.Sprint(e); !strings.Contains(s, "in its file") || strings.Contains(s, "storage review") {
		t.Errorf("the way out of a YAML action: %v", e)
	}
	if st, _, _ := alice.form("/actions/auto/standing", url.Values{"op": {"restore"}}); st != 409 {
		t.Fatalf("restore form: %d", st)
	}
	// The page does not offer a button that always ends in this 409.
	_, page := alice.page("/actions/auto")
	if strings.Contains(page, `value="restore"`) || !strings.Contains(page, "One person cannot restore it: approvals.min_approvals is 2") {
		t.Errorf("the action page offers the restore with four eyes:\n%s", page)
	}
	// With one approval the button is there.
	en.cfg.Approvals.MinApprovals = 1
	if _, page := alice.page("/actions/auto"); !strings.Contains(page, `value="restore"`) {
		t.Errorf("no restore button with min_approvals 1:\n%s", page)
	}
}
