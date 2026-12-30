package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// Above 2^53 a float64 cannot hold every integer: read as one, largeInt
// becomes 123456789012345680, and so does nextInt.
const (
	largeInt = "123456789012345678"
	nextInt  = "123456789012345679"
)

func largeIntAction() action.Action {
	return action.Action{ID: "by-id", Title: "By ID",
		Params: []action.Param{
			{Name: "id", Type: "int", Required: true},
			{Name: "ref", Type: "int", Default: 123456789012345678},
		},
		Parts: []action.Part{part("a", action.Safe, "true")}}
}

func (en *env) runs() []*store.Run {
	en.t.Helper()
	rs, err := en.st.ListRuns(en.t.Context(), store.RunFilter{Limit: 100})
	if err != nil {
		en.t.Fatal(err)
	}
	return rs
}

// The integer of a request is the one that is stored and that the approver
// reads, whichever way the request came in.
func TestLargeIntIsStoredAndShown(t *testing.T) {
	t.Parallel()
	rest := func(params string) func(*testing.T, *env) string {
		return func(t *testing.T, en *env) string {
			t.Helper()
			var rr runResponse
			if st := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}})).do("POST", "/api/v1/actions/by-id/runs", []byte(params), &rr); st != 202 && st != 201 {
				t.Fatalf("request: %d", st)
			}
			return approvalID(t, rr.ApprovalURL)
		}
	}
	overMCP := func(tool, args string) func(*testing.T, *env) string {
		return func(t *testing.T, en *env) string {
			t.Helper()
			out, isErr, text := call(t, en.mcp(en.client("bot", store.Permissions{Actions: []string{"*"}})), tool, json.RawMessage(args))
			if isErr {
				t.Fatal(text)
			}
			return approvalID(t, out["approval_url"].(string))
		}
	}
	for _, tc := range []struct {
		name    string
		request func(*testing.T, *env) string // returns the approval ID
	}{
		{"REST number", rest(`{"params":{"id":` + largeInt + `}}`)},
		{"REST string", rest(`{"params":{"id":"` + largeInt + `"}}`)},
		{"MCP number", overMCP("approk_run_action", `{"action":"by-id","params":{"id":`+largeInt+`}}`)},
		{"MCP string", overMCP("approk_run_action", `{"action":"by-id","params":{"id":"`+largeInt+`"}}`)},
		{"MCP action tool", overMCP("action_by-id", `{"params":{"id":`+largeInt+`}}`)},
		{"web form", func(t *testing.T, en *env) string {
			t.Helper()
			st, loc, body := webLogin(t, en, "alice").form("/actions/by-id/run", url.Values{"p_id": {largeInt}, "p_ref": {largeInt}})
			if st != 303 {
				t.Fatalf("form: %d %s", st, body)
			}
			loc, _, _ = strings.Cut(loc, "?")
			return approvalID(t, loc)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, largeIntAction())
			id := tc.request(t, en)
			rs := en.runs()
			if len(rs) != 1 || rs[0].Params["id"] != largeInt || rs[0].Params["ref"] != largeInt {
				t.Fatalf("stored runs %+v, want one with id and ref %s", rs, largeInt)
			}
			_, page := webLogin(t, en, "alice").page("/approvals/" + id)
			if n := strings.Count(page, largeInt); n < 2 {
				t.Errorf("the approval page shows %s %d times, want it for id and ref", largeInt, n)
			}
			if strings.Contains(page, "123456789012345680") {
				t.Error("the approval page shows the rounded number")
			}
		})
	}
}

// Two IDs that differ only in the last digit are two requests, and the same
// ID as a number and as a string is one.
func TestLargeIntRequestsAreNotMerged(t *testing.T) {
	t.Parallel()
	en := newEnv(t, largeIntAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	request := func(id string) string {
		t.Helper()
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/by-id/runs", []byte(`{"params":{"id":`+id+`}}`), &rr); st >= 300 {
			t.Fatalf("request %s: %d", id, st)
		}
		return rr.RunID
	}
	first, second := request(largeInt), request(nextInt)
	if first == second {
		t.Fatalf("%s and %s are the same run %s", largeInt, nextInt, first)
	}
	if again := request(`"` + largeInt + `"`); again != first {
		t.Errorf("%s as a string is run %s, want the open run %s", largeInt, again, first)
	}
}

func TestLargeIntOutOfRangeIsRefused(t *testing.T) {
	t.Parallel()
	const tooLarge = "9223372036854775808"
	const want = "must be between -9223372036854775808 and 9223372036854775807"
	en := newEnv(t, largeIntAction())
	tok := en.client("bot", store.Permissions{Actions: []string{"*"}})
	for _, v := range []string{tooLarge, `"` + tooLarge + `"`} {
		var refused map[string]any
		if st := en.bearer(tok).do("POST", "/api/v1/actions/by-id/runs", []byte(`{"params":{"id":`+v+`}}`), &refused); st != 400 || !strings.Contains(fmt.Sprint(refused), want) {
			t.Errorf("REST %s: %d %v", v, st, refused)
		}
		if _, isErr, text := call(t, en.mcp(tok), "approk_run_action", json.RawMessage(`{"action":"by-id","params":{"id":`+v+`}}`)); !isErr || !strings.Contains(text, want) {
			t.Errorf("MCP %s: isError %v, %s", v, isErr, text)
		}
	}
	if st, _, body := webLogin(t, en, "alice").form("/actions/by-id/run", url.Values{"p_id": {tooLarge}}); st != 400 || !strings.Contains(body, want) {
		t.Errorf("web form: %d", st)
	}
	if rs := en.runs(); len(rs) != 0 {
		t.Errorf("%d runs were created", len(rs))
	}
}

// The structured result of a tool is the same JSON as its text.
func TestLargeIntInToolResult(t *testing.T) {
	t.Parallel()
	en := newEnv(t, largeIntAction())
	res, err := en.mcp(en.client("bot", store.Permissions{Actions: []string{"*"}})).CallTool(context.Background(), &mcp.CallToolParams{Name: "approk_list_actions"})
	if err != nil {
		t.Fatal(err)
	}
	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"default":` + largeInt; !strings.Contains(string(structured), want) {
		t.Errorf("structured content lacks %s: %s", want, structured)
	}
	if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, `"default": `+largeInt) {
		t.Errorf("text lacks the default %s: %s", largeInt, text)
	}
}
