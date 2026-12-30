package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

func TestAuditBadRange(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	api := en.session("alice")
	web := webLogin(t, en, "alice")
	for _, c := range []struct{ name, value string }{{"from", "gestern"}, {"to", "2026-13-01"}} {
		q := "?" + c.name + "=" + url.QueryEscape(c.value)
		var e struct {
			Code    string
			Message string `json:"error"`
		}
		if st := api.do("GET", "/api/v1/audit"+q, nil, &e); st != 400 || e.Code != "bad_request" || !strings.Contains(e.Message, c.name) {
			t.Errorf("api %s: %d %+v", q, st, e)
		}
		if st, body := web.page("/audit" + q); st != 400 || strings.Contains(body, "<table") {
			t.Errorf("web %s: %d\n%s", q, st, body)
		}
	}
	for _, v := range []string{"", "2020-01-02T15:04:05Z", "2020-01-02T15:04", "2020-01-02"} {
		q := "?from=" + url.QueryEscape(v) + "&to="
		if st := api.do("GET", "/api/v1/audit"+q, nil, nil); st != 200 {
			t.Errorf("api %s: %d", q, st)
		}
		if st, _ := web.page("/audit?to=" + url.QueryEscape(v)); st != 200 {
			t.Errorf("web to=%s: %d", v, st)
		}
	}
}

// The filter of /runs offers every state constant of the store.
func TestRunsFilterStates(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "../store/runs.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var states []string
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if ok && strings.HasPrefix(v.Names[0].Name, "State") && len(v.Values) == 1 {
			if l, ok := v.Values[0].(*ast.BasicLit); ok {
				s, _ := strconv.Unquote(l.Value)
				states = append(states, s)
			}
		}
		return true
	})
	if len(states) < 16 {
		t.Fatalf("states %v", states)
	}
	en := newEnv(t)
	_, page := webLogin(t, en, "alice").page("/runs")
	for _, s := range states {
		if !strings.Contains(page, ">"+s+"</option>") {
			t.Errorf("state %s is not offered", s)
		}
	}
}

// chunked sends a POST with chunked encoding, so the length is unknown.
func chunked(c *caller, path, body string) int {
	c.en.t.Helper()
	r, err := http.NewRequest(http.MethodPost, c.en.srv.URL+path, io.NopCloser(strings.NewReader(body)))
	if err != nil {
		c.en.t.Fatal(err)
	}
	r.ContentLength, r.TransferEncoding = -1, []string{"chunked"}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", c.csrf)
	resp, err := c.hc.Do(r)
	if err != nil {
		c.en.t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func TestEmptyChunkedBody(t *testing.T) {
	t.Parallel()
	fp := &fakePusher{key: "KEY", n: 1}
	en := newEnvWith(t, withPusher(t, fp), action.Action{ID: "auto", Title: "Auto", Approval: action.ApprovalNone,
		Parts: []action.Part{part("a", action.Safe, "echo ok")}})
	alice := en.session("alice")
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAction: true}))
	submit := func(id string) string {
		def := map[string]any{"id": id, "title": id, "parts": []any{map[string]any{
			"id": "a", "title": "a", "purpose": "p", "category": "safe", "executor": "local", "language": "bash",
			"code": "# --- a ---\necho " + id, "test": map[string]any{"run": "true"}}}}
		var sub struct {
			ID string `json:"submission_id"`
		}
		if st := bot.do("POST", "/api/v1/action-submissions", def, &sub); st != 201 {
			t.Fatal(st)
		}
		return sub.ID
	}

	if st := chunked(alice, "/api/v1/action-submissions/"+submit("one")+"/approve", ""); st != 200 {
		t.Errorf("approve: %d", st)
	}
	if st := chunked(alice, "/api/v1/action-submissions/"+submit("two")+"/deny", ""); st != 200 {
		t.Errorf("deny: %d", st)
	}
	if st := chunked(alice, "/api/v1/me/push/test", ""); st != 202 {
		t.Errorf("push test: %d", st)
	}
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, nil); st != 200 {
		t.Fatalf("revoke: %d", st)
	}
	if st := chunked(alice, "/api/v1/actions/auto/standing/restore", ""); st != 200 {
		t.Errorf("restore: %d", st)
	}
	// Invalid JSON stays refused.
	for _, body := range []string{"{", " "} {
		if st := chunked(alice, "/api/v1/me/push/test", body); st != 400 {
			t.Errorf("body %q: %d", body, st)
		}
	}
}

func TestDocumentTooLarge(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	var e struct{ Code string }
	body := []byte(`{"title":"Big","format":"text","content":"` + strings.Repeat("x", maxBodyBytes) + `"}`)
	if st := bot.do("POST", "/api/v1/documents", body, &e); st != 413 || e.Code != "too_large" {
		t.Fatalf("%d %+v", st, e)
	}
}

func TestPruneDocumentsContinues(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can remove anything")
	}
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	var ids []string
	for _, title := range []string{"Stuck", "Second", "Third"} {
		var d map[string]string
		if st := bot.do("POST", "/api/v1/documents", map[string]string{"title": title, "format": "text", "content": title}, &d); st != 201 {
			t.Fatal(st)
		}
		ids = append(ids, d["document_id"])
	}
	stuck, err := en.st.DocumentByID(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	// A directory without write permission keeps its files.
	dir := stuck.Path
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		dir = filepath.Dir(dir)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	s, err := New(en.e, "test", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	en.cfg.Documents.Retention = config.Duration(-1)
	n, err := s.PruneDocuments(t.Context())
	if err == nil || n != 2 {
		t.Fatalf("removed %d, %v", n, err)
	}
	for i, id := range ids {
		if _, err := en.st.DocumentByID(t.Context(), id); (err == nil) != (i == 0) {
			t.Errorf("document %d: %v", i, err)
		}
	}
}

// readAll reads a finished log the way the stream does.
func readAll(t *testing.T, content string) []string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "run.log")
	writeFile(t, p, content)
	var chunks []string
	for off := int64(0); ; {
		s, n := readFrom(p, off, true)
		if n == 0 {
			if off != int64(len(content)) {
				t.Fatalf("stopped at %d of %d", off, len(content))
			}
			return chunks
		}
		off += n
		chunks = append(chunks, s)
	}
}

func TestStreamLongTail(t *testing.T) {
	t.Parallel()
	lines := strings.Repeat(strings.Repeat("a", 98)+"\n", 6200) // about 600 KiB
	for name, content := range map[string]string{"ends with newline": lines, "open last line": lines + "tail"} {
		chunks := readAll(t, content)
		if strings.Join(chunks, "") != content {
			t.Errorf("%s: content differs", name)
		}
		for i, c := range chunks[:len(chunks)-1] {
			if !strings.HasSuffix(c, "\n") {
				t.Errorf("%s: chunk %d splits a line", name, i)
			}
		}
	}
	long := "short\n" + strings.Repeat("x", 300<<10) + "\nend"
	chunks := readAll(t, long)
	if strings.Join(chunks, "") != long || chunks[0] != "short\n" {
		t.Errorf("long line: %d chunks, first of %d bytes", len(chunks), len(chunks[0]))
	}
}
