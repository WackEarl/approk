package docs

import (
	"bytes"
	"html/template"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark/v2/extension"
	"github.com/yuin/goldmark/v2/parser"
	htmlrender "github.com/yuin/goldmark/v2/renderer/html"

	"github.com/WackEarl/approk/internal/store"
)

var (
	mdParser   = parser.New(parser.WithExtensions(extension.NewGFMParser()))
	mdRenderer = htmlrender.New(htmlrender.WithExtensions(extension.NewGFMHTMLRenderer()))
)

// policy allows the usual formatting, links with http(s)/mailto and images
// that point at the document's own files (rewritten before sanitizing).
func policy() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.AllowURLSchemes("http", "https", "mailto")
	p.RequireNoReferrerOnLinks(true)
	// UGCPolicy lets only letters, digits and a few marks through in an alt
	// text, so "Login: before & after" lost its alt text altogether. The value
	// is unescaped for the check and escaped again on output, so any text is
	// safe here; its length is limited where documents are made.
	p.AllowAttrs("alt").Matching(regexp.MustCompile(`(?s)^.*$`)).OnElements("img")
	p.AddTargetBlankToFullyQualifiedLinks(true)
	return p
}

var (
	imgSrc  = regexp.MustCompile(`<img\b[^>]*>`)
	srcAttr = regexp.MustCompile(`\bsrc="([^"]*)"`)
	altAttr = regexp.MustCompile(`\balt="([^"]*)"`)

	tableRe   = regexp.MustCompile(`(?s)<table>.*?</table>`)
	tbodyRe   = regexp.MustCompile(`(?s)<tbody>(.*)</tbody>`)
	tdRe      = regexp.MustCompile(`(?s)<td(?: [^>]*)?>(.*?)</td>`)
	thRe      = regexp.MustCompile(`<th(?: [^>]*)?>`)
	imageCell = regexp.MustCompile(`(?s)^\s*<a class="doc-img" [^>]*>.*</a>\s*$`)
)

// imgRef is an image of the document that is shown, with its alt text.
type imgRef struct{ Name, Alt string }

// RenderMarkdown turns Markdown into sanitized HTML. Images are kept only
// when they reference an attachment of the document; their src is
// rewritten to fileURL(name). Raw HTML in the source is escaped by goldmark
// (unsafe mode off) and the result is sanitized again.
//
// Each image becomes a link to the image file (so a tap opens it even
// without JavaScript) with its alt text as the caption. A table whose body
// cells each hold one image (two to four columns) is marked as a
// comparison (class "compare").
func RenderMarkdown(src []byte, files []store.DocFile, fileURL func(string) string) (template.HTML, error) {
	h, _, err := renderMD(src, files, fileURL)
	return h, err
}

func renderMD(src []byte, files []store.DocFile, fileURL func(string) string) (template.HTML, []imgRef, error) {
	var buf bytes.Buffer
	if err := mdRenderer.Render(&buf, src, mdParser.Parse(src)); err != nil {
		return "", nil, err
	}
	known := map[string]store.DocFile{}
	for _, f := range files {
		known[f.Name] = f
	}
	// Sanitize first so every remaining <img> is well-formed, then keep only
	// attachment images.
	clean := policy().SanitizeBytes(buf.Bytes())
	var refs []imgRef
	var out bytes.Buffer
	last := 0
	for _, loc := range imgSrc.FindAllIndex(clean, -1) {
		out.Write(clean[last:loc[0]])
		last = loc[1]
		tag := clean[loc[0]:loc[1]]
		m := srcAttr.FindSubmatch(tag)
		if m == nil {
			continue
		}
		name, err := url.PathUnescape(htmlUnescape(string(m[1])))
		name = strings.TrimPrefix(name, "./")
		f, ok := known[name]
		if err != nil || !ok {
			continue
		}
		alt := ""
		if am := altAttr.FindSubmatch(tag); am != nil {
			alt = string(am[1])
		}
		if strings.TrimSpace(htmlUnescape(alt)) == "" {
			alt = template.HTMLEscapeString(f.Alt)
		}
		plain := strings.TrimSpace(htmlUnescape(alt))
		refs = append(refs, imgRef{Name: name, Alt: plain})
		u := template.HTMLEscapeString(fileURL(name))
		img := `<img src="` + u + `" alt="` + alt + `">`
		// An image that is already inside a link of the author stays as it is.
		before := clean[:loc[0]]
		if bytes.LastIndex(before, []byte("<a ")) > bytes.LastIndex(before, []byte("</a>")) {
			out.WriteString(img)
			continue
		}
		out.WriteString(`<a class="doc-img" href="` + u + `">` + img)
		if utf8.RuneCountInString(plain) > 0 {
			out.WriteString(`<span class="doc-cap" aria-hidden="true">` + alt + `</span>`)
		}
		out.WriteString(`</a>`)
	}
	out.Write(clean[last:])
	res := tableRe.ReplaceAllFunc(out.Bytes(), markComparison)
	return template.HTML(res), refs, nil //nolint:gosec // G203: input is sanitized with bluemonday; only attachment images are re-added with escaped URLs and alt text
}

// markComparison adds class "compare" to a table with two to four columns
// whose body cells each hold exactly one image.
func markComparison(table []byte) []byte {
	cols := len(thRe.FindAll(table, -1))
	body := tbodyRe.FindSubmatch(table)
	if cols < 2 || cols > 4 || body == nil {
		return table
	}
	cells := tdRe.FindAllSubmatch(body[1], -1)
	if len(cells) == 0 || len(cells)%cols != 0 {
		return table
	}
	for _, c := range cells {
		if !imageCell.Match(c[1]) || bytes.Count(c[1], []byte("<img ")) != 1 {
			return table
		}
	}
	return append([]byte(`<table class="compare">`), table[len("<table>"):]...)
}

func htmlUnescape(s string) string {
	r := strings.NewReplacer("&amp;", "&", "&#34;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">")
	return r.Replace(s)
}
