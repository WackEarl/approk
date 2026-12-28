// Package docs stores and renders read-only documents shared by clients.
// Nothing in a document is executable; Markdown is rendered to sanitized
// HTML and only images delivered with the document are shown.
package docs

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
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

// Attachment is an image delivered with a Markdown document. Exactly one of
// Data (base64) and Path (a file below documents.import_dir/<client>/) is
// set.
type Attachment struct {
	Name string `json:"name,omitempty"` // default: the file name of Path
	Mime string `json:"mime,omitempty"` // default: the type found in the bytes
	Data string `json:"data,omitempty"` // base64
	Path string `json:"path,omitempty"`
	Alt  string `json:"alt,omitempty"` // used where the Markdown has no alt text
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
	st            *store.Store
	dir           string
	maxBytes      int
	maxImageBytes int
	maxImages     int
	importDir     string
}

// Defaults of the image limits.
const (
	DefaultMaxImageBytes = 2 << 20
	DefaultMaxImages     = 6
)

// New returns a document store. maxBytes limits the text of a document.
func New(st *store.Store, dir string, maxBytes int) *Store {
	return &Store{st: st, dir: dir, maxBytes: maxBytes, maxImageBytes: DefaultMaxImageBytes, maxImages: DefaultMaxImages}
}

// WithImages sets the limits for images (bytes each, count per document) and
// the directory images may be imported from (empty: path attachments off).
// It returns s.
func (s *Store) WithImages(maxImageBytes, maxImages int, importDir string) *Store {
	s.maxImageBytes, s.maxImages, s.importDir = maxImageBytes, maxImages, importDir
	return s
}

func decode(b64 string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, invalid("content is not valid base64")
	}
	return b, nil
}

func tooLarge(what string, n, limit int) error {
	return fmt.Errorf("%w: %s %d bytes, the limit is %d", ErrTooLarge, what, n, limit)
}

// Create validates and stores a document for a client. It cannot import
// files; see CreateAs.
func (s *Store) Create(ctx context.Context, clientID string, in Input) (*store.Document, error) {
	return s.CreateAs(ctx, clientID, "", in)
}

// CreateAs is Create for the client with this name: attachments with a path
// are read from the client's own directory below the import directory.
func (s *Store) CreateAs(ctx context.Context, clientID, clientName string, in Input) (*store.Document, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 200 || strings.ContainsAny(in.Title, "\r\n") {
		return nil, invalid("title is required (one line, at most 200 characters)")
	}
	if err := action.CheckVisible("title", in.Title); err != nil {
		return nil, invalid("%s", err)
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
		if len(main) > s.maxBytes {
			return nil, tooLarge("the text is", len(main), s.maxBytes)
		}
		if len(in.Attachments) > s.maxImages {
			return nil, invalid("%d attachments, at most %d images are allowed", len(in.Attachments), s.maxImages)
		}
		for _, a := range in.Attachments {
			f, b, err := s.attachment(clientName, a)
			if err != nil {
				return nil, err
			}
			if _, dup := files[f.Name]; dup {
				return nil, invalid("duplicate attachment %s", f.Name)
			}
			files[f.Name] = b
			d.Files = append(d.Files, f)
		}
		if in.Format == FormatMarkdown && len(d.Files) > 0 {
			_, refs, err := renderMD(main, d.Files, func(n string) string { return n })
			if err != nil {
				return nil, err
			}
			for _, r := range refs {
				if r.Alt == "" {
					return nil, invalid("image %s: alt text is required", r.Name)
				}
				if utf8.RuneCountInString(r.Alt) > MaxAltRunes {
					return nil, invalid("image %s: alt text is longer than %d characters", r.Name, MaxAltRunes)
				}
			}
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
		if len(b) > s.maxImageBytes {
			return nil, tooLarge("the image is", len(b), s.maxImageBytes)
		}
		mime, err := checkImage("content", in.Mime, b)
		if err != nil {
			return nil, err
		}
		main, d.Mime = b, mime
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

// attachment checks one attachment and returns its description and bytes.
func (s *Store) attachment(clientName string, a Attachment) (store.DocFile, []byte, error) {
	name := a.Name
	if name == "" && a.Path != "" {
		name = baseName(a.Path)
	}
	if !fileName.MatchString(name) {
		return store.DocFile{}, nil, invalid("attachment name %q is not allowed", name)
	}
	if (a.Data == "") == (a.Path == "") {
		return store.DocFile{}, nil, invalid("attachment %s: send exactly one of data and path", name)
	}
	if utf8.RuneCountInString(a.Alt) > MaxAltRunes {
		return store.DocFile{}, nil, invalid("attachment %s: alt text is longer than %d characters", name, MaxAltRunes)
	}
	if err := action.CheckVisible("attachment "+name+": alt text", a.Alt); err != nil {
		return store.DocFile{}, nil, invalid("%s", err)
	}
	var b []byte
	var err error
	if a.Path != "" {
		b, err = s.readImport(clientName, a.Path, s.maxImageBytes)
	} else {
		if a.Mime != "" && !imageTypes[a.Mime] {
			return store.DocFile{}, nil, invalid("attachment %s: type %q is not allowed (png, jpeg, gif, webp)", name, a.Mime)
		}
		b, err = decode(a.Data)
		if err == nil && len(b) > s.maxImageBytes {
			err = tooLarge("image "+name+" is", len(b), s.maxImageBytes)
		}
	}
	if err != nil {
		return store.DocFile{}, nil, err
	}
	mime, err := checkImage(name, a.Mime, b)
	if err != nil {
		return store.DocFile{}, nil, err
	}
	sum := sha256.Sum256(b)
	return store.DocFile{Name: name, Mime: mime, Size: len(b), Sha256: hex.EncodeToString(sum[:]), Alt: a.Alt}, b, nil
}

// AuditDetails is the text of the audit entry of a shared document: its
// size and, for each image, the SHA-256 of its bytes and the relative path
// it was imported from. It holds no file content.
func AuditDetails(d *store.Document, in Input) string {
	var out strings.Builder
	fmt.Fprintf(&out, "document=%s format=%s size=%d", d.ID, d.Format, d.Size)
	if len(d.Files) == 0 {
		return out.String()
	}
	fmt.Fprintf(&out, " files=%d", len(d.Files))
	for i, f := range d.Files {
		fmt.Fprintf(&out, " %s:%s", f.Name, f.Sha256)
		if i < len(in.Attachments) && in.Attachments[i].Path != "" {
			out.WriteString("(path=" + in.Attachments[i].Path + ")")
		}
	}
	return out.String()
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
