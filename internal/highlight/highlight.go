// Package highlight prepares scripts for the pages: it splits a script into
// coloured spans and makes a formatted version of a shell script.
//
// Both are only for reading. A person approves the text of the script, so the
// spans of Code always add up to exactly that text; when they do not, or when
// anything goes wrong or takes too long, there are no spans and the page shows
// the plain text.
package highlight

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alecthomas/chroma/v3"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// MaxChars is the longest script, in characters, that gets colours and a
	// formatted version. It also limits the formatted version itself: the
	// indentation of deeply nested code can be much longer than the code.
	MaxChars = 20000
	// matchTimeout limits one regular expression of a lexer.
	matchTimeout = 100 * time.Millisecond
	// maxWorkers limits the scripts that are worked on at the same time, also
	// those that nobody waits for any more.
	maxWorkers = 4
)

// Span is a piece of a script. Class is a CSS class (hl-...) or empty.
type Span struct{ Class, Text string }

//go:embed lexers/*.xml
var lexerFS embed.FS

// lexers has the lexers by language. MatchTimeout is a global of chroma that
// is read when a lexer is first used, so it is set here, once.
var lexers = sync.OnceValues(func() (map[string]chroma.Lexer, error) {
	chroma.MatchTimeout = matchTimeout
	out := map[string]chroma.Lexer{}
	for file, languages := range map[string][]string{"bash": {"bash", "sh"}, "python": {"python"}} {
		l, err := chroma.NewXMLLexer(lexerFS, "lexers/"+file+".xml")
		if err != nil {
			return nil, err
		}
		if _, err := l.Tokenise(""); err != nil { // compiles the rules
			return nil, err
		}
		for _, name := range languages {
			out[name] = l
		}
	}
	return out, nil
})

// Load prepares the lexers, so that the first page does not wait for it.
func Load() error {
	_, err := lexers()
	return err
}

var (
	errTooLong = errors.New("too long")
	errChanged = errors.New("the tokens are not the text")
)

// Code splits a script into spans that add up to exactly code. It reports
// false when there are none: another language, a text that is too long, an
// error, or when ctx ends first.
func Code(ctx context.Context, language, code string) ([]Span, bool) {
	if code == "" || utf8.RuneCountInString(code) > MaxChars {
		return nil, false
	}
	ls, err := lexers()
	if err != nil || ls[language] == nil {
		return nil, false
	}
	return bounded(ctx, func() ([]Span, error) { return spans(ctx, ls[language], code) })
}

func spans(ctx context.Context, l chroma.Lexer, code string) ([]Span, error) {
	// Without WithEnsureLF(false) chroma turns a carriage return into a line
	// feed, and the page would not show that it is there.
	tokens, err := l.Tokenise(code, chroma.WithEnsureLF(false))
	if err != nil {
		return nil, err
	}
	var out []Span
	var text strings.Builder // of the last span
	flush := func() {
		if len(out) > 0 {
			out[len(out)-1].Text = text.String()
			text.Reset()
		}
	}
	for t := range tokens {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if t.Value == "" {
			continue
		}
		if class := classOf(t.Type); len(out) == 0 || out[len(out)-1].Class != class {
			flush()
			out = append(out, Span{Class: class})
		}
		text.WriteString(t.Value)
	}
	flush()
	if !sameText(out, code) {
		return nil, errChanged
	}
	return out, nil
}

// sameText reports whether the spans add up to exactly text.
func sameText(spans []Span, text string) bool {
	for _, s := range spans {
		rest, ok := strings.CutPrefix(text, s.Text)
		if !ok {
			return false
		}
		text = rest
	}
	return text == ""
}

func classOf(t chroma.TokenType) string {
	switch {
	case t.InCategory(chroma.Comment):
		return "hl-comment"
	case t.InCategory(chroma.Keyword), t == chroma.OperatorWord:
		return "hl-keyword"
	case t.InSubCategory(chroma.LiteralString):
		return "hl-string"
	case t.InSubCategory(chroma.LiteralNumber):
		return "hl-number"
	case t.InSubCategory(chroma.NameVariable):
		return "hl-variable"
	case t == chroma.NameBuiltin, t.InSubCategory(chroma.NameFunction), t == chroma.NameClass, t == chroma.NameDecorator:
		return "hl-name"
	}
	return ""
}

// Format returns a shell script with uniform indentation and spacing. It
// reports false when there is none: another language, a script that the parser
// does not read, one that is formatted already, a text that is too long, or
// when ctx ends first. The result is for reading only and never runs.
func Format(ctx context.Context, language, code string) (string, bool) {
	variant := syntax.LangBash
	switch language {
	case "bash":
	case "sh":
		variant = syntax.LangPOSIX
	default:
		return "", false
	}
	if utf8.RuneCountInString(code) > MaxChars {
		return "", false
	}
	out, ok := bounded(ctx, func() (string, error) { return format(ctx, variant, code) })
	if !ok || strings.TrimRight(out, "\n") == strings.TrimRight(code, "\n") {
		return "", false
	}
	return out, true
}

func format(ctx context.Context, variant syntax.LangVariant, code string) (string, error) {
	f, err := syntax.NewParser(syntax.KeepComments(true), syntax.Variant(variant)).Parse(strings.NewReader(code), "")
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var b shortBuffer
	if err := syntax.NewPrinter(syntax.Indent(2)).Print(&b, f); err != nil {
		return "", err
	}
	if utf8.RuneCount(b.Bytes()) > MaxChars {
		return "", errTooLong
	}
	return b.String(), nil
}

// shortBuffer refuses to grow beyond what MaxChars can need.
type shortBuffer struct{ bytes.Buffer }

func (b *shortBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > MaxChars*utf8.UTFMax {
		return 0, errTooLong
	}
	return b.Buffer.Write(p)
}

var workers = make(chan struct{}, maxWorkers)

// bounded returns the result of f, or false when f fails or panics or when ctx
// ends first. f then goes on alone until it notices: a lexer after its current
// token, the formatter at its end. MaxChars keeps that short.
func bounded[T any](ctx context.Context, f func() (T, error)) (T, bool) {
	type result struct {
		v   T
		err error
	}
	var none T
	if ctx.Err() != nil {
		return none, false
	}
	select {
	case workers <- struct{}{}:
	case <-ctx.Done():
		return none, false
	}
	done := make(chan result, 1)
	go func() {
		var r result
		defer func() {
			// chroma panics when a regular expression takes too long. Here
			// nothing else would recover it, and approk would end.
			if p := recover(); p != nil {
				r.err = fmt.Errorf("panic: %v", p)
			}
			<-workers
			done <- r
		}()
		r.v, r.err = f()
	}()
	select {
	case r := <-done:
		return r.v, r.err == nil
	case <-ctx.Done():
		return none, false
	}
}
