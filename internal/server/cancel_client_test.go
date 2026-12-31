package server

import (
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// I-CANCEL: a client that waits for an approval (for example a gateway that
// gives up after its own timeout or decides the request elsewhere) can
// withdraw its own pending run with POST /runs/{id}/cancel. Afterwards the
// approval is closed, so a late approval is refused and nothing runs.
func TestClientCancelsItsPendingRunAndALateApprovalIsRefused(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, Cancel: true}))
	var run runResponse
	if st := bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{}, &run); st != 201 && st != 202 && st != 200 {
		t.Fatalf("request: %d", st)
	}
	got, _ := en.st.GetRun(t.Context(), run.RunID)
	if got.State != store.StatePendingApproval {
		t.Fatalf("state %s, want pending_approval", got.State)
	}
	if st := bot.do("POST", "/api/v1/runs/"+run.RunID+"/cancel", nil, nil); st != 202 {
		t.Fatalf("cancel by the client: %d, want 202", st)
	}
	got, _ = en.st.GetRun(t.Context(), run.RunID)
	if got.State != store.StateCancelled {
		t.Fatalf("state after cancel %s, want cancelled", got.State)
	}
	ap, err := en.st.ApprovalByRun(t.Context(), run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	alice := en.session("alice")
	if st := alice.do("POST", "/api/v1/approvals/"+ap.ID+"/approve", map[string]any{}, nil); st < 400 {
		t.Errorf("approving a cancelled run: %d, want an error", st)
	}
	got, _ = en.st.GetRun(t.Context(), run.RunID)
	if got.State != store.StateCancelled {
		t.Errorf("state after the late approval %s, want cancelled", got.State)
	}
	// A second cancel of a finished run is a conflict, not an error of the server.
	if st := bot.do("POST", "/api/v1/runs/"+run.RunID+"/cancel", nil, nil); st != 409 {
		t.Errorf("cancel of a cancelled run: %d, want 409", st)
	}
}
