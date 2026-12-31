package server

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// cssRule returns the declaration body of the first rule whose selector list
// contains selector exactly (top-level rules and rules inside @media blocks).
func cssRule(css, selector string) (string, bool) {
	re := regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	for _, m := range re.FindAllStringSubmatch(css, -1) {
		prelude := m[1]
		if i := strings.LastIndex(prelude, "{"); i >= 0 { // inside @media
			prelude = prelude[i+1:]
		}
		if selectorMatches(prelude, selector) {
			return m[2], true
		}
	}
	return "", false
}

// TestDarkModeLogoKeepsBrandGreen: the logo is inline SVG coloured by CSS, so
// dark mode never inverts it (an inversion turned the green "ok" pink).
func TestDarkModeLogoKeepsBrandGreen(t *testing.T) {
	t.Parallel()
	css := readFile(t, "static/style.css")
	layout := readFile(t, "templates/layout.html")

	if strings.Contains(css, "invert(") {
		t.Error("style.css inverts colours with a filter; the logo must keep its own colours")
	}
	if !strings.Contains(layout, `<svg class="logo"`) || !strings.Contains(layout, `class="logo-text"`) || !strings.Contains(layout, `class="logo-ok"`) {
		t.Error("layout.html must inline the logo SVG with logo-text and logo-ok paths")
	}
	if strings.Contains(layout, `<img src="/static/logo.svg"`) {
		t.Error("layout.html still uses the logo as an <img>, which CSS cannot recolour per path")
	}

	for _, sel := range []string{".logo-ok"} {
		body, ok := cssRule(css, sel)
		if !ok || !strings.Contains(body, "fill: #28af45") {
			t.Errorf("%s must be the brand green #28af45", sel)
		}
	}
	// Dark, both ways: system preference and the explicit theme switch.
	for _, sel := range []string{`:root:not([data-theme="light"]) .logo-text`, `:root[data-theme="dark"] .logo-text`} {
		body, ok := cssRule(css, sel)
		if !ok || !strings.Contains(body, "fill: #e6e6e6") {
			t.Errorf("%s must make \"appr\" light (#e6e6e6)", sel)
		}
	}
	for _, sel := range []string{`:root:not([data-theme="light"]) .logo-ok`, `:root[data-theme="dark"] .logo-ok`} {
		if body, ok := cssRule(css, sel); ok && !strings.Contains(body, "#28af45") {
			t.Errorf("%s changes the green of \"ok\" in dark mode", sel)
		}
	}

	// Contrast: "ok" green and "appr" light on the dark page, "appr" grey on the light page (>= 3:1 for graphics).
	for _, c := range []struct{ what, fg, bg string }{
		{"ok on dark", "#28af45", "#151517"},
		{"appr on dark", "#e6e6e6", "#151517"},
		{"appr on light", "#565658", "#ffffff"},
	} {
		if r := contrastRatio(c.fg, c.bg); r < 3 {
			t.Errorf("%s: contrast %.2f < 3", c.what, r)
		}
	}
}

// TestMobileHeaderMenuToggle: narrow screens get a menu button that controls
// the navigation, with the ARIA state a screen reader needs. The sun/moon
// theme toggle of the sign-in page stays in the top row, outside the menu; a
// signed-in person has it in the user group of the navigation.
func TestMobileHeaderMenuToggle(t *testing.T) {
	t.Parallel()
	layout := readFile(t, "templates/layout.html")
	css := readFile(t, "static/style.css")
	app := readFile(t, "static/app.js")
	theme := readFile(t, "static/theme.js")

	btn := regexp.MustCompile(`(?s)<button[^>]*id="menu-toggle"[^>]*>`).FindString(layout)
	if btn == "" {
		t.Fatal("layout.html has no menu button #menu-toggle")
	}
	for _, want := range []string{`type="button"`, `aria-expanded="false"`, `aria-controls="site-menu"`} {
		if !strings.Contains(btn, want) {
			t.Errorf("menu button lacks %s: %s", want, btn)
		}
	}
	if !strings.Contains(layout, `<div class="site-menu" id="site-menu">`) {
		t.Error("layout.html has no #site-menu container")
	}
	_, menu, ok := strings.Cut(layout, `id="site-menu"`)
	if !ok {
		t.Fatal("layout.html has no #site-menu")
	}
	menu, _, ok = strings.Cut(menu, "{{if not .User}}") // what follows belongs to the sign-in page
	if !ok {
		t.Fatal("#site-menu is not closed")
	}
	if !strings.Contains(menu, "<nav") {
		t.Error("navigation must be inside #site-menu")
	}
	if strings.Contains(menu, `class="theme-toggle"`) || !strings.Contains(menu, `class="nav-theme" id="theme-toggle"`) {
		t.Error("the menu must hold the theme entry, not the icon button of the sign-in page")
	}
	if !strings.Contains(layout, `class="theme-toggle" id="theme-toggle"`) {
		t.Error("layout.html has no theme toggle #theme-toggle for the sign-in page")
	}
	if !strings.Contains(layout, `class="inbox-badge"`) {
		t.Error("layout.html has no inbox badge for the narrow header")
	}

	if !strings.Contains(theme, `classList.add("js")`) {
		t.Error("theme.js must mark <html> as js before the first paint (no-JS fallback)")
	}
	for _, want := range []string{`setAttribute("aria-expanded"`, `"Escape"`} {
		if !strings.Contains(app, want) {
			t.Errorf("app.js lacks %s for the menu button", want)
		}
	}
	for _, sel := range []string{"html.js .site-menu", "html.js .site-menu.is-open", "html.js .menu-toggle"} {
		if _, ok := cssRule(css, sel); !ok {
			t.Errorf("style.css lacks rule %q for the narrow header", sel)
		}
	}
}
