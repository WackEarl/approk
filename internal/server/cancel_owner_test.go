package server

import (
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// A-C2: a client with the cancel permission may cancel only its own runs.
func TestClientWithCancelCannotCancelAnotherClientsRun(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	owner := en.bearer(en.client("owner", store.Permissions{Actions: []string{"*"}}))
	other := en.bearer(en.client("other", store.Permissions{Actions: []string{"*"}, Cancel: true, ReadAllRuns: true}))
	plain := en.bearer(en.client("plain", store.Permissions{Actions: []string{"*"}}))

	var run runResponse
	if st := owner.do("POST", "/api/v1/actions/mixed/runs", map[string]any{}, &run); st != 201 {
		t.Fatalf("request: %d", st)
	}
	state := func() string {
		r, err := en.st.GetRun(t.Context(), run.RunID)
		if err != nil {
			t.Fatal(err)
		}
		return r.State
	}
	// A client cannot see another client's run, so it is answered 404.
	if st := plain.do("POST", "/api/v1/runs/"+run.RunID+"/cancel", nil, nil); st != 404 && st != 403 {
		t.Errorf("client without cancel: %d, want 403 or 404", st)
	}
	// other can see the run (read_all_runs) but must not cancel it.
	if st := other.do("POST", "/api/v1/runs/"+run.RunID+"/cancel", nil, nil); st != 403 {
		t.Errorf("client with cancel cancelling another client's run: %d, want 403", st)
	}
	if s := state(); s != store.StatePendingApproval {
		t.Errorf("run is %s after refused cancels, want pending_approval", s)
	}
	// A viewer cannot cancel either.
	viewer := en.session("victor")
	if st := viewer.do("POST", "/api/v1/runs/"+run.RunID+"/cancel", nil, nil); st != 403 {
		t.Errorf("viewer cancel: %d, want 403", st)
	}
	// The owner of the run, with cancel, can.
	ownerCancel := en.bearer(en.client("owner2", store.Permissions{Actions: []string{"*"}, Cancel: true}))
	var own runResponse
	if st := ownerCancel.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"params": map[string]any{}}, &own); st != 201 {
		t.Fatalf("request: %d", st)
	}
	if st := ownerCancel.do("POST", "/api/v1/runs/"+own.RunID+"/cancel", nil, nil); st != 202 {
		t.Errorf("owner with cancel: %d, want 202", st)
	}
	if st := ownerCancel.do("POST", "/api/v1/runs/"+own.RunID+"/cancel", nil, nil); st != 409 {
		t.Errorf("cancel of a cancelled run: %d, want 409", st)
	}
}

// The same over MCP: approk_cancel_run of another client's run is an error
// and the run stays pending.
func TestMCPClientCannotCancelAnotherClientsRun(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	owner := en.bearer(en.client("owner", store.Permissions{Actions: []string{"*"}}))
	var run runResponse
	if st := owner.do("POST", "/api/v1/actions/mixed/runs", map[string]any{}, &run); st != 201 {
		t.Fatalf("request: %d", st)
	}
	other := en.mcp(en.client("other", store.Permissions{Actions: []string{"*"}, Cancel: true, ReadAllRuns: true}))
	if _, isErr, _ := call(t, other, "approk_cancel_run", map[string]any{"run_id": run.RunID}); !isErr {
		t.Error("MCP cancel of another client's run succeeded")
	}
	r, _ := en.st.GetRun(t.Context(), run.RunID)
	if r.State != store.StatePendingApproval {
		t.Errorf("run is %s, want pending_approval", r.State)
	}
}
