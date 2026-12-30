package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"

	"github.com/WackEarl/approk/api"
	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// submitSchema returns the input schema of approk_submit_script as a client
// gets it.
func submitSchema(t *testing.T, en *env) *jsonschema.Schema {
	t.Helper()
	tl := toolNames(t, en.mcp(en.client("schema", store.Permissions{SubmitAdhoc: true, SubmitAction: true})))["approk_submit_script"]
	if tl == nil {
		t.Fatal("no approk_submit_script")
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(mustJSON(tl.InputSchema), &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func openAPIPartFields(t *testing.T) map[string]struct {
	Enum []any `yaml:"enum"`
} {
	t.Helper()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Enum []any `yaml:"enum"`
				} `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(api.Spec, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Components.Schemas["ActionPart"].Properties
}

// The schema names the fields of a submission and of its parts, the same as the
// OpenAPI description, and the values of language and category.
func TestMCPSubmitScriptSchema(t *testing.T) {
	en := newEnv(t)
	s := submitSchema(t, en)
	for _, name := range []string{"title", "reason", "ticket", "params", "parts", "files", "dry_run", "approval_ttl", "document_id", "wait_seconds"} {
		if p := s.Properties[name]; p == nil || p.Description == "" {
			t.Errorf("the schema does not describe %s", name)
		}
	}
	part := s.Properties["parts"].Items
	fields := openAPIPartFields(t)
	for name := range fields {
		if p := part.Properties[name]; p == nil || p.Description == "" {
			t.Errorf("the schema does not describe %s of a part", name)
		}
	}
	if len(fields) < 10 || len(part.Properties) != len(fields) {
		t.Errorf("a part has %d fields in the schema, %d in OpenAPI", len(part.Properties), len(fields))
	}
	want := []any{"bash", "sh", "python", "docker", "http", "mcp"}
	if got := part.Properties["language"].Enum; !slices.Equal(got, want) {
		t.Errorf("language in the schema: %v", got)
	}
	if got := fields["language"].Enum; !slices.Equal(got, want) {
		t.Errorf("language in OpenAPI: %v", got)
	}
	if got := part.Properties["category"].Enum; len(got) != 3 {
		t.Errorf("category: %v", got)
	}
	tl := toolNames(t, en.mcp(en.client("action", store.Permissions{SubmitAction: true})))["approk_submit_action"]
	if !strings.Contains(tl.Description, "bash, sh, python, docker, http, mcp") {
		t.Errorf("approk_submit_action: %s", tl.Description)
	}
}

// What was accepted before the schema named the fields still is: a client or a
// hub that checks the schema lets it pass, and it arrives in full.
func TestMCPSubmitScriptTakesEveryField(t *testing.T) {
	needLandlock(t)
	en := newEnv(t)
	s := submitSchema(t, en)
	resolved, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	cs := en.mcp(en.client("bot", store.Permissions{SubmitAdhoc: true, ShareDocument: true}))
	doc, isErr, text := call(t, cs, "approk_share_document", map[string]any{"title": "Notes", "format": "markdown", "content": "# Hi"})
	if isErr {
		t.Fatal(text)
	}
	test := map[string]any{"run": "true", "retries": 2, "interval": "1s", "timeout": "5s"}
	step := map[string]any{"run": "true", "timeout": "6s", "test": test}
	part := func(id, category string, more map[string]any) map[string]any {
		p := map[string]any{"id": id, "title": id, "purpose": "p", "category": category, "executor": "local", "language": "bash", "code": "# --- a ---\necho " + id, "test": test}
		for k, v := range more {
			p[k] = v
		}
		return p
	}
	full := map[string]any{
		"title": "Everything", "reason": "because", "ticket": "888", "params": map[string]any{"who": "world"},
		"dry_run": false, "approval_ttl": "15m", "document_id": doc["document_id"], "wait_seconds": 0,
		"files": []any{map[string]any{"name": "a.txt", "content": "x"}, map[string]any{"name": "b.bin", "content_base64": "AAE="}},
		"parts": []any{
			part("one", "reversible", map[string]any{"targets": []any{"container:web"}, "outputs": []any{"v1"}, "inputs": []any{}, "timeout": "7s", "precheck": "false", "revert": step, "backup": nil, "dry_run": false, "restarts_approk": false}),
			part("two", "irreversible", map[string]any{"inputs": []any{"v1"}, "backup": step, "revert": nil}),
		},
	}
	empty := map[string]any{
		"title": "Nulls", "reason": "because", "params": nil, "files": nil, "dry_run": nil,
		"parts": []any{map[string]any{"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "sh", "code": "true",
			"targets": nil, "inputs": nil, "outputs": nil, "timeout": "5s", "precheck": nil, "test": nil, "revert": nil, "backup": nil, "dry_run": nil, "restarts_approk": nil}},
	}
	for _, sub := range []map[string]any{full, empty} {
		var plain any
		if err := json.Unmarshal(mustJSON(sub), &plain); err != nil {
			t.Fatal(err)
		}
		if err := resolved.Validate(plain); err != nil {
			t.Errorf("%s: the schema refuses it: %v", sub["title"], err)
		}
		out, isErr, text := call(t, cs, "approk_submit_script", sub)
		if isErr || out["state"] != store.StatePendingApproval {
			t.Fatalf("%s: %v %s", sub["title"], out, text)
		}
		if sub["title"] == "Nulls" {
			continue
		}
		var a action.Action
		rewriteRun(t, en, out["run_id"].(string), "", func(stored *action.Action) { a = *stored })
		p, q := a.Parts[0], a.Parts[1]
		if len(a.Files) != 2 || len(a.Params) != 1 || p.Precheck != "false" || p.Revert == nil || p.Revert.Test == nil || p.Test.Retries != 2 ||
			!slices.Equal(p.Targets, []string{"container:web"}) || !slices.Equal(q.Inputs, []string{"v1"}) || q.Backup == nil || p.Timeout.String() != "7s" {
			t.Errorf("stored: %+v", a)
		}
	}
	// Another property is let through by the schema and named by the server.
	if err := resolved.Validate(map[string]any{"titel": "x"}); err != nil {
		t.Errorf("an unknown property: %v", err)
	}
	if _, isErr, text := call(t, cs, "approk_submit_script", map[string]any{"titel": "x"}); !isErr || !strings.Contains(text, "titel") {
		t.Errorf("an unknown property: %s", text)
	}
}
