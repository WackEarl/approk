package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

const secretDefault = "d3fault-value-729"

// secretDefaultParams are the parameters of the test action. Its code does not
// contain the value, so an answer can be searched for it as a whole.
func secretDefaultParams() []action.Param {
	return []action.Param{
		{Name: "token", Type: "string", Secret: true, Default: secretDefault},
		{Name: "flag", Type: "bool", Secret: true, Default: false},
		{Name: "count", Type: "int", Secret: true, Default: 0},
		{Name: "none", Type: "string", Secret: true},
		{Name: "open", Type: "string", Default: "visible"},
	}
}

// checkDefinition checks one whole answer: the definition is under key.
func checkDefinition(t *testing.T, way, body, key string) {
	t.Helper()
	if strings.Contains(body, secretDefault) {
		t.Errorf("%s: the answer has the value", way)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%s: %v: %s", way, err, body)
	}
	var def struct{ Params []map[string]any }
	if err := json.Unmarshal(out[key], &def); err != nil {
		t.Fatalf("%s: %v: %s", way, err, body)
	}
	got := map[any]any{}
	for _, p := range def.Params {
		if v, ok := p["default"]; ok {
			got[p["name"]] = v
		}
	}
	want := map[any]any{"token": "***", "flag": "***", "count": "***", "open": "visible"}
	if len(def.Params) != 5 || len(got) != len(want) {
		t.Errorf("%s: %d parameters, defaults %v", way, len(def.Params), got)
	}
	for name, v := range want {
		if got[name] != v {
			t.Errorf("%s: default of %v is %v, want %v", way, name, got[name], v)
		}
	}
}

func get(t *testing.T, c *caller, path string) string {
	t.Helper()
	resp := c.req("GET", path, nil, "")
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d %v %s", path, resp.StatusCode, err, b)
	}
	return string(b)
}

func TestSecretDefaultOutput(t *testing.T) {
	t.Parallel()
	en := newEnv(t, action.Action{ID: "keyed", Title: "Keyed", Params: secretDefaultParams(),
		Parts: []action.Part{part("a", action.Safe, "true")}})
	botTok := en.client("bot", store.Permissions{Actions: []string{"keyed"}})
	secondTok := en.client("second", store.Permissions{Review: true})
	bot, second, alice := en.bearer(botTok), en.bearer(secondTok), en.session("alice")
	before := en.e.Catalog().Actions["keyed"]
	version, hash := before.Version, action.CodeHash(before)

	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/keyed/runs", map[string]any{"reason": "test"}, &rr); st != 201 {
		t.Fatal(st)
	}
	var made reviewResp
	if st := alice.do("POST", "/api/v1/runs/"+rr.RunID+"/reviews", map[string]any{"reviewer": "second"}, &made); st != 201 {
		t.Fatal(st)
	}
	sub := storeVersion(t, en, "waiting", false, func(a *action.Action) { a.Params = secretDefaultParams() })

	checkDefinition(t, "action", get(t, bot, "/api/v1/actions/keyed"), "definition")
	checkDefinition(t, "review", get(t, second, "/api/v1/reviews/"+made.Review.ID), "action")
	res, err := en.mcp(secondTok).CallTool(t.Context(), &mcp.CallToolParams{Name: "approk_get_review", Arguments: map[string]any{"review_id": made.Review.ID}})
	if err != nil || res.IsError {
		t.Fatal(err, res)
	}
	whole, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(whole), secretDefault) {
		t.Error("approk_get_review: the result has the value")
	}
	checkDefinition(t, "approk_get_review", res.Content[0].(*mcp.TextContent).Text, "action")
	checkDefinition(t, "submission", get(t, alice, "/api/v1/action-submissions/"+sub.ID), "definition")
	checkDefinition(t, "approval", get(t, alice, "/api/v1/approvals/"+approvalID(t, rr.ApprovalURL)), "action")

	after := en.e.Catalog().Actions["keyed"]
	for _, p := range after.Params {
		if p.Name == "token" && p.Default != secretDefault {
			t.Errorf("the catalog has the default %v", p.Default)
		}
	}
	if after.Version != version || action.CodeHash(after) != hash {
		t.Error("version or code hash changed")
	}
}
