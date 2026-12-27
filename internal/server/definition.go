package server

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
)

// fileView is a file of an action as the pages show it.
type fileView struct {
	Name   string
	Size   int
	SHA256 string
	// Binary is true when Text has bytes written as <0x...>.
	Binary bool
	// Text is the whole content, never cut.
	Text string
	// Error says why there is no content (a stored definition that does not
	// validate).
	Error string
}

func newFileView(f action.File) fileView {
	data, err := action.FileData(f)
	if err != nil {
		return fileView{Name: f.Name, Error: err.Error()}
	}
	h := sha256.Sum256(data)
	return fileView{Name: f.Name, Size: len(data), SHA256: hex.EncodeToString(h[:]), Binary: action.IsBinary(data), Text: fileText(data)}
}

// fileText returns data as text. The bytes that are not text (invalid UTF-8 and
// NUL) are written as <0x...>, neighbours in one mark, so that a binary file
// does not grow to many times its size. Every other character stays: the hidden
// ones are made visible by visibleControls, as in every text of a page.
func fileText(data []byte) string {
	if !action.IsBinary(data) {
		return string(data)
	}
	var b strings.Builder
	b.Grow(2 * len(data))
	raw := 0 // start of the bytes that are not text yet
	flush := func(end int) {
		if raw < end {
			fmt.Fprintf(&b, "<0x%X>", data[raw:end])
		}
	}
	for i := 0; i < len(data); {
		r, n := utf8.DecodeRune(data[i:])
		if r != 0 && (r != utf8.RuneError || n > 1) {
			flush(i)
			b.Write(data[i : i+n])
			raw = i + n
		}
		i += n
	}
	flush(len(data))
	return b.String()
}

// defaultView is the default of a parameter as the pages show it.
type defaultView struct {
	// Hidden is true for a secret parameter; Text is empty then.
	Hidden bool
	// Text is the value as a script gets it.
	Text string
}

// newDefaultView returns nil when the parameter has no default. A default can
// be false, 0 or an empty text.
func newDefaultView(p action.Param) *defaultView {
	switch {
	case p.Default == nil:
		return nil
	case p.Secret:
		return &defaultView{Hidden: true}
	}
	if v, err := action.ResolveParams([]action.Param{p}, nil); err == nil {
		return &defaultView{Text: v[p.Name]}
	}
	return &defaultView{Text: fmt.Sprint(p.Default)}
}
