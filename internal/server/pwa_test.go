package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// node runs a script of testdata/ against a file of static/. The scripts run
// the service worker and the page script in a fake browser. CI requires node
// (APPROK_REQUIRE_NODE=1); elsewhere the tests skip without it.
func node(t *testing.T, script, target string) {
	t.Helper()
	bin, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("APPROK_REQUIRE_NODE") == "1" {
			t.Fatal("node is required (APPROK_REQUIRE_NODE=1) but not installed")
		}
		t.Skip("node is not installed")
	}
	out, err := exec.Command(bin, filepath.Join("testdata", script), filepath.Join("static", target)).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
}

type manifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
}

type manifestFile struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	ShortName       string         `json:"short_name"`
	Lang            string         `json:"lang"`
	Dir             string         `json:"dir"`
	StartURL        string         `json:"start_url"`
	Scope           string         `json:"scope"`
	Display         string         `json:"display"`
	BackgroundColor string         `json:"background_color"`
	ThemeColor      string         `json:"theme_color"`
	Icons           []manifestIcon `json:"icons"`
	Shortcuts       []struct {
		Name      string         `json:"name"`
		ShortName string         `json:"short_name"`
		URL       string         `json:"url"`
		Icons     []manifestIcon `json:"icons"`
	} `json:"shortcuts"`
}

func loadManifest(t *testing.T) manifestFile {
	t.Helper()
	var m manifestFile
	if err := json.Unmarshal([]byte(readFile(t, "static/manifest.webmanifest")), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestManifestIsComplete(t *testing.T) {
	m := loadManifest(t)
	hex := regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	switch {
	case m.Name == "" || m.ShortName == "" || len(m.ShortName) > 12:
		t.Errorf("name %q / short_name %q (short_name must fit under an icon: at most 12 characters)", m.Name, m.ShortName)
	case m.ID != "/" || m.StartURL != "/" || m.Scope != "/":
		t.Errorf("id %q, start_url %q, scope %q", m.ID, m.StartURL, m.Scope)
	case m.Display != "standalone":
		t.Errorf("display %q", m.Display)
	case !hex.MatchString(m.ThemeColor) || !hex.MatchString(m.BackgroundColor):
		t.Errorf("colours %q %q", m.ThemeColor, m.BackgroundColor)
	case m.Lang != "en" || m.Dir != "ltr":
		t.Errorf("lang %q dir %q", m.Lang, m.Dir)
	}
	// The theme colour of the manifest is the light one of the page.
	if !strings.Contains(readFile(t, "templates/layout.html"), `content="`+m.ThemeColor+`" media="(prefers-color-scheme: light)"`) {
		t.Error("the manifest theme_color differs from the light theme-color of the pages")
	}
	if len(m.Shortcuts) == 0 {
		t.Error("no shortcuts")
	}
	for _, s := range m.Shortcuts {
		if s.Name == "" || s.ShortName == "" || !strings.HasPrefix(s.URL, "/") || len(s.Icons) == 0 {
			t.Errorf("shortcut %+v", s)
		}
	}
}

func decodePNG(t *testing.T, name string) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader([]byte(readFile(t, name))))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return img
}

func TestManifestIconsExistAndMatchTheirDeclaration(t *testing.T) {
	m := loadManifest(t)
	en := newEnv(t)
	anon := en.bearer("")
	have := map[string]bool{}
	for _, ic := range m.Icons {
		resp := anon.req("GET", ic.Src, nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: %d", ic.Src, resp.StatusCode)
			continue
		}
		if ic.Type == "image/png" {
			img := decodePNG(t, "static/"+strings.TrimPrefix(ic.Src, "/static/"))
			if got := fmt.Sprintf("%dx%d", img.Bounds().Dx(), img.Bounds().Dy()); ic.Sizes != got {
				t.Errorf("%s declares %s, is %s", ic.Src, ic.Sizes, got)
			}
			if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
				t.Errorf("%s served as %q", ic.Src, ct)
			}
		}
		have[ic.Purpose+" "+ic.Sizes] = true
	}
	for _, want := range []string{"any 192x192", "any 512x512", "maskable 512x512", "any any"} {
		if !have[want] {
			t.Errorf("no icon %q (have %v)", want, have)
		}
	}
	for _, s := range m.Shortcuts {
		for _, ic := range s.Icons {
			if st, _ := anon.page(ic.Src); st != http.StatusOK {
				t.Errorf("shortcut icon %s: %d", ic.Src, st)
			}
		}
	}
}

// A maskable icon is cropped by the platform to a circle or rounded shape:
// it must fill the whole square, and everything that matters (the glyph) must
// lie inside the safe zone, a circle of 80% of the width.
func TestMaskableIconFillsTheSquareAndKeepsTheGlyphInTheSafeZone(t *testing.T) {
	for _, name := range []string{"static/icon-maskable-512.png", "static/apple-touch-icon.png"} {
		img := decodePNG(t, name)
		b := img.Bounds()
		w := b.Dx()
		bg := img.At(0, 0)
		r0, g0, b0, a0 := bg.RGBA()
		if a0 != 0xffff {
			t.Errorf("%s: the corner is not opaque", name)
		}
		cx, cy, safe := float64(w)/2, float64(b.Dy())/2, 0.4*float64(w)
		glyph := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				r, g, bl, a := img.At(x, y).RGBA()
				if a != 0xffff {
					t.Fatalf("%s: transparent pixel at %d,%d (the platform fills it black)", name, x, y)
				}
				if r == r0 && g == g0 && bl == b0 {
					continue
				}
				glyph++
				dx, dy := float64(x)+.5-cx, float64(y)+.5-cy
				if dx*dx+dy*dy > safe*safe {
					t.Fatalf("%s: glyph pixel %d,%d is outside the safe zone", name, x, y)
				}
			}
		}
		if glyph < w*w/20 {
			t.Errorf("%s: the glyph is missing (%d pixels)", name, glyph)
		}
	}
	if img := decodePNG(t, "static/apple-touch-icon.png"); img.Bounds().Dx() != 180 || img.Bounds().Dy() != 180 {
		t.Errorf("apple-touch-icon is %v, want 180x180", img.Bounds())
	}
}

func TestPagesCarryTheIOSMetaTags(t *testing.T) {
	en := newEnv(t)
	st, page := en.bearer("").page("/login")
	if st != http.StatusOK {
		t.Fatal(st)
	}
	for _, want := range []string{
		`<link rel="manifest" href="/manifest.webmanifest">`,
		`<link rel="apple-touch-icon" href="/static/apple-touch-icon.png">`,
		`<meta name="apple-mobile-web-app-capable" content="yes">`,
		`<meta name="mobile-web-app-capable" content="yes">`,
		`<meta name="apple-mobile-web-app-title" content="approk">`,
		`<meta name="apple-mobile-web-app-status-bar-style" content="default">`,
		`<script src="/static/pwa.js" defer></script>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if st, _ := en.bearer("").page("/static/apple-touch-icon.png"); st != http.StatusOK {
		t.Errorf("apple-touch-icon: %d", st)
	}
}

var swShellRe = regexp.MustCompile(`(?s)const SHELL = \[(.*?)\];`)

// Everything the service worker precaches must exist: cache.addAll fails as a
// whole on one missing file, and then the new version never installs.
func TestServiceWorkerShellIsServed(t *testing.T) {
	en := newEnv(t)
	sw := readFile(t, "static/sw.js")
	m := swShellRe.FindStringSubmatch(sw)
	if m == nil {
		t.Fatal("no SHELL list in sw.js")
	}
	paths := regexp.MustCompile(`"(/[^"]+)"`).FindAllStringSubmatch(m[1], -1)
	if len(paths) < 10 {
		t.Fatalf("SHELL has %d entries", len(paths))
	}
	for _, p := range paths {
		if st, body := en.bearer("").page(p[1]); st != http.StatusOK || body == "" {
			t.Errorf("%s: %d", p[1], st)
		}
	}
	if !strings.Contains(m[1], `"/static/pwa.js"`) || !strings.Contains(sw, `const OFFLINE = "/static/offline.html"`) || !strings.Contains(m[1], "OFFLINE") {
		t.Error("the page script and the offline page must be precached")
	}
	for _, page := range []string{"app.js", "pwa.js", "push.js", "theme.js", "offline.js", "style.css"} {
		if !strings.Contains(m[1], `"/static/`+page+`"`) {
			t.Errorf("%s is not precached", page)
		}
	}
}

// The cache version changes with the UI assets. It is the only place that
// names it, so a change of the assets is one edit here and one in sw.js.
func TestServiceWorkerCacheVersion(t *testing.T) {
	if sw := readFile(t, "static/sw.js"); !strings.Contains(sw, `const CACHE = "approk-ui-v17";`) {
		t.Error("sw.js: the cache version must be approk-ui-v17 after the accessibility changes (bump it with every change of the UI assets)")
	}
}

func TestServiceWorkerBehaviour(t *testing.T) { node(t, "sw_test.js", "sw.js") }

func TestUpdatePromptBehaviour(t *testing.T) { node(t, "pwa_test.js", "pwa.js") }

func TestNotificationSettingsBehaviour(t *testing.T) { node(t, "push_test.js", "push.js") }

func TestServiceWorkerAndManifestAreRevalidated(t *testing.T) {
	en := newEnv(t)
	for path, ct := range map[string]string{"/sw.js": "text/javascript; charset=utf-8", "/manifest.webmanifest": "application/manifest+json"} {
		resp := en.bearer("").req("GET", path, nil, "")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != ct || resp.Header.Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %q %q", path, resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
		}
	}
	if resp := en.bearer("").req("GET", "/sw.js", nil, ""); resp.Header.Get("Service-Worker-Allowed") != "/" {
		t.Error("Service-Worker-Allowed")
	}
}

func TestOfflinePage(t *testing.T) {
	en := newEnv(t)
	st, page := en.bearer("").page("/static/offline.html")
	if st != http.StatusOK {
		t.Fatal(st)
	}
	for _, want := range []string{
		`<title>Offline · approk</title>`, `<h1>You are offline</h1>`, `class="button retry" href=""`, `Try again`,
		`<link rel="stylesheet" href="/static/style.css">`, `<script src="/static/theme.js"></script>`, `<script src="/static/offline.js" defer></script>`,
		`prefers-color-scheme: dark`, `lang="en"`, `name="viewport"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("offline page lacks %q", want)
		}
	}
	// The strict CSP allows external files only; the page has no sign-in
	// state, no data and no links that need the server.
	for _, bad := range []string{"<style", "style=", "onclick", "<form", "csrf", "<script>"} {
		if strings.Contains(page, bad) {
			t.Errorf("offline page contains %q", bad)
		}
	}
	if js := readFile(t, "static/offline.js"); !strings.Contains(js, `"online"`) || !strings.Contains(js, "location.reload()") {
		t.Error("offline.js does not reload when the device is online again")
	}
}

func TestPWATouchTargetsAre44px(t *testing.T) {
	css := readFile(t, "static/style.css")
	for _, sel := range []string{".update-banner button {", ".offline .button {", ".again-button {"} {
		b := cssBlock(t, css, sel)
		if !strings.Contains(b, "min-height: 2.75rem") || !strings.Contains(b, "min-width: 2.75rem") {
			t.Errorf("%s is not a 44px touch target: %s", sel, b)
		}
	}
	if b := cssBlock(t, css, ".update-banner {"); !strings.Contains(b, "env(safe-area-inset-bottom)") {
		t.Errorf("the update banner ignores the safe area: %s", b)
	}
}

// The page script must not hold app.js back and app.js must not register the
// worker a second time.
func TestRegistrationLivesInPWAJS(t *testing.T) {
	if strings.Contains(readFile(t, "static/app.js"), "serviceWorker") {
		t.Error("app.js still touches the service worker")
	}
	if js := readFile(t, "static/pwa.js"); !strings.Contains(js, `register("/sw.js")`) {
		t.Error("pwa.js does not register the service worker")
	}
}
