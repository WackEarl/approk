package server

import (
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// cssBlocks splits a stylesheet into (prelude, body) pairs of its top-level
// rules and at-rules. Nested blocks inside an at-rule are returned with the
// at-rule prelude joined by " > ". Comments are removed first.
func cssBlocks(css string) [][2]string {
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	var out [][2]string
	var walk func(s, prefix string)
	walk = func(s, prefix string) {
		for {
			open := strings.Index(s, "{")
			if open < 0 {
				return
			}
			depth, end := 0, -1
			for i := open; i < len(s); i++ {
				if s[i] == '{' {
					depth++
				} else if s[i] == '}' {
					depth--
					if depth == 0 {
						end = i
						break
					}
				}
			}
			if end < 0 {
				return
			}
			prelude := strings.Join(strings.Fields(s[:open]), " ")
			if prefix != "" {
				prelude = prefix + " > " + prelude
			}
			body := s[open+1 : end]
			if strings.HasPrefix(strings.TrimSpace(s[:open]), "@media") {
				walk(body, prelude)
			} else {
				out = append(out, [2]string{prelude, body})
			}
			s = s[end+1:]
		}
	}
	walk(css, "")
	return out
}

var cssDecl = regexp.MustCompile(`(?:^|;)\s*([\w-]+)\s*:\s*([^;]+)`)

func cssDecls(body string) map[string]string {
	out := map[string]string{}
	for _, m := range cssDecl.FindAllStringSubmatch(body, -1) {
		out[m[1]] = strings.TrimSpace(m[2])
	}
	return out
}

func normHex(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	if len(c) == 4 && c[0] == '#' {
		return "#" + strings.Repeat(c[1:2], 2) + strings.Repeat(c[2:3], 2) + strings.Repeat(c[3:4], 2)
	}
	return c
}

var cssVarRef = regexp.MustCompile(`^var\(\s*(--[\w-]+)\s*\)$`)

// resolveColour turns a declaration value (#hex or var(--x)) into #rrggbb.
func resolveColour(v string, vars map[string]string) string {
	if m := cssVarRef.FindStringSubmatch(strings.TrimSpace(v)); m != nil {
		v = vars[m[1]]
	}
	return normHex(v)
}

func relLuminance(hex string) float64 {
	f := func(s string) float64 {
		v, _ := strconv.ParseUint(s, 16, 8)
		c := float64(v) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*f(hex[1:3]) + 0.7152*f(hex[3:5]) + 0.0722*f(hex[5:7])
}

func contrastRatio(a, b string) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func selectorMatches(prelude, want string) bool {
	for s := range strings.SplitSeq(prelude, ",") {
		if strings.TrimSpace(s) == want {
			return true
		}
	}
	return false
}

// TestThemeTextContrastWCAGAA computes WCAG contrast for text on coloured
// backgrounds (buttons, inbox count) and text on the page and card surfaces,
// in the light theme, the system dark theme and the forced dark theme.
// Cody's review T1: white labels on the light-blue and light-red buttons in
// the dark theme had 2.27:1 and 2.52:1.
func TestThemeTextContrastWCAGAA(t *testing.T) {
	b, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	blocks := cssBlocks(string(b))

	// Custom properties per theme. A later declaration of the same variable in
	// the same theme overrides an earlier one, as in the cascade.
	themes := map[string]map[string]string{"light": {}, "dark(system)": {}, "dark(forced)": {}}
	rules := map[string][]map[string]string{} // selector prelude -> declaration maps in order
	for _, bl := range blocks {
		prelude, decls := bl[0], cssDecls(bl[1])
		inMedia := strings.Contains(prelude, "@media (prefers-color-scheme: dark) > ")
		sel := strings.TrimPrefix(prelude, "@media (prefers-color-scheme: dark) > ")
		for part := range strings.SplitSeq(sel, ",") {
			rules[strings.TrimSpace(part)] = append(rules[strings.TrimSpace(part)], decls)
		}
		if !strings.HasPrefix(sel, ":root") {
			continue
		}
		for k, v := range decls {
			if !strings.HasPrefix(k, "--") {
				continue
			}
			switch {
			case inMedia && selectorMatches(sel, `:root:not([data-theme="light"])`):
				themes["dark(system)"][k] = v
			case !inMedia && selectorMatches(sel, `:root[data-theme="dark"]`):
				themes["dark(forced)"][k] = v
			case !inMedia && selectorMatches(sel, ":root"):
				for _, th := range themes {
					th[k] = v
				}
			}
		}
	}
	// Forced dark inherits the light defaults unless it overrides them; the
	// system dark block likewise.
	for _, name := range []string{"dark(system)", "dark(forced)"} {
		if themes[name]["--bg"] == "" {
			t.Fatalf("%s: no dark palette found in style.css", name)
		}
	}

	prop := func(selector, property string) string {
		v := ""
		for _, d := range rules[selector] {
			if x, ok := d[property]; ok {
				v = x
			}
		}
		return v
	}
	// selector, foreground property, background property ("" = page background)
	components := [][3]string{
		{"button.primary", "color", "background"},
		{"button.danger", "color", "background"},
		{".count", "color", "background"},
		{"body", "color", "background"},
		{".muted", "color", ""},
		{"a", "color", ""},
		{".error-text", "color", ""},
		{".chip.safe", "color", ""},
		{".chip.reversible", "color", ""},
		{".chip.irreversible", "color", ""},
		{".warn", "color", "background"},
	}
	for name, vars := range themes {
		for _, c := range components {
			fgRaw := prop(c[0], c[1])
			if fgRaw == "" {
				fgRaw = prop("body", "color") // inherited text colour
			}
			bgRaw := prop(c[0], c[2])
			if c[2] == "" || bgRaw == "" {
				bgRaw = vars["--bg"]
			}
			fg, bg := resolveColour(fgRaw, vars), resolveColour(bgRaw, vars)
			if !regexp.MustCompile(`^#[0-9a-f]{6}$`).MatchString(fg) || !regexp.MustCompile(`^#[0-9a-f]{6}$`).MatchString(bg) {
				t.Errorf("%s %s: cannot resolve colours fg=%q bg=%q", name, c[0], fgRaw, bgRaw)
				continue
			}
			ratio := contrastRatio(fg, bg)
			if ratio < 4.5 {
				t.Errorf("%s %s: %s on %s = %.2f:1 < 4.5:1", name, c[0], fg, bg, ratio)
			}
		}
		// Text on cards: body text and muted text.
		for _, fgVar := range []string{"--fg", "--muted"} {
			fg, bg := normHex(vars[fgVar]), normHex(vars["--card"])
			if ratio := contrastRatio(fg, bg); ratio < 4.5 {
				t.Errorf("%s %s on --card: %.2f:1 < 4.5:1", name, fgVar, ratio)
			}
		}
	}
}

// jsBlock returns the body of the block that starts at the first "{" after
// the marker, using brace matching.
func jsBlock(t *testing.T, js, marker string) string {
	t.Helper()
	i := strings.Index(js, marker)
	if i < 0 {
		t.Fatalf("theme.js lacks %q", marker)
	}
	open := strings.Index(js[i:], "{") + i
	depth := 0
	for j := open; j < len(js); j++ {
		switch js[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return js[open : j+1]
			}
		}
	}
	t.Fatalf("unbalanced braces after %q", marker)
	return ""
}

// TestThemeSyncAcrossTabs (Cody's T2): when another tab changes the stored
// theme, this tab updates both the colours and the theme <select>.
func TestThemeSyncAcrossTabs(t *testing.T) {
	b, err := os.ReadFile("static/theme.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	handler := jsBlock(t, js, `addEventListener("storage"`)
	if !strings.Contains(handler, "apply(") {
		t.Error("storage handler does not apply the theme")
	}
	updatesSelect := strings.Contains(handler, "select.value")
	if m := regexp.MustCompile(`\b(sync\w*)\(`).FindStringSubmatch(handler); m != nil {
		updatesSelect = updatesSelect || strings.Contains(jsBlock(t, js, "function "+m[1]), "select.value")
	}
	if !updatesSelect {
		t.Error("storage handler does not update the theme select in this tab")
	}
}

var themeColorMeta = regexp.MustCompile(`<meta name="theme-color" content="(#[0-9a-fA-F]{6})"(?: media="\(prefers-color-scheme: (light|dark)\)")?>`)

// TestThemeColorMeta (Cody's T3): the browser UI colour follows the theme,
// via one theme-color tag per colour scheme, and theme.js overrides the media
// attributes when the user picks a theme manually.
func TestThemeColorMeta(t *testing.T) {
	css, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	pageBg := map[string]string{}
	for _, bl := range cssBlocks(string(css)) {
		prelude := bl[0]
		for k, v := range cssDecls(bl[1]) {
			if k != "--bg" {
				continue
			}
			if strings.Contains(prelude, "@media (prefers-color-scheme: dark)") || strings.Contains(prelude, `[data-theme="dark"]`) {
				pageBg["dark"] = normHex(v)
			} else if strings.TrimSpace(prelude) == ":root" {
				pageBg["light"] = normHex(v)
			}
		}
	}
	layout, err := os.ReadFile("templates/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, m := range themeColorMeta.FindAllStringSubmatch(string(layout), -1) {
		if m[2] == "" {
			t.Errorf("theme-color %s has no media attribute, it applies to both colour schemes", m[1])
			continue
		}
		got[m[2]] = normHex(m[1])
	}
	for _, scheme := range []string{"light", "dark"} {
		if got[scheme] == "" {
			t.Errorf("layout.html lacks a theme-color for prefers-color-scheme: %s", scheme)
		} else if got[scheme] != pageBg[scheme] {
			t.Errorf("theme-color for %s is %s, page background --bg is %s", scheme, got[scheme], pageBg[scheme])
		}
	}

	js, err := os.ReadFile("static/theme.js")
	if err != nil {
		t.Fatal(err)
	}
	apply := jsBlock(t, string(js), "function apply(")
	for _, want := range []string{`meta[name="theme-color"]`, ".media"} {
		if !strings.Contains(string(js), want) || (want == ".media" && !strings.Contains(apply, want)) {
			t.Errorf("theme.js does not adjust the theme-color media attributes for a manual theme (missing %s)", want)
		}
	}
}
