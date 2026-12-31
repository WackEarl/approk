package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// The icons show the green "ok" of the logo without a white tile: the browser
// favicon (icon.svg) is transparent like the logo on GitHub, and the app icons
// (PNG 192 and 512, maskable, apple-touch-icon) have the opaque dark background
// #1f1f1f. The check looks at the colours of the pixels: the brand green
// #28af45 of the "ok" and the grey #565658 of the old "a".
func TestIconsShowTheGreenOK(t *testing.T) {
	t.Parallel()
	type rgb struct{ r, g, b uint32 }
	green := func(c rgb) bool { return c.g > c.r+(40<<8) && c.g > c.b+(40<<8) }
	grey := func(c rgb) bool {
		near := func(x, y uint32) bool { return x+(12<<8) >= y && y+(12<<8) >= x }
		// Lighter than the dark background and its antialiased edge with the
		// green glyph, which is a very dark grey-green.
		return near(c.r, c.g) && near(c.g, c.b) && c.r > 70<<8 && c.r < 200<<8
	}
	white := func(c rgb) bool { return c.r > 240<<8 && c.g > 240<<8 && c.b > 240<<8 }
	pixel := func(img image.Image, x, y int) (rgb, uint32) {
		r, g, b, a := img.At(x, y).RGBA()
		return rgb{r, g, b}, a
	}
	for _, name := range []string{"static/icon-192.png", "static/icon-512.png", "static/icon-maskable-512.png", "static/apple-touch-icon.png"} {
		img := decodePNG(t, name)
		b := img.Bounds()
		bg, bgAlpha := pixel(img, b.Min.X, b.Min.Y)
		if bgAlpha != 0xffff {
			t.Errorf("%s: the background is not opaque (platforms fill transparency themselves)", name)
		}
		if white(bg) {
			t.Errorf("%s: the background is white", name)
		}
		g, gr := 0, 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				c, a := pixel(img, x, y)
				if a != 0xffff || c == bg {
					continue
				}
				switch {
				case green(c):
					g++
				case grey(c):
					gr++
				}
			}
		}
		if g < b.Dx()*b.Dy()/50 {
			t.Errorf("%s: the green ok is missing (%d green pixels)", name, g)
		}
		if gr > 0 {
			t.Errorf("%s: %d grey glyph pixels (the old grey a?)", name, gr)
		}
	}

	// The favicon itself: a transparent background and the green ok.
	fav := readFile(t, "static/icon.svg")
	if strings.Contains(fav, "<rect") {
		t.Error("static/icon.svg: the favicon must have no background tile")
	}
	if !strings.Contains(fav, `fill="#28af45"`) || strings.Contains(fav, `fill="#565658"`) {
		t.Error("static/icon.svg: the glyph must be the brand green #28af45")
	}
	if mask := readFile(t, "static/icon-maskable.svg"); !strings.Contains(mask, `<rect x="250" y="270" width="170" height="170" fill="#1f1f1f"/>`) {
		t.Error("static/icon-maskable.svg: the maskable icon needs the opaque dark background #1f1f1f")
	}
	if bin, err := exec.LookPath("rsvg-convert"); err == nil {
		out := filepath.Join(t.TempDir(), "favicon.png")
		if b, err := exec.Command(bin, "-w", "32", "-h", "32", "static/icon.svg", "-o", out).CombinedOutput(); err != nil {
			t.Fatalf("rsvg-convert: %v\n%s", err, b)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		transparent, g := 0, 0
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				c, a := pixel(img, x, y)
				switch {
				case a == 0:
					transparent++
				case green(c):
					g++
				}
			}
		}
		if _, a := pixel(img, b.Min.X, b.Min.Y); a != 0 {
			t.Error("rendered favicon: the corner is not transparent")
		}
		if transparent < b.Dx()*b.Dy()/4 {
			t.Errorf("rendered favicon: only %d transparent pixels, the background is not transparent", transparent)
		}
		if g < b.Dx()*b.Dy()/20 {
			t.Errorf("rendered favicon: the green ok is missing (%d green pixels)", g)
		}
	} else {
		t.Log("rsvg-convert not installed: the rendered favicon is not checked, only its SVG source")
	}
}

func TestPagesCarryTheIOSMetaTags(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

var swCacheLineRe = regexp.MustCompile(`(?m)^const CACHE = "approk-ui-([0-9a-f]{12})";$`)

// The cache name of the service worker follows the UI files: nobody raises it
// by hand, and a changed file always gives installed clients a new name.
func TestServiceWorkerCacheVersionFollowsAssets(t *testing.T) {
	t.Parallel()
	en := newEnv(t)

	// (a) the served worker has one cache line with a 12 hex digit version and no placeholder.
	st, body := en.bearer("").page("/sw.js")
	if st != http.StatusOK {
		t.Fatalf("/sw.js: %d", st)
	}
	if strings.Contains(body, assetVersionPlaceholder) {
		t.Errorf("/sw.js still has %s", assetVersionPlaceholder)
	}
	if n := strings.Count(body, "const CACHE ="); n != 1 {
		t.Errorf("/sw.js has %d cache lines, want 1", n)
	}
	m := swCacheLineRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf(`/sw.js has no line const CACHE = "approk-ui-<12 hex>";`)
	}

	// (b) the value does not change between requests.
	if _, again := en.bearer("").page("/sw.js"); again != body {
		t.Error("two requests of /sw.js differ")
	}

	// The source file keeps the placeholder, or the check above would pass by accident.
	if sw := readFile(t, "static/sw.js"); !strings.Contains(sw, `const CACHE = "approk-ui-`+assetVersionPlaceholder+`";`) {
		t.Error("static/sw.js: the cache name must end in the placeholder")
	}

	// The real files give the value that is served.
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := assetVersion(static); err != nil || v != m[1] {
		t.Errorf("assetVersion of the embedded files = %q, %v; served %q", v, err, m[1])
	}

	files := func() fstest.MapFS {
		return fstest.MapFS{
			"sw.js":            {Data: []byte(`const CACHE = "approk-ui-__ASSET_VERSION__";`)},
			"style.css":        {Data: []byte("body{color:#000}")},
			"fonts/a.woff2":    {Data: []byte{1, 2, 3}},
			"app.js":           {Data: []byte("x()")},
			"icons/icon-1.png": {Data: []byte{9}},
		}
	}
	base, err := assetVersion(files())
	if err != nil {
		t.Fatal(err)
	}
	// (c) a changed byte in style.css gives another value, an identical copy the same one.
	if same, _ := assetVersion(files()); same != base {
		t.Errorf("an identical copy gives %s, want %s", same, base)
	}
	changed := files()
	changed["style.css"] = &fstest.MapFile{Data: []byte("body{color:#001}")}
	if v, _ := assetVersion(changed); v == base {
		t.Error("a changed byte in style.css gives the same version")
	}
	// (d) an additional file changes the value.
	extra := files()
	extra["new.js"] = &fstest.MapFile{Data: []byte("y()")}
	if v, _ := assetVersion(extra); v == base {
		t.Error("an additional file gives the same version")
	}
	// A file that moves to another path changes it as well.
	moved := files()
	moved["fonts/b.woff2"] = moved["fonts/a.woff2"]
	delete(moved, "fonts/a.woff2")
	if v, _ := assetVersion(moved); v == base {
		t.Error("a renamed file gives the same version")
	}

	// A worker without the placeholder is an error, not a silent fixed name.
	fixed := files()
	fixed["sw.js"] = &fstest.MapFile{Data: []byte(`const CACHE = "approk-ui-v1";`)}
	if _, err := serviceWorkerSource(fixed); err == nil {
		t.Error("a sw.js without the placeholder is accepted")
	}
	src, err := serviceWorkerSource(files())
	if err != nil || !swCacheLineRe.Match(src) {
		t.Errorf("serviceWorkerSource = %q, %v", src, err)
	}
}

func TestServiceWorkerBehaviour(t *testing.T) {
	t.Parallel()
	node(t, "sw_test.js", "sw.js")
}

func TestUpdatePromptBehaviour(t *testing.T) {
	t.Parallel()
	node(t, "pwa_test.js", "pwa.js")
}

func TestNotificationSettingsBehaviour(t *testing.T) {
	t.Parallel()
	node(t, "push_test.js", "push.js")
}

func TestServiceWorkerAndManifestAreRevalidated(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	if strings.Contains(readFile(t, "static/app.js"), "serviceWorker") {
		t.Error("app.js still touches the service worker")
	}
	if js := readFile(t, "static/pwa.js"); !strings.Contains(js, `register("/sw.js")`) {
		t.Error("pwa.js does not register the service worker")
	}
}
