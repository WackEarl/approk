package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// #532: a run that its client withdraws before anyone decided is cancelled,
// and so is its approval. Nobody denied it: the API, MCP, the inbox and both
// pages must not say so.
func TestCancelledRunApprovalIsNotDenied(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, Cancel: true}))
	var run runResponse
	if st := bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{}, &run); st != 201 && st != 202 && st != 200 {
		t.Fatalf("request: %d", st)
	}
	ap, err := en.st.ApprovalByRun(t.Context(), run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	alice := en.session("alice")
	list := func() int {
		var l struct {
			Approvals []struct {
				ID string `json:"id"`
			} `json:"approvals"`
		}
		if st := alice.do("GET", "/api/v1/approvals", nil, &l); st != 200 {
			t.Fatalf("list: %d", st)
		}
		return len(l.Approvals)
	}
	if n := list(); n != 1 {
		t.Fatalf("inbox before the cancel has %d approvals, want 1", n)
	}

	if st := bot.do("POST", "/api/v1/runs/"+run.RunID+"/cancel", nil, nil); st != 202 {
		t.Fatalf("cancel: %d, want 202", st)
	}

	// REST.
	var detail struct {
		Approval struct {
			State     string `json:"state"`
			DecidedBy string `json:"decided_by"`
			Comment   string `json:"comment"`
		} `json:"approval"`
	}
	if st := alice.do("GET", "/api/v1/approvals/"+ap.ID, nil, &detail); st != 200 || detail.Approval.State != "cancelled" {
		t.Errorf("GET approval: %d state %q, want 200 cancelled", st, detail.Approval.State)
	}
	if got := detail.Approval; got.DecidedBy != "client:bot" || got.Comment != "cancelled by client:bot" {
		t.Errorf("decided_by %q, comment %q", got.DecidedBy, got.Comment)
	}
	// The inbox does not list it any more.
	if n := list(); n != 0 {
		t.Errorf("inbox after the cancel has %d approvals, want 0", n)
	}

	// MCP.
	cs := en.mcp(en.client("mcpbot", store.Permissions{Actions: []string{"*"}}))
	id2 := func() string {
		out, isErr, text := call(t, cs, "approk_run_action", map[string]any{"action": "mixed", "reason": "mcp"})
		if isErr {
			t.Fatal(text)
		}
		return out["run_id"].(string)
	}()
	if err := en.e.Cancel(t.Context(), id2, "client:mcpbot"); err != nil {
		t.Fatal(err)
	}
	out, isErr, text := call(t, cs, "approk_get_approval", map[string]any{"run_id": id2})
	if a, _ := out["approval"].(map[string]any); isErr || a == nil || a["state"] != "cancelled" {
		t.Errorf("approk_get_approval: %v %s, want approval.state cancelled", isErr, text)
	}

	// Pages.
	st, page := alice.page("/approvals/" + ap.ID)
	if st != 200 {
		t.Fatalf("approval page: %d", st)
	}
	if !strings.Contains(page, "Nobody denied it") || !strings.Contains(page, `class="state cancelled"`) {
		t.Errorf("approval page lacks the cancelled status and the line that nobody denied it")
	}
	if strings.Contains(page, "· denied") || strings.Contains(page, "· cancelled") || strings.Contains(page, ">denied<") {
		t.Errorf("approval page names the state twice or says denied")
	}
	st, page = alice.page("/runs/" + run.RunID)
	if st != 200 {
		t.Fatalf("run page: %d", st)
	}
	if !strings.Contains(page, ">cancelled</a>") || strings.Contains(page, ">denied<") || strings.Contains(page, "denied by") {
		t.Errorf("run page does not show the approval as cancelled")
	}
}

// The refusal of a late approval of a withdrawn run names the state.
func TestLateApprovalOfACancelledRunIsRefusedAsCancelled(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, Cancel: true}))
	var run runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{}, &run)
	ap, err := en.st.ApprovalByRun(t.Context(), run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if st := bot.do("POST", "/api/v1/runs/"+run.RunID+"/cancel", nil, nil); st != 202 {
		t.Fatalf("cancel: %d", st)
	}
	var e map[string]any
	st := en.session("alice").do("POST", "/api/v1/approvals/"+ap.ID+"/approve", map[string]any{}, &e)
	raw, _ := json.Marshal(e)
	body := strings.ToLower(string(raw))
	if st != 409 || !strings.Contains(body, "approval is cancelled") || strings.Contains(body, "denied") {
		t.Errorf("late approval: %d %s, want 409 that says the approval is cancelled", st, body)
	}
}
