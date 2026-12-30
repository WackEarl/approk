package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/store"
)

func submissionYAML(id, extra string) string {
	return "id: " + id + "\ntitle: Submitted\n" + extra + `
parts:
  - id: a
    title: a
    purpose: p
    category: safe
    executor: local
    language: bash
    code: echo hi
`
}

// A definition with a value that JSON cannot hold is refused like any other
// invalid definition. Over MCP it used to end the whole process.
func TestSubmitNonFinite(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("bot", store.Permissions{SubmitAction: true})
	bot, cs := en.bearer(tok), en.mcp(tok)
	type refusal struct {
		Code    string   `json:"code"`
		Details []string `json:"details"`
	}
	var other refusal
	otherStatus := bot.do("POST", "/api/v1/action-submissions", []byte(submissionYAML("other", "approval: sometimes")), &other)
	if otherStatus != http.StatusBadRequest || other.Code != "validation_failed" {
		t.Fatalf("another invalid definition: %d %+v", otherStatus, other)
	}

	for _, tc := range []struct{ id, extra, want string }{
		{"nan", "params: [{name: n, type: number, min: .nan}]", `parameter "n": min must be a finite number`},
		{"until", "approval: none\napproval_until: 2099-01-01T00:00:00+24:00", "approval_until: time zone offset must be less than 24 hours"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			def := submissionYAML(tc.id, tc.extra)
			if _, isErr, text := call(t, cs, "approk_submit_action", map[string]any{"definition": def}); !isErr || text != "validation_failed: validation failed: "+tc.want {
				t.Errorf("MCP: isError %v, %q, want the problem %q", isErr, text, tc.want)
			}
			var got refusal
			if st := bot.do("POST", "/api/v1/action-submissions", []byte(def), &got); st != otherStatus || got.Code != other.Code || !slices.Equal(got.Details, []string{tc.want}) {
				t.Errorf("REST: %d %+v, want %d %s with the problem %q", st, got, otherStatus, other.Code, tc.want)
			}
			if vs, err := en.st.SavedVersionsOf(t.Context(), tc.id); err != nil || len(vs) != 0 {
				t.Errorf("%d versions are stored (%v), want none", len(vs), err)
			}

			// The same server still takes valid definitions.
			if out, isErr, text := call(t, cs, "approk_submit_action", map[string]any{"definition": submissionYAML(tc.id+"-mcp", "")}); isErr || out["state"] != store.VersionPending {
				t.Errorf("valid definition over MCP: isError %v, %s", isErr, text)
			}
			if st := bot.do("POST", "/api/v1/action-submissions", []byte(submissionYAML(tc.id+"-rest", "")), nil); st != http.StatusCreated {
				t.Errorf("valid definition over REST: %d, want %d", st, http.StatusCreated)
			}
			for _, id := range []string{tc.id + "-mcp", tc.id + "-rest"} {
				if vs, err := en.st.SavedVersionsOf(t.Context(), id); err != nil || len(vs) != 1 {
					t.Errorf("%s: %d versions are stored (%v), want 1", id, len(vs), err)
				}
			}
		})
	}
}

// The SDK runs a tool in a goroutine without a recover: a panic there must
// not end the process, and the client must not read what it was.
func TestMCPToolPanic(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	var log bytes.Buffer
	en.s.log = slog.New(slog.NewTextHandler(&log, nil))
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	en.s.add(srv, &mcp.Tool{Name: "test_panic", InputSchema: schema(obj{"text": str("text")})},
		func(context.Context, *mcp.CallToolRequest) (any, error) { panic("panic-detail") })
	en.s.add(srv, &mcp.Tool{Name: "test_fine", InputSchema: schema(obj{})},
		func(context.Context, *mcp.CallToolRequest) (any, error) { return obj{"fine": true}, nil })

	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(t.Context(), serverSide, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })

	if _, isErr, text := call(t, cs, "test_panic", map[string]any{"text": "argument-value"}); !isErr || text != "internal: internal error" {
		t.Errorf("test_panic: isError %v, %q, want the error %q", isErr, text, "internal: internal error")
	}
	if out, isErr, text := call(t, cs, "test_fine", nil); isErr || out["fine"] != true {
		t.Errorf("test_fine after the panic: isError %v, %s", isErr, text)
	}
	logged := log.String()
	for _, want := range []string{"tool=test_panic", "panic-detail", "goroutine ", "TestMCPToolPanic"} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log lacks %q: %s", want, logged)
		}
	}
	if strings.Contains(logged, "argument-value") {
		t.Errorf("the log contains an argument of the call: %s", logged)
	}
}
