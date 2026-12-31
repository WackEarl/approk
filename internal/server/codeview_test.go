package server

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/highlight"
)

var (
	preRe     = regexp.MustCompile(`(?s)<pre class="code">(.*?)</pre>`)
	codeTagRe = regexp.MustCompile(`</?span( class="hl-[a-z]+")?>`)
	scriptRe  = regexp.MustCompile(`(?s)<summary>([A-Z][a-z ]+) <small class="muted">· ([^<]*)</small></summary>(<pre class="code">.*?</pre>)`)
)

// uncoloured returns a page without the spans of its scripts.
func uncoloured(page string) string { return codeTagRe.ReplaceAllString(page, "") }

// preText is the text a browser shows for a <pre> with a script. Any markup in
// it besides the coloured spans is an error.
func preText(t *testing.T, pre string) string {
	t.Helper()
	m := preRe.FindStringSubmatch(pre)
	if m == nil {
		t.Fatalf("no script in %.200q", pre)
	}
	s := uncoloured(strings.TrimPrefix(m[1], "\n"))
	if strings.Contains(s, "<") {
		t.Errorf("markup in a script: %.300q", s)
	}
	return html.UnescapeString(s)
}

// codePages returns the four pages that show scripts, for an action that mod
// has changed.
func codePages(t *testing.T, en *env, mod func(a *action.Action)) map[string]string {
	t.Helper()
	alice := webLogin(t, en, "alice")
	out := map[string]string{}
	for name, path := range definitionPaths(t, en, mod) {
		st, page := alice.page(path)
		if st != 200 {
			t.Fatalf("%s: %d", name, st)
		}
		out[name] = page
	}
	return out
}

// allScripts gives the part a script of its own in every place that has one.
func allScripts(language string, code func(place string) string) func(a *action.Action) {
	test := func(place string) *action.Script {
		return &action.Script{Run: code(place), Retries: 1, Interval: action.Duration(time.Second), Timeout: action.Duration(time.Second)}
	}
	return func(a *action.Action) {
		p := &a.Parts[0]
		p.Language, p.Code, p.Precheck, p.Test = language, code("Code"), code("Precheck"), test("Test")
		p.Revert = &action.Step{Run: code("Revert"), Test: test("Revert test")}
		p.Backup = &action.Step{Run: code("Backup"), Test: test("Backup test")}
	}
}

// Every script on the four pages names its language and shows exactly its text,
// with colours when the language has some. Hidden characters are visible, and
// markup in a script is text.
func TestHighlightOnEveryPage(t *testing.T) {
	t.Parallel()
	places := []string{"Code", "Precheck", "Test", "Revert", "Revert test", "Backup", "Backup test"}
	markup := "\n# <img src=x onerror=alert(1)> </pre></span>\necho   \"a&b\" '&lt;' # end\nif true; then exit 1; fi\n\n"
	// Only a run or a submission from before the check has these.
	hidden := strings.NewReplacer("\n", "\r\n", "&b", "\u202e&b", "end", "end\u200b").Replace(markup)
	for _, c := range []struct {
		language string
		colours  bool
	}{{"bash", true}, {"sh", true}, {"python", true}, {"docker", false}, {"http", false}, {"mcp", false}} {
		for what, script := range map[string]string{"markup": markup, "hidden characters": hidden} {
			t.Run(c.language+" "+what, func(t *testing.T) {
				code := func(place string) string { return script + "# " + place }
				for name, page := range codePages(t, newEnv(t, hello()), allScripts(c.language, code)) {
					if name == "action" && what != "markup" {
						continue // such a version is not loaded, so its page has no scripts
					}
					seen := map[string]bool{}
					for _, m := range scriptRe.FindAllStringSubmatch(page, -1) {
						place := m[1]
						seen[place] = true
						if language, _, _ := strings.Cut(m[2], " ·"); language != c.language {
							t.Errorf("%s, %s: language %q", name, place, m[2])
						}
						if got, want := preText(t, m[3]), visibleControls(code(place)); got != want {
							t.Errorf("%s, %s: text %q, want %q", name, place, got, want)
						}
						if coloured := strings.Contains(m[3], `<span class="hl-`); coloured != c.colours {
							t.Errorf("%s, %s: colours %v", name, place, coloured)
						}
					}
					for _, place := range places {
						if !seen[place] {
							t.Errorf("%s lacks %s", name, place)
						}
					}
					contains(t, page, "· "+c.language+" · 6 lines</small>")
					if what != "markup" {
						contains(t, page, "&lt;U&#43;000D&gt;", hiddenMarker)
					}
					if shell := c.language == "bash" || c.language == "sh"; shell != strings.Contains(page, `<div class="formatted" hidden>`) {
						t.Errorf("%s: formatted versions: want %v", name, shell)
					}
					lacks(t, page, "style=", "<img src=x", "\r", "\u202e", "\u200b")
				}
			})
		}
	}
}

// What takes too long or is too long is shown plain, never as an error page,
// and the page does not wait longer than the budget.
func TestHighlightFallsBackOnThePages(t *testing.T) {
	t.Parallel()
	messy := "if true;then\necho   hi\nfi\n"
	en := newEnv(t, hello())
	check := func(name, code string, colours bool) {
		t.Helper()
		for page, body := range codePages(t, en, func(a *action.Action) { a.Parts[0].Code = code }) {
			scripts := scriptRe.FindAllStringSubmatch(body, -1)
			if len(scripts) == 0 {
				t.Fatalf("%s, %s: no script", name, page)
			}
			if got := preText(t, scripts[0][3]); got != visibleControls(code) {
				t.Errorf("%s, %s: the text changed", name, page)
			}
			if got := strings.Contains(scripts[0][3], "hl-"); got != colours {
				t.Errorf("%s, %s: colours %v", name, page, got)
			}
			if form := strings.Contains(body, `id="code-view"`); form != colours {
				t.Errorf("%s, %s: formatted versions %v", name, page, form)
			}
		}
	}
	check("short", messy, true)
	check("too long", messy+strings.Repeat("#", highlight.MaxChars), false)
	en = newEnv(t, hello())
	en.s.codeBudget = 0
	check("no time", messy, false)
	en = newEnv(t, hello())
	en.s.codeBudget = time.Nanosecond
	check("hardly any time", messy, false)
}

// A page with scripts of the longest size that nest as deeply as they can comes
// back in time.
func TestHighlightNestedOnThePages(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	var slowest time.Duration
	for _, open := range []string{"(", "$(", "(("} {
		code := strings.Repeat(open, highlight.MaxChars/len(open))
		paths := definitionPaths(t, en, allScripts("bash", func(place string) string { return code[:len(code)-len(place)] + place }))
		alice := webLogin(t, en, "alice")
		for name, path := range paths {
			start := time.Now()
			st, page := alice.page(path)
			slowest = max(slowest, time.Since(start))
			if st != 200 || !strings.Contains(html.UnescapeString(uncoloured(page)), code[:len(code)-4]+"Code") {
				t.Errorf("%s, %q: status %d or not the text", name, open, st)
			}
		}
	}
	t.Logf("slowest page: %v", slowest)
}

// The spans of the page are the visible text of the script, whatever is in it.
func FuzzHighlight(f *testing.F) {
	for _, s := range []string{"", "echo hi\n", "\n\r\n# a\r", "\u202e\u200b\x00", "<b>&amp;</b>", "cat <<E\n$(a)\nE", "f'{x!r}' '''", "if true;then\n  a;fi", "$((((", "é\U0001F600"} {
		f.Add(s, uint8(0))
		f.Add(s, uint8(2))
	}
	if err := highlight.Load(); err != nil {
		f.Fatal(err)
	}
	p, err := loadPages(nil)
	if err != nil {
		f.Fatal(err)
	}
	layout := p.t["run"]
	f.Fuzz(func(t *testing.T, code string, n uint8) {
		if !utf8.ValidString(code) || code == "" {
			return // a definition is JSON or YAML: always UTF-8
		}
		language := []string{"bash", "sh", "python", "docker"}[n%4]
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		show := func(code string) {
			text := plainCode(code)
			if spans, ok := highlight.Code(ctx, language, code); ok {
				text = spans
			}
			var b strings.Builder
			if err := layout.ExecuteTemplate(&b, "code", text); err != nil {
				t.Fatal(err)
			}
			if got, want := preText(t, b.String()), visibleControls(code); got != want {
				t.Fatalf("%s: %q is shown as %q", language, want, got)
			}
		}
		show(code)
		if formatted, ok := highlight.Format(ctx, language, code); ok {
			show(formatted)
		}
	})
}

var formattedRe = regexp.MustCompile(`(?s)<div class="formatted"( hidden)?><p class="formatted-note">Formatted, not what runs</p>(<pre class="code">.*?</pre>)</div>`)

const (
	uglyCode   = "if true;then\necho   \"a\" # why\nfi\n"
	prettyCode = "if true; then\n  echo \"a\" # why\nfi\n"
)

func formattedBox(page string) (found, checked bool) {
	m := regexp.MustCompile(`<input type="checkbox" name="formatted" value="1"( checked)?>`).FindStringSubmatch(page)
	return m != nil, m != nil && m[1] != ""
}

// The formatted version is below the original, off by default, and the choice
// is remembered in a cookie. The original is always there, first.
func TestFormattedViewCookie(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	paths := definitionPaths(t, en, func(a *action.Action) { a.Parts[0].Code = uglyCode })
	for _, user := range []string{"victor", "alice", "admin"} {
		c := webLogin(t, en, user)
		check := func(on bool) {
			t.Helper()
			for name, path := range paths {
				st, page := c.page(path)
				if found, checked := formattedBox(page); st != 200 || !found || checked != on {
					t.Fatalf("%s, %s: status %d, checkbox %v, ticked %v, want %v", user, name, st, found, checked, on)
				}
				m := formattedRe.FindAllStringSubmatchIndex(page, -1)
				if len(m) != 1 {
					t.Fatalf("%s, %s: %d formatted versions, want 1 (the other scripts are formatted already)", user, name, len(m))
				}
				if hidden := m[0][2] >= 0; hidden == on {
					t.Errorf("%s, %s: hidden %v", user, name, hidden)
				}
				if got := preText(t, page[m[0][4]:m[0][5]]); got != visibleControls(prettyCode) || !strings.Contains(page[m[0][4]:m[0][5]], "hl-") {
					t.Errorf("%s, %s: formatted %q", user, name, got)
				}
				o := scriptRe.FindStringSubmatchIndex(page)
				if o[1] != m[0][0] || preText(t, page[o[6]:o[7]]) != visibleControls(uglyCode) {
					t.Errorf("%s, %s: the original is not directly above", user, name)
				}
			}
		}
		set := func(v url.Values) {
			t.Helper()
			v.Set("next", paths["run"]+"#code-view")
			if st, loc, _ := c.form("/formatted", v); st != 303 || loc != v.Get("next") {
				t.Fatalf("%s: %d %q", user, st, loc)
			}
		}
		check(false)
		set(url.Values{"formatted": {"1"}})
		check(true)
		set(url.Values{})
		check(false)
	}
}

// The attributes of the cookie are those of the other remembered checkbox.
func TestFormattedViewCookieAttributes(t *testing.T) {
	t.Parallel()
	alice := webLogin(t, newEnv(t), "alice")
	post := func(v url.Values) *http.Cookie {
		t.Helper()
		v.Set("csrf", alice.csrf)
		resp := alice.req("POST", "/formatted", strings.NewReader(v.Encode()), "application/x-www-form-urlencoded")
		for _, c := range resp.Cookies() {
			if c.Name == formattedCookie {
				return c
			}
		}
		t.Fatal("no cookie")
		return nil
	}
	if c := post(url.Values{"formatted": {"1"}}); c.Value != "1" || c.MaxAge <= 0 || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Errorf("on: %+v", c)
	}
	if c := post(url.Values{"formatted": {"yes"}}); c.Value != "" || c.MaxAge >= 0 {
		t.Errorf("off: %+v", c)
	}
}

// Without the CSRF token or without a session nothing is stored, and the way
// back never leaves the site.
func TestFormattedViewPostIsGuarded(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	alice := webLogin(t, en, "alice")
	resp := alice.req("POST", "/formatted", strings.NewReader("formatted=1&next=%2Fruns"), "application/x-www-form-urlencoded")
	if resp.StatusCode != http.StatusForbidden || len(resp.Cookies()) != 0 {
		t.Errorf("without the token: %d, cookies %v", resp.StatusCode, resp.Cookies())
	}
	anon := &caller{en: en, hc: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	resp = anon.req("POST", "/formatted", strings.NewReader("formatted=1"), "application/x-www-form-urlencoded")
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "/login") || len(resp.Cookies()) != 0 {
		t.Errorf("without a session: %d %q, cookies %v", resp.StatusCode, loc, resp.Cookies())
	}
	for next, want := range map[string]string{
		"https://evil.example/x": "/", "//evil.example": "/", `/\evil.example`: "/", "": "/", "javascript:alert(1)": "/",
		"/runs/r1?part=a#code-view": "/runs/r1?part=a#code-view",
	} {
		if st, loc, _ := alice.form("/formatted", url.Values{"next": {next}}); st != 303 || loc != want {
			t.Errorf("next %q: %d %q, want %q", next, st, loc, want)
		}
	}
}

// A page without a formatted version has no checkbox, also when it is on.
func TestFormattedViewOnlyWhereThereIsOne(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	alice := webLogin(t, en, "alice")
	if st, _, _ := alice.form("/formatted", url.Values{"formatted": {"1"}}); st != 303 {
		t.Fatalf("turn on: %d", st)
	}
	for name, c := range map[string][2]string{
		"python":            {"python", "x   = 1\n"},
		"docker":            {"docker", "restart   web\n"},
		"formatted already": {"bash", prettyCode},
		"does not parse":    {"bash", "if   true\n"},
	} {
		for page, path := range definitionPaths(t, en, func(a *action.Action) { a.Parts[0].Language, a.Parts[0].Code = c[0], c[1] }) {
			st, body := alice.page(path)
			if st != 200 {
				t.Fatalf("%s, %s: %d", name, page, st)
			}
			if found, _ := formattedBox(body); found || strings.Contains(body, `class="formatted"`) {
				t.Errorf("%s, %s: a formatted version", name, page)
			}
			if got := preText(t, scriptRe.FindStringSubmatch(body)[3]); got != visibleControls(c[1]) {
				t.Errorf("%s, %s: text %q", name, page, got)
			}
		}
	}
}

// The checkbox has a form of its own, before the one that approves, and the way
// back is the page without the message of the last action.
func TestFormattedViewFormIsSeparate(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	alice := webLogin(t, en, "alice")
	paths := definitionPaths(t, en, func(a *action.Action) { a.Parts[0].Code = uglyCode })
	for name, path := range paths {
		_, page := alice.page(path + "?part=greet&msg=Done&kind=note")
		i := strings.Index(page, `<form method="post" action="/formatted"`)
		if i < 0 {
			t.Fatalf("%s: no form", name)
		}
		if strings.LastIndex(page[:i], "<form") > strings.LastIndex(page[:i], "</form>") {
			t.Errorf("%s: the form is inside of another one", name)
		}
		if j := strings.Index(page, `id="approve"`); j >= 0 && j < i {
			t.Errorf("%s: the form is after the one that approves", name)
		}
		contains(t, page, `<input type="hidden" name="next" value="`+esc(path)+`?part=greet#code-view">`)
	}
}
