package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/mcpfake"
	"github.com/WackEarl/approk/internal/store"
)

// The approval view spells out which tool an mcp part calls, on which
// server, with which arguments and expectation; secrets only by source.
// A request whose arguments the tool's schema refuses gets no approval.
// Not parallel: sets environment variables of the process.
func TestApprovalShowsMCPPlan(t *testing.T) {
	const token = "mcp-plan-token"
	f := mcpfake.New(token, mcpfake.Options{})
	t.Cleanup(f.Close)
	t.Setenv("APPROK_TEST_MCP_TOKEN", token)
	var opts envOptions
	opts.extraExecutors = func(t *testing.T, cfg *config.Config) map[string]executor.Executor {
		t.Helper()
		c := config.Executor{Type: "mcp", URL: f.URL + "/mcp",
			Headers: map[string]config.HTTPHeader{"Authorization": {Env: "APPROK_TEST_MCP_TOKEN", Prefix: "Bearer "}},
			Calls: map[string]config.MCPCall{
				"pause":  {Tool: "pause_backups", Arguments: map[string]any{"reason": "${reason}"}, Expect: config.MCPExpect{TextContains: "paused"}},
				"paused": {Tool: "backup_status", ReadOnly: true, Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "paused", Equals: true}}}},
			}}
		cfg.Executors["ops"] = c
		ex, err := executor.New("ops", c, executor.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]executor.Executor{"ops": ex}
	}
	p := action.Part{ID: "pause", Title: "Pause backups", Purpose: "maintenance", Category: action.Safe, Executor: "ops",
		Language: "mcp", Code: "call pause\n", Test: script("call paused")}
	en := newEnvWith(t, opts, action.Action{ID: "pause", Title: "Pause", Params: []action.Param{{Name: "reason", Type: "string", Required: true}}, Parts: []action.Part{p}})
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))

	var refused map[string]any
	if st := bot.do("POST", "/api/v1/actions/pause/runs", map[string]any{"params": map[string]any{"reason": strings.Repeat("x", 121)}}, &refused); st != 400 {
		t.Fatalf("schema violation: %d %v", st, refused)
	}
	if !strings.Contains(strings.Join(details(refused), " "), "do not match the input schema of tool pause_backups") {
		t.Fatalf("details %v", refused)
	}

	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/pause/runs", map[string]any{"params": map[string]any{"reason": "disk swap"}}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d", st)
	}
	alice := webLogin(t, en, "alice")
	_, page := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	for _, want := range []string{
		`Code will:`,
		`<li>call tool pause_backups on ` + f.URL + `/mcp with arguments {&#34;reason&#34;:&#34;${reason}&#34;}, headers Authorization: &lt;secret from env APPROK_TEST_MCP_TOKEN&gt;; expect no tool error, text contains &#34;paused&#34;</li>`,
		`Test will:`,
		`MCP server at ` + f.URL + `/mcp`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q", want)
		}
	}
	if strings.Contains(page, token) {
		t.Fatal("the approval page shows the token")
	}
	if c := f.Calls(); len(c) != 0 {
		t.Fatalf("tools called before the approval: %+v", c)
	}
}

func details(m map[string]any) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			out = append(out, t)
		case []any:
			for _, x := range t {
				walk(x)
			}
		case map[string]any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(m)
	return out
}
