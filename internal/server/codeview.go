package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/highlight"
)

// The scripts of the part cards: colours, and on request a formatted version
// below the original (internal/highlight). Both are made for the page only. The
// original is always there and is what is approved, hashed, stored and run.

// formattedCookie remembers the choice "Also show formatted code" in this
// browser. Only the value 1 means on.
const formattedCookie = "approk_formatted"

// codeText is a script of a page. The spans add up to its text.
type codeText []highlight.Span

// Lead is a line break for a text that starts with one: a browser drops the
// first line break after <pre>.
func (c codeText) Lead() string {
	if len(c) > 0 && c[0].Class == "" && strings.HasPrefix(c[0].Text, "\n") {
		return "\n"
	}
	return ""
}

// shownScript is a script as the page shows it. Formatted is empty when there
// is no formatted version.
type shownScript struct{ Code, Formatted codeText }

type scriptKey struct{ language, code string }

// codeView has the scripts of one page.
type codeView struct {
	// Formatted is the choice of this browser, Any whether a script of the
	// page has a formatted version.
	Formatted, Any bool
	// Back is the address of the page, for the form without JavaScript.
	Back    string
	scripts map[scriptKey]shownScript
}

// Of returns a script of the page, plain when it has no colours.
func (v *codeView) Of(language, code string) shownScript {
	if v != nil {
		if s, ok := v.scripts[scriptKey{language, code}]; ok {
			return s
		}
	}
	return shownScript{Code: plainCode(code)}
}

func plainCode(code string) codeText {
	if code == "" {
		return nil
	}
	return codeText{{Text: code}}
}

// newCodeView prepares the scripts of a. Colours come first for all of them,
// then the formatted versions; what is not ready after s.codeBudget stays plain
// and without a formatted version.
func (s *Server) newCodeView(r *http.Request, a *action.Action) *codeView {
	v := &codeView{Formatted: rememberedChoice(r, formattedCookie), Back: codeViewBack(r), scripts: map[scriptKey]shownScript{}}
	ctx, cancel := context.WithTimeout(r.Context(), s.codeBudget)
	defer cancel()
	colours := func(language, code string) codeText {
		if spans, ok := highlight.Code(ctx, language, code); ok {
			return spans
		}
		return plainCode(code)
	}
	var keys []scriptKey
	for _, p := range a.Parts {
		for _, code := range p.Scripts() {
			k := scriptKey{p.Language, code}
			if _, ok := v.scripts[k]; !ok {
				keys = append(keys, k)
				v.scripts[k] = shownScript{Code: colours(k.language, k.code)}
			}
		}
	}
	for _, k := range keys {
		if text, ok := highlight.Format(ctx, k.language, k.code); ok {
			sh := v.scripts[k]
			sh.Formatted = colours(k.language, text)
			v.scripts[k], v.Any = sh, true
		}
	}
	return v
}

// codeViewBack is the address of the page without the message of the last
// action, and with the place of the checkbox.
func codeViewBack(r *http.Request) string {
	u := *r.URL
	q := u.Query()
	q.Del("msg")
	q.Del("kind")
	u.RawQuery = q.Encode()
	return u.RequestURI() + "#code-view"
}

// webFormatted stores the choice "Also show formatted code" and goes back to
// the page. It changes nothing but the cookie, so every signed-in user may.
func (s *Server) webFormatted(w http.ResponseWriter, r *http.Request, _ *principal) error {
	s.rememberChoice(w, r, formattedCookie, r.PostFormValue("formatted") == "1")
	redirect(w, r, safeNext(r.PostFormValue("next")), "")
	return nil
}
