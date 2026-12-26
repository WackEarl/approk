package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/mcpfake"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
	"gopkg.in/yaml.v3"
)

// A saved action with a default above 2^53 is read back with the version that
// was approved, and its scripts get exactly that default.
func TestLargeIntDefault(t *testing.T) {
	const want = "123456789012345678"
	en := newEnv(t, nil)
	b, err := yaml.Marshal(action.Action{ID: "by-id", Title: "By ID",
		Params: []action.Param{{Name: "id", Type: "int", Default: 123456789012345678}},
		Parts:  []action.Part{part("a", action.Safe, "expectenv APPROK_PARAM_ID "+want)}})
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := en.e.SubmitAction(t.Context(), bot, b)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	en.runByID(want)
}

// A version that an earlier release stored with the rounded default keeps its
// hash and runs with the value that was approved then.
func TestLargeIntDefaultOfAnOlderRelease(t *testing.T) {
	const want = "123456789012345680"
	en := newEnv(t, nil)
	a := action.Action{Kind: action.KindFixed, ID: "by-id", Title: "By ID",
		Params: []action.Param{{Name: "id", Type: "int"}},
		Parts:  []action.Part{part("a", action.Safe, "expectenv APPROK_PARAM_ID "+want)}}
	if _, err := action.Validate(&a, en.e.opts); err != nil {
		t.Fatal(err)
	}
	// Set after Validate, which refuses the float64 now.
	a.Params[0].Default = float64(123456789012345680)
	a.Version = action.Version(&a)
	def, err := json.Marshal(&a)
	if err != nil {
		t.Fatal(err)
	}
	v := &store.SavedVersion{ID: ulid.New(), ActionID: a.ID, Definition: string(def), CodeHash: action.CodeHash(&a),
		Version: a.Version, ExpiresAt: time.Now().Add(time.Hour)}
	if err := en.st.CreateSavedVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if err := en.st.ActivateSavedVersion(t.Context(), v.ID, "user:alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	en.runByID(want)
}

// runByID requests, approves and runs the saved action by-id without
// parameters and checks that its script got the default want.
func (en *env) runByID(want string) {
	en.t.Helper()
	c := en.e.Catalog()
	if c.Actions["by-id"] == nil {
		en.t.Fatalf("the saved action is not in the catalog: %v", loadedErr(c, "by-id"))
	}
	r := en.request("by-id", nil)
	if r.Params["id"] != want {
		en.t.Errorf("stored parameter %q, want %s", r.Params["id"], want)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		en.t.Fatal(err)
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		en.t.Fatalf("state %s: %s", r.State, r.Message)
	}
	if got := en.fake.Env("a.run")["APPROK_PARAM_ID"]; got != want {
		en.t.Errorf("the script got %q, want %s", got, want)
	}
}

// The number of a request is the one in the stored run, which the approver
// reads, and the one that the MCP server receives.
func TestLargeIntApprovedIsSent(t *testing.T) {
	const want = "123456789012345678"
	s := mcpfake.New("", mcpfake.Options{})
	t.Cleanup(s.Close)
	c := config.Executor{Type: "mcp", URL: s.URL + "/mcp", Calls: map[string]config.MCPCall{
		"record": {Tool: "record", Arguments: map[string]any{"id": "${id}", "amount": "${id}"}},
		"status": {Tool: "backup_status", ReadOnly: true},
	}}
	en := newEnv(t, func(cfg *config.Config) { cfg.Executors["ops"] = c })
	en.close()
	ex, err := executor.New("ops", c, executor.Options{})
	if err != nil {
		t.Fatal(err)
	}
	en.execs = map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake, "ops": ex}
	en.open()
	p := part("a", action.Safe, "")
	p.Executor, p.Language, p.Code, p.Test = "ops", "mcp", "call record\n", script("call status")
	en.addAction(action.Action{ID: "record", Title: "Record", Params: []action.Param{{Name: "id", Type: "int", Required: true}}, Parts: []action.Part{p}})

	r := en.request("record", map[string]any{"id": json.Number(want)})
	if r.State != store.StatePendingApproval || r.Params["id"] != want {
		t.Fatalf("state %s, stored parameter %q, want %s", r.State, r.Params["id"], want)
	}
	if n := len(s.Calls()); n != 0 {
		t.Fatalf("%d calls before the approval", n)
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("state %s: %s", r.State, r.Message)
	}
	bodies := s.CallBodies()
	if len(bodies) != 2 || !strings.Contains(bodies[0], `"arguments":{"amount":`+want+`,"id":`+want+"}") {
		t.Errorf("the server got %q, want id and amount %s", bodies, want)
	}
}
