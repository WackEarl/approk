package server

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

const compareContext = "## Before and after\n\n| Before | After |\n|---|---|\n| ![Login before](before.png) | ![Login after](after.png) |\n"

func imgDecisionBody(context string, atts []map[string]string) map[string]any {
	b := map[string]any{"question": "Ship the new login?",
		"options": []map[string]any{{"key": "yes", "label": "Yes", "recommended": true}, {"key": "no", "label": "No"}},
		"context": context}
	if atts != nil {
		b["attachments"] = atts
	}
	return b
}

func TestDecisionAttachmentsByPathOverRESTAndMCP(t *testing.T) {
	t.Parallel()
	en, dir := importEnv(t, 0)
	before, after := testPNG(t, 6, 4), testPNG(t, 6, 5)
	put(t, filepath.Join(dir, "asker", "shots", "before.png"), before)
	put(t, filepath.Join(dir, "asker", "shots", "after.png"), after)
	tok := en.client("asker", store.Permissions{AskDecision: true, ShareDocument: true})
	rest, cs := en.bearer(tok), en.mcp(tok)
	atts := []map[string]string{{"path": "shots/before.png"}, {"path": "shots/after.png"}}

	var made map[string]any
	if st := rest.do("POST", "/api/v1/decisions", imgDecisionBody(compareContext, atts), &made); st != 201 || made["decision_id"] == nil {
		t.Fatal(st, made)
	}
	viaMCP, isErr, text := call(t, cs, "approk_ask_decision", imgDecisionBody(compareContext, atts))
	if isErr || viaMCP["decision_id"] == nil {
		t.Fatalf("MCP: %s", text)
	}
	for _, id := range []string{made["decision_id"].(string), viaMCP["decision_id"].(string)} {
		var d map[string]any
		if st := rest.do("GET", "/api/v1/decisions/"+id, nil, &d); st != 200 || d["context_document_id"] == "" {
			t.Fatal(st, d)
		}
		docID := d["context_document_id"].(string)
		viewer := en.session("victor")
		var body struct {
			Document struct {
				Files []struct {
					Name, Mime, Sha256 string
					Size               int
				} `json:"files"`
			} `json:"document"`
		}
		if st := viewer.do("GET", "/api/v1/documents/"+docID, nil, &body); st != 200 || len(body.Document.Files) != 2 {
			t.Fatal(st, body)
		}
		if fs := body.Document.Files; fs[0].Sha256 != hexSum(before) || fs[1].Sha256 != hexSum(after) {
			t.Errorf("hashes: %+v", fs)
		}
		st, page := viewer.page("/documents/" + docID)
		if st != 200 || strings.Count(page, `class="doc-img"`) != 2 || !strings.Contains(page, `<table class="compare">`) {
			t.Fatalf("page: %d %s", st, page)
		}
	}

	// The tool schema names the three ways to give an image.
	props := toolNames(t, cs)["approk_ask_decision"].InputSchema.(map[string]any)["properties"].(map[string]any)
	items := props["attachments"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	for _, k := range []string{"data", "path", "alt", "name", "mime"} {
		if items[k] == nil {
			t.Errorf("schema of attachments lacks %s: %v", k, items)
		}
	}
}

func TestDecisionAttachmentsRefusals(t *testing.T) {
	t.Parallel()
	en, dir := importEnv(t, 0)
	put(t, filepath.Join(dir, "asker", "a.png"), testPNG(t, 3, 3))
	sharer := en.bearer(en.client("asker", store.Permissions{AskDecision: true, ShareDocument: true}))
	text := en.bearer(en.client("texter", store.Permissions{AskDecision: true}))
	noAsk := en.bearer(en.client("noask", store.Permissions{ShareDocument: true}))
	atts := []map[string]string{{"path": "a.png"}}
	count := func() int { ds, _ := en.st.Decisions(t.Context(), "", "", 100); return len(ds) }
	var e map[string]any

	if st := sharer.do("POST", "/api/v1/decisions", imgDecisionBody("![x](a.png)", atts), &e); st != 201 {
		t.Fatalf("baseline: %d %v", st, e)
	}
	n := count()

	// With document_id, or without context: 400.
	var shared map[string]string
	if st := sharer.do("POST", "/api/v1/documents", map[string]string{"title": "d", "format": "text", "content": "x"}, &shared); st != 201 {
		t.Fatal(st)
	}
	b := imgDecisionBody("", atts)
	delete(b, "context")
	b["document_id"] = shared["document_id"]
	if st := sharer.do("POST", "/api/v1/decisions", b, &e); st != 400 {
		t.Errorf("attachments with document_id: %d %v", st, e)
	}
	b["context"] = "![x](a.png)"
	if st := sharer.do("POST", "/api/v1/decisions", b, &e); st != 400 {
		t.Errorf("attachments with context and document_id: %d %v", st, e)
	}
	delete(b, "document_id")
	delete(b, "context")
	if st := sharer.do("POST", "/api/v1/decisions", b, &e); st != 400 {
		t.Errorf("attachments without context: %d %v", st, e)
	}
	// An image the Markdown shows needs alt text.
	if st := sharer.do("POST", "/api/v1/decisions", imgDecisionBody("![](a.png)", atts), &e); st != 400 || !strings.Contains(strings.Join(anyStrings(e["details"]), " "), "alt text is required") {
		t.Errorf("no alt text: %d %v", st, e)
	}
	if st := sharer.do("POST", "/api/v1/decisions", imgDecisionBody("![x](a.png)", []map[string]string{{"path": "../texter/a.png"}}), &e); st != 400 {
		t.Errorf("path outside: %d %v", st, e)
	}

	// Without share_document: text yes, images 403 with a clear message.
	if st := text.do("POST", "/api/v1/decisions", imgDecisionBody("## why", nil), &e); st != 201 {
		t.Errorf("context without images and without share_document: %d %v", st, e)
	}
	n++
	if st := text.do("POST", "/api/v1/decisions", imgDecisionBody("![x](a.png)", atts), &e); st != 403 || !strings.Contains(e["error"].(string), "attachments need the right share_document") {
		t.Errorf("images without share_document: %d %v", st, e)
	}
	cs := en.mcp(en.client("texter2", store.Permissions{AskDecision: true}))
	if msg := callErr(t, cs, "approk_ask_decision", imgDecisionBody("![x](a.png)", atts)); !strings.Contains(msg, "attachments need the right share_document") {
		t.Errorf("MCP without share_document: %q", msg)
	}
	// Without ask_decision: 403.
	if st := noAsk.do("POST", "/api/v1/decisions", imgDecisionBody("![x](a.png)", atts), &e); st != 403 {
		t.Errorf("without ask_decision: %d", st)
	}
	if got := count(); got != n {
		t.Errorf("%d decisions, want %d: a refused request left one", got, n)
	}
}

func anyStrings(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// TestImageSizeStatuses pins the status of an image over the limit: 413 when
// a document is shared, 400 when the same image is the attachment of a
// decision (every problem of a decision is a 400). A request body over 4 MiB
// is 413 too_large for a document and 400 bad_request for a decision.
// docs/api.md says so.
func TestImageSizeStatuses(t *testing.T) {
	t.Parallel()
	en, _ := importEnv(t, 200)
	c := en.bearer(en.client("asker", store.Permissions{AskDecision: true, ShareDocument: true}))
	big := b64s(append(testPNG(t, 4, 4), make([]byte, 400)...))
	atts := []map[string]string{{"name": "a.png", "data": big}}
	var e map[string]any

	doc := map[string]any{"title": "d", "format": "markdown", "content": "![x](a.png)", "attachments": atts}
	if st := c.do("POST", "/api/v1/documents", doc, &e); st != 413 || e["code"] != "too_large" {
		t.Errorf("document with an image over the limit: %d %v, want 413 too_large", st, e)
	}
	e = nil
	if st := c.do("POST", "/api/v1/decisions", imgDecisionBody("![x](a.png)", atts), &e); st != 400 {
		t.Errorf("decision with an image over the limit: %d %v, want 400", st, e)
	}

	huge := []map[string]string{{"name": "a.png", "data": strings.Repeat("A", 5<<20)}}
	e = nil
	if st := c.do("POST", "/api/v1/documents", map[string]any{"title": "d", "format": "markdown", "content": "![x](a.png)", "attachments": huge}, &e); st != 413 || e["code"] != "too_large" {
		t.Errorf("document body over 4 MiB: %d %v, want 413 too_large", st, e)
	}
	e = nil
	if st := c.do("POST", "/api/v1/decisions", imgDecisionBody("![x](a.png)", huge), &e); st != 400 || e["code"] != "bad_request" {
		t.Errorf("decision body over 4 MiB: %d %v, want 400 bad_request", st, e)
	}
}
