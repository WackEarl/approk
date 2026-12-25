package docs

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

func fileURL(n string) string { return "/documents/D/files/" + n }

func render(t *testing.T, src string, files ...string) string {
	t.Helper()
	var fs []store.DocFile
	for _, f := range files {
		fs = append(fs, store.DocFile{Name: f, Mime: "image/png"})
	}
	h, err := RenderMarkdown([]byte(src), fs, fileURL)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func TestRenderMarkdownSanitizes(t *testing.T) {
	cases := map[string]string{
		"script tag":      "hi <script>alert(1)</script>",
		"event handler":   `<img src=x onerror=alert(1)> <a href="#" onclick="alert(1)">x</a>`,
		"js link":         "[click](javascript:alert(1))",
		"js link encoded": "[click](JaVaScRiPt:alert(1))",
		"data link":       "[x](data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==)",
		"iframe":          `<iframe src="https://evil.example"></iframe>`,
		"style":           `<style>body{display:none}</style><p style="background:url(javascript:alert(1))">x</p>`,
		"svg":             `<svg onload=alert(1)></svg>`,
		"autolink js":     "<javascript:alert(1)>",
		"vbscript":        "[x](vbscript:msgbox)",
		"form":            `<form action="https://evil.example"><input name=a></form>`,
		"raw html attr":   `<div onmouseover="alert(1)">hover</div>`,
		"html entity js":  "[x](&#106;avascript:alert(1))",
		"img data uri":    "![x](data:image/png;base64,AAAA)",
		"meta refresh":    `<meta http-equiv="refresh" content="0;url=https://evil.example">`,
		"object embed":    `<object data="x.swf"></object><embed src="x.swf">`,
		"base tag":        `<base href="https://evil.example/">`,
	}
	for name, src := range cases {
		out := strings.ToLower(render(t, src))
		for _, bad := range []string{"<script", "onerror", "onclick", "onload", "onmouseover", `"javascript:`, `=javascript:`, `"vbscript:`, `"data:`, `=data:`, "<iframe", "<style", "<svg", "<form", "<input", "<meta", "<object", "<embed", "<base", "style="} {
			if strings.Contains(out, bad) {
				t.Errorf("%s: output contains %q: %s", name, bad, out)
			}
		}
	}
}

func TestRenderMarkdownImages(t *testing.T) {
	out := render(t, "![chart](chart.png) ![ext](https://tracker.example/p.gif) ![miss](other.png)", "chart.png")
	if !strings.Contains(out, `<img src="/documents/D/files/chart.png" alt="chart">`) {
		t.Fatal(out)
	}
	if strings.Contains(out, "tracker.example") || strings.Contains(out, "other.png") {
		t.Fatalf("external or unknown image kept: %s", out)
	}
	out = render(t, "# Title\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n[docs](https://example.com)")
	if !strings.Contains(out, "<h1") || !strings.Contains(out, "<table>") || !strings.Contains(out, `rel="nofollow noreferrer noopener"`) {
		t.Fatal(out)
	}
}

func newStore(t *testing.T, maxBytes int) (*Store, *store.Store) {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, filepath.Join(t.TempDir(), "docs"), maxBytes), st
}

// pngBytes is a real PNG of w x h pixels.
func pngBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var rawPNG1 = func() []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 1)))
	return buf.Bytes()
}()

var png1 = base64.StdEncoding.EncodeToString(rawPNG1)

func TestCreateAndRead(t *testing.T) {
	ds, st := newStore(t, 1024)
	d, err := ds.Create(t.Context(), "c1", Input{Title: "Report", Format: FormatMarkdown, Content: "# hi\n![a](a.png)",
		Attachments: []Attachment{{Name: "a.png", Mime: "image/png", Data: png1}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.DocumentByID(t.Context(), d.ID)
	if err != nil || got.Title != "Report" || len(got.Files) != 1 || got.Size != len("# hi\n![a](a.png)")+len(rawPNG1) {
		t.Fatalf("%+v %v", got, err)
	}
	if b, _ := ds.Content(got); string(b) != "# hi\n![a](a.png)" {
		t.Fatal(string(b))
	}
	if b, mime, err := ds.File(got, "a.png"); err != nil || mime != "image/png" || len(b) != len(rawPNG1) {
		t.Fatal(mime, err)
	}
	if _, _, err := ds.File(got, "../content"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("path traversal not rejected")
	}
	if err := ds.Remove(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(got.Path); !os.IsNotExist(err) {
		t.Fatal("files left behind")
	}
}

func TestCreateRejects(t *testing.T) {
	ds, _ := newStore(t, 64)
	cases := map[string]Input{
		"no title":      {Format: FormatText, Content: "x"},
		"bad format":    {Title: "t", Format: "html", Content: "x"},
		"empty":         {Title: "t", Format: FormatText},
		"too big":       {Title: "t", Format: FormatText, Content: strings.Repeat("x", 65)},
		"svg image":     {Title: "t", Format: FormatImage, Mime: "image/svg+xml", Content: png1},
		"bad base64":    {Title: "t", Format: FormatImage, Mime: "image/png", Content: "!!"},
		"attach name":   {Title: "t", Format: FormatMarkdown, Content: "x", Attachments: []Attachment{{Name: "../a.png", Mime: "image/png", Data: png1}}},
		"attach type":   {Title: "t", Format: FormatMarkdown, Content: "x", Attachments: []Attachment{{Name: "a.html", Mime: "text/html", Data: png1}}},
		"text attach":   {Title: "t", Format: FormatText, Content: "x", Attachments: []Attachment{{Name: "a.png", Mime: "image/png", Data: png1}}},
		"multi title":   {Title: "a\nb", Format: FormatText, Content: "x"},
		"big with file": {Title: "t", Format: FormatMarkdown, Content: strings.Repeat("x", 65), Attachments: []Attachment{{Name: "a.png", Mime: "image/png", Data: png1}}},
	}
	for name, in := range cases {
		_, err := ds.Create(t.Context(), "c1", in)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
		if big := strings.HasPrefix(name, "big") || name == "too big"; errors.Is(err, ErrTooLarge) != big {
			t.Errorf("%s: ErrTooLarge is %v, want %v (%v)", name, !big, big, err)
		}
	}
}

// Remove deletes the files first. The row must go with them even when the
// caller's context ended meanwhile, or the document would point at nothing.
func TestRemoveDeletesRowWithCancelledContext(t *testing.T) {
	ds, st := newStore(t, 1024)
	d, err := ds.Create(t.Context(), "c1", Input{Title: "Report", Format: FormatMarkdown, Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.DocumentByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := ds.Remove(ctx, got); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := st.DocumentByID(t.Context(), d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row left behind after the files were removed: %v", err)
	}
}

// A spec or a design note: tables and fenced code keep their structure, so the
// preview in an approval reads like the document. There is no syntax
// colouring (no highlighter, no extra dependency): code is a monospace block.
func TestRenderMarkdownTablesAndCode(t *testing.T) {
	out := render(t, "| draft | choice |\n|-------|:------:|\n| A | yes |\n| B | no |\n\n```go\nfunc main() {}\n```\n\n`inline`\n")
	for _, want := range []string{"<table>", "<thead>", "<th>draft</th>", "<td>yes</td>", "<pre><code", "func main() {}", "<code>inline</code>"} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered document lacks %q:\n%s", want, out)
		}
	}
}
