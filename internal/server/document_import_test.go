package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// importEnv is an environment with documents.import_dir set. The directory
// holds <client>/ folders; the helper returns it.
func importEnv(t *testing.T, imageBytes int) (*env, string) {
	t.Helper()
	dir := t.TempDir()
	var opts envOptions
	opts.configure = func(c *config.Config) {
		c.Documents.ImportDir = dir
		if imageBytes > 0 {
			c.Documents.MaxImageBytes = imageBytes
		}
	}
	return newEnvWith(t, opts), dir
}

func put(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func hexSum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func docBody(paths ...string) map[string]any {
	var atts []map[string]string
	var md strings.Builder
	for _, p := range paths {
		atts = append(atts, map[string]string{"path": p})
		md.WriteString("![shot](" + filepath.Base(p) + ")\n")
	}
	return map[string]any{"title": "shots", "format": "markdown", "content": md.String(), "attachments": atts}
}

func TestDocumentImportStoresFileOfOwnClient(t *testing.T) {
	t.Parallel()
	en, dir := importEnv(t, 0)
	shot := testPNG(t, 8, 6)
	put(t, filepath.Join(dir, "bot", "run1", "before.png"), shot)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	var out map[string]string
	if st := bot.do("POST", "/api/v1/documents", docBody("run1/before.png"), &out); st != 201 {
		t.Fatal(st, out)
	}
	d, err := en.st.DocumentByID(t.Context(), out["document_id"])
	if err != nil || len(d.Files) != 1 || d.Files[0].Name != "before.png" || d.Files[0].Sha256 != hexSum(shot) || d.Files[0].Mime != "image/png" {
		t.Fatalf("%+v %v", d, err)
	}
	// The file is served unchanged and the source is untouched.
	viewer := en.session("victor")
	resp := viewer.req("GET", "/documents/"+d.ID+"/files/before.png", nil, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatal(resp.StatusCode, resp.Header)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "bot", "run1", "before.png")); err != nil || string(b) != string(shot) {
		t.Fatal("the source file changed or is gone")
	}
	// A name and a matching type may be given; the name need not be the file's.
	body := map[string]any{"title": "t", "format": "markdown", "content": "![x](first.png)",
		"attachments": []map[string]string{{"path": "run1/before.png", "name": "first.png", "mime": "image/png"}}}
	if st := bot.do("POST", "/api/v1/documents", body, &out); st != 201 {
		t.Fatal("explicit name and mime", st, out)
	}
	// Audit: hash and relative path, no content.
	es, err := en.st.SearchAudit(t.Context(), store.AuditFilter{Event: "document_shared", Limit: 10})
	if err != nil || len(es) < 2 {
		t.Fatal(es, err)
	}
	for _, want := range []string{"files=1", "before.png:" + hexSum(shot), "path=run1/before.png"} {
		if !strings.Contains(es[1].Details, want) {
			t.Errorf("audit %q lacks %q", es[1].Details, want)
		}
	}
	if strings.Contains(es[1].Details, string(shot[:8])) || strings.Contains(es[1].Details, dir) {
		t.Errorf("audit holds content or a server path: %q", es[1].Details)
	}
}

func TestDocumentImportRefusals(t *testing.T) {
	t.Parallel()
	en, dir := importEnv(t, 200)
	shot := testPNG(t, 4, 4)
	if len(shot) > 200 {
		t.Fatalf("test image is %d bytes", len(shot))
	}
	put(t, filepath.Join(dir, "bot", "ok.png"), shot)
	put(t, filepath.Join(dir, "bot", "big.png"), append(append([]byte{}, shot...), make([]byte, 400)...))
	put(t, filepath.Join(dir, "bot", "text.png"), []byte("not an image"))
	put(t, filepath.Join(dir, "other", "secret.png"), shot)
	put(t, filepath.Join(dir, "outside", "o.png"), shot)
	put(t, filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-outside.png"), shot)
	if err := os.MkdirAll(filepath.Join(dir, "bot", "dir.png"), 0o755); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		filepath.Join(dir, "bot", "link-out.png"):   filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-outside.png"),
		filepath.Join(dir, "bot", "link-other.png"): filepath.Join(dir, "other", "secret.png"),
		filepath.Join(dir, "bot", "link-abs.png"):   filepath.Join(dir, "other", "secret.png"),
		filepath.Join(dir, "bot", "link-up.png"):    "../other/secret.png",
		filepath.Join(dir, "evil"):                  filepath.Join(dir, "outside"),
		filepath.Join(dir, "bot", "link-in-ok.png"): "ok.png",
	}
	for from, to := range links {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(dir, "bot", "fifo.png")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	evil := en.bearer(en.client("evil", store.Permissions{ShareDocument: true}))

	for name, path := range map[string]string{
		"parent":                      "../other/secret.png",
		"parent in the way":           "x/../../other/secret.png",
		"directory of another client": "other/secret.png",
		"absolute":                    filepath.Join(dir, "other", "secret.png"),
		"absolute /etc":               "/etc/passwd",
		"symlink outside":             "link-out.png",
		"symlink to client":           "link-other.png",
		"symlink absolute":            "link-abs.png",
		"symlink relative up":         "link-up.png",
		"directory":                   "dir.png",
		"missing":                     "nope.png",
		"empty":                       "",
		"dot":                         ".",
	} {
		body := docBody("ok.png")
		body["attachments"] = []map[string]string{{"path": path, "name": "a.png"}}
		body["content"] = "![shot](a.png)"
		var e map[string]any
		st := bot.do("POST", "/api/v1/documents", body, &e)
		msg, _ := e["error"].(string)
		if path == "" {
			if st != 400 {
				t.Errorf("%s: status %d, want 400", name, st)
			}
			continue
		}
		if st != 400 && st != 404 {
			t.Errorf("%s: status %d, want a 400 or 404, body %v", name, st, e)
		}
		if strings.Contains(strings.ReplaceAll(msg, path, ""), dir) {
			t.Errorf("%s: the answer names a server path: %q", name, msg)
		}
		if strings.Contains(path, "secret") || strings.Contains(path, "link") || name == "missing" || name == "directory" {
			// Outside, not allowed and missing read the same.
			if !strings.Contains(msg, "not found or not allowed") {
				t.Errorf("%s: message %q", name, msg)
			}
		}
	}
	// A FIFO in the client's directory is refused at once; it must not hold
	// the request while it waits for a writer.
	var e map[string]any
	type answer struct {
		st  int
		msg string
	}
	done := make(chan answer, 1)
	go func() {
		var fe map[string]any
		st := bot.do("POST", "/api/v1/documents", docBody("fifo.png"), &fe)
		msg, _ := fe["error"].(string)
		done <- answer{st, msg}
	}()
	select {
	case a := <-done:
		if a.st != 400 || !strings.Contains(a.msg, "not found or not allowed") {
			t.Errorf("fifo: status %d, message %q; want 400 not found or not allowed", a.st, a.msg)
		}
	case <-time.After(5 * time.Second):
		// Let the stuck open finish so the server can stop.
		if w, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			defer w.Close()
		}
		t.Fatal("fifo: the request hangs")
	}
	// A file over the limit.
	if st := bot.do("POST", "/api/v1/documents", docBody("big.png"), &e); st != 400 && st != 404 {
		t.Errorf("over the limit: %d %v", st, e)
	}
	// Not an image.
	if st := bot.do("POST", "/api/v1/documents", docBody("text.png"), &e); st != 400 {
		t.Errorf("text file named png: %d %v", st, e)
	}
	// A client whose directory is a link out of import_dir reads nothing.
	if st := evil.do("POST", "/api/v1/documents", docBody("o.png"), &e); st != 400 && st != 404 {
		t.Errorf("client directory is a symlink out: %d %v", st, e)
	}
	// The other client's file is not reachable by name either.
	if st := bot.do("POST", "/api/v1/documents", docBody("secret.png"), &e); st != 400 {
		t.Errorf("file of another client by name: %d %v", st, e)
	}
	// data and path together.
	b := docBody("ok.png")
	b["attachments"] = []map[string]string{{"path": "ok.png", "data": b64s(shot)}}
	if st := bot.do("POST", "/api/v1/documents", b, &e); st != 400 {
		t.Errorf("data and path: %d %v", st, e)
	}
	// A symlink that stays inside the client's directory is fine.
	var ok map[string]string
	if st := bot.do("POST", "/api/v1/documents", docBody("link-in-ok.png"), &ok); st != 201 {
		t.Errorf("symlink inside the client directory: %d", st)
	}
	// Without the right.
	plain := en.bearer(en.client("plain", store.Permissions{AskDecision: true}))
	if st := plain.do("POST", "/api/v1/documents", docBody("ok.png"), &e); st != 403 {
		t.Errorf("client without share_document: %d", st)
	}
}

func TestDocumentImportOffWithoutImportDir(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{ShareDocument: true}))
	var e map[string]any
	if st := bot.do("POST", "/api/v1/documents", docBody("a.png"), &e); st != 400 || !strings.Contains(e["error"].(string), "import_dir") {
		t.Fatalf("%d %v", st, e)
	}
	// The MCP schema does not offer the path form.
	cs := en.mcp(en.client("mcpbot", store.Permissions{ShareDocument: true}))
	props := toolNames(t, cs)["approk_share_document"].InputSchema.(map[string]any)["properties"].(map[string]any)
	items := props["attachments"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
	if items["path"] != nil || items["data"] == nil {
		t.Errorf("attachment properties: %v", items)
	}
}
