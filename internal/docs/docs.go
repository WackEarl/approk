// Package docs stores and renders read-only documents shared by clients.
// Nothing in a document is executable; Markdown is rendered to sanitized
// HTML and only images delivered with the document are shown.
package docs

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark/v2/extension"
	"github.com/yuin/goldmark/v2/parser"
	htmlrender "github.com/yuin/goldmark/v2/renderer/html"

	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// Formats.
const (
	FormatMarkdown = "markdown"
	FormatText     = "text"
	FormatImage    = "image"
)

// Image types that are safe to serve inline. SVG is excluded because it can
// carry scripts.
var imageTypes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

var fileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// ErrInvalid marks a rejected document; the message is safe to show.
var ErrInvalid = errors.New("invalid document")

// ErrTooLarge marks a document over the size limit. It also matches
// ErrInvalid.
var ErrTooLarge = fmt.Errorf("%w: too large", ErrInvalid)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Attachment is an image delivered with a Markdown document.
type Attachment struct {
	Name string `json:"name"`
	Mime string `json:"mime"`
	Data string `json:"data"` // base64
}

// Input is a document submission.
type Input struct {
	Title       string       `json:"title"`
	Format      string       `json:"format"`
	Content     string       `json:"content"`        // text, or base64 for images
	Mime        string       `json:"mime,omitempty"` // images only
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Store writes document content below dir.
type Store struct {
	st       *store.Store
	dir      string
	maxBytes int
}

// New returns a document store.
func New(st *store.Store, dir string, maxBytes int) *Store {
	return &Store{st: st, dir: dir, maxBytes: maxBytes}
}

func decode(b64 string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, invalid("content is not valid base64")
	}
	return b, nil
}

// Create validates and stores a document for a client.
func (s *Store) Create(ctx context.Context, clientID string, in Input) (*store.Document, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 200 || strings.ContainsAny(in.Title, "\r\n") {
		return nil, invalid("title is required (one line, at most 200 characters)")
	}
	var main []byte
	files := map[string][]byte{}
	d := &store.Document{ID: ulid.New(), ClientID: clientID, Title: in.Title, Format: in.Format, Files: []store.DocFile{}}
	switch in.Format {
	case FormatMarkdown, FormatText:
		if !utf8.ValidString(in.Content) || strings.ContainsRune(in.Content, 0) {
			return nil, invalid("content must be UTF-8 text")
		}
		main = []byte(in.Content)
		if in.Format == FormatText && len(in.Attachments) > 0 {
			return nil, invalid("attachments are only allowed for markdown")
		}
		for _, a := range in.Attachments {
			if !fileName.MatchString(a.Name) {
				return nil, invalid("attachment name %q is not allowed", a.Name)
			}
			if !imageTypes[a.Mime] {
				return nil, invalid("attachment %s: type %q is not allowed (png, jpeg, gif, webp)", a.Name, a.Mime)
			}
			if _, dup := files[a.Name]; dup {
				return nil, invalid("duplicate attachment %s", a.Name)
			}
			b, err := decode(a.Data)
			if err != nil {
				return nil, err
			}
			files[a.Name] = b
			d.Files = append(d.Files, store.DocFile{Name: a.Name, Mime: a.Mime, Size: len(b)})
		}
	case FormatImage:
		if !imageTypes[in.Mime] {
			return nil, invalid("image type %q is not allowed (png, jpeg, gif, webp)", in.Mime)
		}
		if len(in.Attachments) > 0 {
			return nil, invalid("attachments are only allowed for markdown")
		}
		b, err := decode(in.Content)
		if err != nil {
			return nil, err
		}
		main, d.Mime = b, in.Mime
	default:
		return nil, invalid("format must be markdown, text or image")
	}
	if len(main) == 0 {
		return nil, invalid("content is empty")
	}
	d.Size = len(main)
	for _, f := range d.Files {
		d.Size += f.Size
	}
	if d.Size > s.maxBytes {
		return nil, fmt.Errorf("%w: %d bytes, the limit is %d", ErrTooLarge, d.Size, s.maxBytes)
	}
	d.Path = filepath.Join(s.dir, d.ID)
	if err := os.MkdirAll(filepath.Join(d.Path, "files"), 0o750); err != nil {
		return nil, err
	}
	err := os.WriteFile(filepath.Join(d.Path, "content"), main, 0o640) //nolint:gosec // G306: mode kept so existing installations are unchanged; the directory is 0750
	for name, b := range files {
		if err == nil {
			err = os.WriteFile(filepath.Join(d.Path, "files", name), b, 0o640) //nolint:gosec // G306: mode kept so existing installations are unchanged; the directory is 0750
		}
	}
	if err == nil {
		err = s.st.CreateDocument(ctx, d)
	}
	if err != nil {
		os.RemoveAll(d.Path)
		return nil, err
	}
	return d, nil
}

// Content returns the stored main content.
func (s *Store) Content(d *store.Document) ([]byte, error) {
	return os.ReadFile(filepath.Join(d.Path, "content"))
}

// File returns an attachment and its type.
func (s *Store) File(d *store.Document, name string) ([]byte, string, error) {
	for _, f := range d.Files {
		if f.Name == name && fileName.MatchString(name) {
			b, err := os.ReadFile(filepath.Join(d.Path, "files", name))
			return b, f.Mime, err
		}
	}
	return nil, "", store.ErrNotFound
}

// Remove deletes a document and its files.
func (s *Store) Remove(ctx context.Context, d *store.Document) error {
	if err := os.RemoveAll(d.Path); err != nil {
		return err
	}
	// The files are gone: the row must go too, or the document would
	// point at nothing. The write does not depend on the caller's context.
	return s.st.RemoveDocument(context.WithoutCancel(ctx), d.ID)
}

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
	p.AddTargetBlankToFullyQualifiedLinks(true)
	return p
}

var (
	imgSrc  = regexp.MustCompile(`<img\b[^>]*>`)
	srcAttr = regexp.MustCompile(`\bsrc="([^"]*)"`)
	altAttr = regexp.MustCompile(`\balt="([^"]*)"`)
)

// RenderMarkdown turns Markdown into sanitized HTML. Images are kept only
// when they reference an attachment of the document; their src is
// rewritten to fileURL(name). Raw HTML in the source is escaped by goldmark
// (unsafe mode off) and the result is sanitized again.
func RenderMarkdown(src []byte, files []store.DocFile, fileURL func(string) string) (template.HTML, error) {
	var buf bytes.Buffer
	if err := mdRenderer.Render(&buf, src, mdParser.Parse(src)); err != nil {
		return "", err
	}
	known := map[string]bool{}
	for _, f := range files {
		known[f.Name] = true
	}
	// Sanitize first so every remaining <img> is well-formed, then keep only
	// attachment images.
	clean := policy().SanitizeBytes(buf.Bytes())
	out := imgSrc.ReplaceAllFunc(clean, func(tag []byte) []byte {
		m := srcAttr.FindSubmatch(tag)
		if m == nil {
			return nil
		}
		name, err := url.PathUnescape(htmlUnescape(string(m[1])))
		name = strings.TrimPrefix(name, "./")
		if err != nil || !known[name] {
			return nil
		}
		alt := altAttr.FindSubmatch(tag)
		a := ""
		if alt != nil {
			a = string(alt[1])
		}
		return []byte(`<img src="` + template.HTMLEscapeString(fileURL(name)) + `" alt="` + a + `">`)
	})
	return template.HTML(out), nil //nolint:gosec // G203: input is sanitized with bluemonday; only attachment images are re-added with escaped URLs
}

func htmlUnescape(s string) string {
	r := strings.NewReplacer("&amp;", "&", "&#34;", `"`, "&#39;", "'", "&lt;", "<", "&gt;", ">")
	return r.Replace(s)
}
