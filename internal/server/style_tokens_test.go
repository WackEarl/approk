package server

import (
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// These tests pin the design tokens of static/style.css (colours, radius
// scale, status badges) and the self-hosted fonts, so a later edit cannot
// quietly break contrast, the common radius of buttons and fields, or the
// "no external font host" promise of the CSP.

func readStyle(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("static/style.css")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// themeVars returns the hex custom properties of the light theme and of the
// two dark blocks (system preference and forced).
func themeVars(t *testing.T, css string) map[string]map[string]string {
	t.Helper()
	block := func(start string) map[string]string {
		i := strings.Index(css, start)
		if i < 0 {
			t.Fatalf("style.css lacks %s", start)
		}
		j := strings.Index(css[i:], "}")
		return parseVars(css[i : i+j])
	}
	return map[string]map[string]string{
		"light":        block(":root {"),
		"dark(media)":  block(`:root:not([data-theme="light"]) {`),
		"dark(forced)": block(`:root[data-theme="dark"] {`),
	}
}

func TestDarkThemeBlocksDeclareTheSameColours(t *testing.T) {
	t.Parallel()
	th := themeVars(t, readStyle(t))
	media, forced := th["dark(media)"], th["dark(forced)"]
	if len(media) == 0 {
		t.Fatal("dark(media) block has no colours")
	}
	for k, v := range forced {
		if media[k] != v {
			t.Errorf("%s: dark(forced) %q, dark(media) %q", k, v, media[k])
		}
	}
	for k := range media {
		if _, ok := forced[k]; !ok {
			t.Errorf("%s only in dark(media)", k)
		}
	}
	light := th["light"]
	for k := range light {
		if _, ok := media[k]; !ok && !strings.HasPrefix(k, "--brand") && k != "--on-brand" {
			t.Errorf("%s has a light value but no dark value", k)
		}
	}
}

// Text pairs at least 4.5:1 (SC 1.4.3) and the borders of controls at least
// 3:1 (SC 1.4.11), for the tokens the soft green style introduced.
func TestStyleTokensMeetWCAGAA(t *testing.T) {
	t.Parallel()
	text := [][2]string{
		{"--fg", "--bg"}, {"--fg", "--card"}, {"--fg", "--surface-2"},
		{"--muted", "--bg"}, {"--muted", "--card"}, {"--muted", "--surface-2"},
		{"--accent", "--bg"}, {"--accent", "--card"}, // links and focus
		{"--accent-hover", "--card"},
		{"--accent-soft-fg", "--accent-soft"},
		{"--info", "--info-bg"}, {"--info", "--card"},
		{"--chip-fg", "--chip-bg"},
		{"--danger", "--bg"}, {"--danger", "--card"},
		{"--on-accent", "--accent"}, {"--on-danger", "--danger"},
		// Every colour of a script, comments too: nothing is pale.
		{"--code-keyword", "--surface-2"}, {"--code-string", "--surface-2"}, {"--code-number", "--surface-2"},
		{"--code-variable", "--surface-2"}, {"--code-name", "--surface-2"}, {"--code-comment", "--surface-2"},
	}
	ui := [][2]string{
		{"--control", "--bg"}, {"--control", "--card"}, // field and neutral button border
		{"--accent", "--bg"}, {"--accent", "--card"}, // focus ring
	}
	for name, v := range themeVars(t, readStyle(t)) {
		for _, p := range text {
			a, b := v[p[0]], v[p[1]]
			if a == "" || b == "" {
				t.Errorf("%s: %s or %s is not a plain hex colour", name, p[0], p[1])
				continue
			}
			if c := contrast(a, b); c < 4.5 {
				t.Errorf("%s: %s on %s is %.2f:1, want >= 4.5", name, p[0], p[1], c)
			}
		}
		for _, p := range ui {
			a, b := v[p[0]], v[p[1]]
			if a == "" || b == "" {
				continue // reported above
			}
			if c := contrast(a, b); c < 3 {
				t.Errorf("%s: border %s on %s is %.2f:1, want >= 3", name, p[0], p[1], c)
			}
		}
	}
}

// The accent is the green of the approk logo: same hue family (green is the
// dominant channel) and the logo colour itself stays available as --brand.
func TestAccentIsTheLogoGreen(t *testing.T) {
	t.Parallel()
	th := themeVars(t, readStyle(t))
	if got := th["light"]["--brand"]; got != "#28af45" {
		t.Errorf("--brand = %q, want the logo green #28af45", got)
	}
	for name, v := range th {
		a := v["--accent"]
		if len(a) != 7 {
			t.Fatalf("%s: --accent %q", name, a)
		}
		r, g, b := hexByte(a[1:3]), hexByte(a[3:5]), hexByte(a[5:7])
		if g <= r || g <= b {
			t.Errorf("%s: --accent %s is not green", name, a)
		}
	}
}

func hexByte(s string) int {
	n := 0
	for _, c := range s {
		n *= 16
		switch {
		case c >= '0' && c <= '9':
			n += int(c - '0')
		default:
			n += int(c-'a') + 10
		}
	}
	return n
}

// Buttons and fields share one radius, cards and sections the next larger
// one, and nothing is a pill.
func TestRadiusScale(t *testing.T) {
	t.Parallel()
	css := readStyle(t)
	for _, tok := range []string{"--radius-sm: 6px", "--radius: 8px", "--radius-lg: 12px"} {
		if !strings.Contains(css, tok) {
			t.Errorf("style.css lacks %q", tok)
		}
	}
	radius := func(selector string) string {
		for _, bl := range cssBlocks(css) {
			if selectorMatches(bl[0], selector) {
				if v := cssDecls(bl[1])["border-radius"]; v != "" {
					return v
				}
			}
		}
		return ""
	}
	field := radius("input:not([type=checkbox])")
	if field != "var(--radius)" {
		t.Errorf("fields use %q, want var(--radius)", field)
	}
	for _, sel := range []string{"button", ".button"} {
		if got := radius(sel); got != field {
			t.Errorf("%s radius %q differs from the fields' %q", sel, got, field)
		}
	}
	for _, sel := range []string{".card", ".summary", ".flash", ".error", ".warn"} {
		if got := radius(sel); got != "var(--radius-lg)" {
			t.Errorf("%s radius %q, want var(--radius-lg)", sel, got)
		}
	}
	for _, sel := range []string{".state", ".chip", ".count"} {
		if got := radius(sel); got != "var(--radius-sm)" {
			t.Errorf("%s radius %q, want var(--radius-sm)", sel, got)
		}
	}
	// Every border-radius is 0, a token or a combination of tokens: no px
	// literal, no 999px pills, no 50% circles on controls.
	for _, m := range regexp.MustCompile(`border-radius:\s*([^;}]+)`).FindAllStringSubmatch(css, -1) {
		for f := range strings.FieldsSeq(m[1]) {
			if f != "0" && !strings.HasPrefix(f, "var(--radius") {
				t.Errorf("border-radius %q uses %q instead of a radius token", strings.TrimSpace(m[1]), f)
			}
		}
	}
}

// Every status that has a colour also has an icon, so the state never relies
// on colour alone (SC 1.4.1), and every run state of the store is covered.
func TestStatusBadgesHaveColourAndIcon(t *testing.T) {
	t.Parallel()
	css := readStyle(t)
	if !strings.Contains(css, ".state::before") || !strings.Contains(css, "mask:") {
		t.Fatal("style.css: .state has no icon pseudo-element")
	}
	colour, icon := map[string]bool{}, map[string]bool{}
	for _, bl := range cssBlocks(css) {
		for sel := range strings.SplitSeq(bl[0], ",") {
			sel = strings.TrimSpace(sel)
			if m := regexp.MustCompile(`^\.state\.(\w+)(::before)?$`).FindStringSubmatch(sel); m != nil {
				if m[2] != "" {
					icon[m[1]] = true
				} else {
					colour[m[1]] = true
				}
			}
		}
	}
	for s := range colour {
		if !icon[s] {
			t.Errorf(".state.%s has a colour but no icon", s)
		}
	}
	// pending_approval and dry_run keep the neutral badge with the ring icon.
	for _, s := range []string{
		store.StateQueued, store.StateRunning, store.StateReverting, store.StateRestarting, store.StateSucceeded,
		store.StateReverted, store.StateHalted, store.StateHaltedReverted, store.StateDenied,
		store.StateExpired, store.StateStale, store.StateQueuedTimeout, store.StateInterrupted,
		store.StateCancelled, "active", "disabled", "failed",
	} {
		if !icon[s] {
			t.Errorf("state %q has no icon in style.css", s)
		}
	}
}

func TestAdminShowsUserStateAsBadge(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	_, body := en.session("admin").page("/admin")
	if !strings.Contains(body, `<span class="state active">`) {
		t.Errorf("admin page has no active state badge:\n%s", body)
	}
	b, err := os.ReadFile("templates/admin.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `class="state disabled"`) {
		t.Error("admin.html has no badge for disabled users")
	}
}

func TestNavSection(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"/": "inbox", "/approvals/ap1": "inbox", "/submissions/s1": "inbox",
		"/actions": "actions", "/actions/backup": "actions",
		"/runs": "runs", "/runs/r1": "runs",
		"/documents": "documents", "/documents/api": "documents",
		"/audit": "audit", "/account": "account", "/admin": "admin", "/admin/users": "admin", "/admin/clients/c1/edit": "admin", "/status": "status",
		"/login": "", "/runsx": "", "/adminx": "", "/nope": "",
	} {
		if got := navSection(path); got != want {
			t.Errorf("navSection(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestHeaderMarksTheCurrentSection(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction(), hello())
	admin := en.session("admin")
	for path, href := range map[string]string{
		"/": "/", "/actions": "/actions", "/runs": "/runs", "/audit": "/audit", "/admin": "/admin", "/account": "/account", "/status": "/status",
	} {
		_, body := admin.page(path)
		links := regexp.MustCompile(`<a href="[^"]*"[^>]*aria-current="page"[^>]*>`).FindAllString(body, -1)
		if len(links) != 1 {
			t.Errorf("%s: %d links with aria-current, want 1: %v", path, len(links), links)
			continue
		}
		if !strings.Contains(links[0], `href="`+href+`"`) {
			t.Errorf("%s: aria-current is on %s, want %s", path, links[0], href)
		}
	}
}

// The fonts come from the server itself (the CSP only allows 'self').
func TestFontsAreSelfHosted(t *testing.T) {
	t.Parallel()
	css := readStyle(t)
	if strings.Contains(css, "fonts.googleapis") || strings.Contains(css, "fonts.gstatic") || regexp.MustCompile(`url\(["']?https?:`).MatchString(css) {
		t.Error("style.css loads a resource from another host")
	}
	urls := regexp.MustCompile(`url\("(/static/fonts/[^"]+\.woff2)"\)`).FindAllStringSubmatch(css, -1)
	if len(urls) < 4 {
		t.Fatalf("style.css has %d @font-face files, want at least 4", len(urls))
	}
	en := newEnv(t)
	for _, m := range urls {
		resp, err := http.Get(en.srv.URL + m[1])
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status %d", m[1], resp.StatusCode)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); ct != "font/woff2" {
			t.Errorf("%s: Content-Type %q, want font/woff2", m[1], ct)
		}
		if len(b) < 1000 || string(b[:4]) != "wOF2" {
			t.Errorf("%s: not a woff2 file (%d bytes)", m[1], len(b))
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "max-age=") {
			t.Errorf("%s: Cache-Control %q has no max-age", m[1], cc)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: no nosniff header", m[1])
		}
	}
}

func TestFontLicensesShipWithTheFonts(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	for _, f := range []string{"OFL-Poppins.txt", "OFL-DMSans.txt", "OFL-JetBrainsMono.txt"} {
		resp, err := http.Get(en.srv.URL + "/static/fonts/" + f)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "SIL OPEN FONT LICENSE Version 1.1") {
			t.Errorf("%s: status %d, no OFL 1.1 text", f, resp.StatusCode)
		}
	}
}

// The layout preloads fonts that the style sheet really declares, and the
// service worker keeps every font for offline use.
func TestPreloadedAndCachedFontsExist(t *testing.T) {
	t.Parallel()
	layout, _ := os.ReadFile("templates/layout.html")
	sw, _ := os.ReadFile("static/sw.js")
	css := readStyle(t)
	pre := regexp.MustCompile(`<link rel="preload" href="(/static/fonts/[^"]+)" as="font"([^>]*)>`).FindAllStringSubmatch(string(layout), -1)
	if len(pre) == 0 {
		t.Fatal("layout preloads no font")
	}
	for _, m := range pre {
		if !strings.Contains(css, `url("`+m[1]+`")`) {
			t.Errorf("preloaded %s is not in an @font-face rule", m[1])
		}
		if !strings.Contains(m[2], "crossorigin") {
			t.Errorf("preload of %s needs crossorigin, or the browser fetches the font twice", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`url\("(/static/fonts/[^"]+)"\)`).FindAllStringSubmatch(css, -1) {
		if !strings.Contains(string(sw), m[1]) {
			t.Errorf("service worker does not precache %s", m[1])
		}
		if _, err := os.Stat("static/" + strings.TrimPrefix(m[1], "/static/")); err != nil {
			t.Errorf("%s: %v", m[1], err)
		}
	}
}
