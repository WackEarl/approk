package server

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

func TestDocumentTextRefused(t *testing.T) {
	t.Parallel()
	en, dir := importEnv(t, 0)
	put(t, dir+"/bot/run\n1/a.png", testPNG(t, 2, 2))
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	named := docBody("run\n1/a.png")
	titled := map[string]any{"title": "invoice\u202egnp", "format": "text", "content": "x"}
	for name, body := range map[string]map[string]any{"path": named, "title": titled} {
		var e map[string]any
		if st := bot.do("POST", "/api/v1/documents", body, &e); st != 400 {
			t.Errorf("%s: %d %v", name, st, e)
		}
	}
	as, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "document_shared", Limit: 10})
	if err != nil || len(as) != 0 {
		t.Fatalf("audit = %+v, %v", as, err)
	}
}

// A title stored before the check is shown with its hidden character written
// out, on every page that names the document.
func TestDocumentTextOldTitle(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true, SubmitAdhoc: true}))
	var made map[string]string
	if st := bot.do("POST", "/api/v1/documents", map[string]any{"title": "new", "format": "image", "mime": "image/png", "content": b64s(testPNG(t, 2, 2))}, &made); st != 201 {
		t.Fatal(st, made)
	}
	doc, err := en.st.DocumentByID(t.Context(), made["document_id"])
	if err != nil {
		t.Fatal(err)
	}
	old := *doc
	old.ID, old.Title = ulid.New(), "invoice\u202egnp"
	if err := en.st.CreateDocument(t.Context(), &old); err != nil {
		t.Fatal(err)
	}
	var run map[string]any
	if st := bot.do("POST", "/api/v1/runs", map[string]any{"title": "Check disk", "reason": "test", "document_id": old.ID, "parts": []any{map[string]any{
		"id": "df", "title": "df", "purpose": "show disk", "category": "safe", "executor": "local", "language": "bash",
		"code": "df -h", "test": map[string]any{"run": "true"}}}}, &run); st >= 300 {
		t.Fatal(st, run)
	}
	alice := en.session("alice")
	// html/template writes the plus sign as a character reference.
	const shown = "invoice&lt;U&#43;202E&gt;gnp"
	for name, c := range map[string]struct {
		path string
		want []string
	}{
		"document": {"/documents/" + old.ID, []string{"<h1>" + shown + "</h1>", `alt="` + shown + `"`}},
		"list":     {"/documents?view=all", []string{`/documents/` + old.ID + `"><strong class="item-title">` + shown + "</strong>"}},
		"approval": {"/approvals/" + approvalID(t, run["approval_url"].(string)), []string{`/documents/` + old.ID + `">` + shown + "</a>", `alt="` + shown + `"`}},
	} {
		st, page := alice.page(c.path)
		if st != 200 {
			t.Fatal(name, st)
		}
		for _, w := range c.want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: lacks %q", name, w)
			}
		}
		if strings.ContainsRune(page, '\u202e') {
			t.Errorf("%s: holds the raw character", name)
		}
	}
}
