package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

var decisionTools = []string{"approk_ask_decision", "approk_cancel_decision", "approk_get_decision", "approk_list_decisions"}

func TestMCPDecisionToolsFollowTheRight(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	with := en.mcp(en.client("asker", store.Permissions{AskDecision: true}))
	without := en.mcp(en.client("plain", store.Permissions{SubmitAdhoc: true}))
	tools := toolNames(t, with)
	for _, name := range decisionTools {
		if tools[name] == nil {
			t.Errorf("with the right: %s is missing", name)
		}
	}
	if tl := tools["approk_get_decision"]; tl != nil && (tl.Annotations == nil || !tl.Annotations.ReadOnlyHint) {
		t.Error("approk_get_decision is not marked read only")
	}
	// Nothing here can answer.
	for name := range tools {
		if strings.Contains(name, "answer_decision") {
			t.Errorf("a client is offered %s", name)
		}
	}
	other := toolNames(t, without)
	for _, name := range decisionTools {
		if other[name] != nil {
			t.Errorf("without the right: %s is listed", name)
		}
		callErr(t, without, name, map[string]any{"question": "q", "decision_id": "x", "options": []any{}})
	}
	if ds, _ := en.st.Decisions(t.Context(), "", "", 10); len(ds) != 0 {
		t.Errorf("%d decisions were made without the right", len(ds))
	}
}

func TestMCPDecisionAskAndGetMatchREST(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	tok := en.client("asker", store.Permissions{AskDecision: true})
	cs, rest := en.mcp(tok), en.bearer(tok)
	out, isErr, text := call(t, cs, "approk_ask_decision", map[string]any{
		"question": "Ship it?", "ticket_url": "https://t.example/1", "context": "## Why\n\nBecause.",
		"options": []map[string]any{{"key": "yes", "label": "Yes", "recommended": true}, {"key": "no", "label": "No"}},
	})
	if isErr || out["state"] != "open" || out["decision_id"] == nil || out["expires_at"] == nil || out["view_url"] == nil {
		t.Fatalf("ask: %v %s", isErr, text)
	}
	id := out["decision_id"].(string)
	viaMCP, isErr, text := call(t, cs, "approk_get_decision", map[string]any{"decision_id": id})
	if isErr {
		t.Fatal(text)
	}
	var viaREST map[string]any
	if st := rest.do("GET", "/api/v1/decisions/"+id, nil, &viaREST); st != 200 {
		t.Fatal(st)
	}
	for _, k := range []string{"id", "state", "question", "ticket_url", "allow_comment", "context_document_id", "created_at", "expires_at"} {
		if viaMCP[k] == nil || viaMCP[k] != viaREST[k] {
			t.Errorf("field %s: MCP %v, REST %v", k, viaMCP[k], viaREST[k])
		}
	}
	if viaMCP["context_document_id"] == "" {
		t.Error("the context was not kept as a document")
	}

	// A person answers; the tool shows the answer without who gave it.
	if st := en.session("alice").do("POST", "/api/v1/decisions/"+id+"/answer", map[string]any{"key": "no", "comment": "later"}, nil); st != 200 {
		t.Fatal(st)
	}
	got, _, text := call(t, cs, "approk_get_decision", map[string]any{"decision_id": id})
	ans, _ := got["answer"].(map[string]any)
	if got["state"] != "answered" || ans["key"] != "no" || ans["label"] != "No" || ans["comment"] != "later" || ans["answered_at"] == nil || ans["answered_by"] != nil {
		t.Fatalf("after the answer: %s", text)
	}

	// Another client's decision and bad input are refused as tool errors.
	other := en.mcp(en.client("other", store.Permissions{AskDecision: true}))
	if msg := callErr(t, other, "approk_get_decision", map[string]any{"decision_id": id}); !strings.Contains(msg, "not_found") {
		t.Errorf("another client: %q", msg)
	}
	if msg := callErr(t, cs, "approk_ask_decision", map[string]any{"question": "q", "options": []map[string]any{{"key": "a", "label": "A"}}}); !strings.Contains(msg, "validation_failed") {
		t.Errorf("one option: %q", msg)
	}
}
