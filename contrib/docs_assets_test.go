package contrib

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	mdLink   = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	htmlRef  = regexp.MustCompile(`(?:src|srcset|href)="([^"]+)"`)
	schemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// localRefs returns the local files a Markdown or HTML document points to,
// relative to the directory of the document.
func localRefs(doc string) []string {
	var refs []string
	for _, re := range []*regexp.Regexp{mdLink, htmlRef} {
		for _, m := range re.FindAllStringSubmatch(doc, -1) {
			ref := m[1]
			if schemeRe.MatchString(ref) || strings.HasPrefix(ref, "#") || strings.HasPrefix(ref, "//") {
				continue
			}
			if i := strings.IndexByte(ref, '#'); i >= 0 {
				ref = ref[:i]
			}
			if ref != "" {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

// TestDocumentReferencesExist checks that every local file referenced from
// the README and from assets/README.md, including images in HTML picture
// elements, exists in the repository.
func TestDocumentReferencesExist(t *testing.T) {
	root := ".."
	for _, name := range []string{"README.md", "assets/README.md"} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		refs := localRefs(string(b))
		if len(refs) == 0 {
			t.Fatalf("%s: no local references found", name)
		}
		for _, ref := range refs {
			p := filepath.Join(root, filepath.Dir(name), ref)
			if strings.HasPrefix(ref, "/") {
				p = filepath.Join(root, ref)
			}
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s references %s: %v", name, ref, err)
			}
		}
	}
}

// TestBrandAssets checks that the brand images in assets/ have the sizes
// documented in assets/README.md and that assets/icon.svg is the icon of the
// web UI.
func TestBrandAssets(t *testing.T) {
	sizes := map[string][2]int{
		"assets/favicon-16.png":     {16, 16},
		"assets/favicon-32.png":     {32, 32},
		"assets/favicon-48.png":     {48, 48},
		"assets/favicon-180.png":    {180, 180},
		"assets/favicon-192.png":    {192, 192},
		"assets/favicon-512.png":    {512, 512},
		"assets/social-preview.png": {1280, 640},
	}
	for name, want := range sizes {
		b, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := [2]int{cfg.Width, cfg.Height}; got != want {
			t.Errorf("%s: size %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]string{
		"assets/banner.svg":         `width="1280" height="320"`,
		"assets/banner-dark.svg":    `width="1280" height="320"`,
		"assets/social-preview.svg": `width="1280" height="640"`,
	} {
		b, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), want) {
			t.Errorf("%s: missing %s", name, want)
		}
	}
	// The banners show the logo only (two shapes: "appr" and "ok"); the
	// tagline stands right below them in the README.
	for _, name := range []string{"assets/banner.svg", "assets/banner-dark.svg"} {
		b, err := os.ReadFile(filepath.Join("..", name))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(string(b), "<path"); got != 2 {
			t.Errorf("%s: %d paths, want 2 (the logo without a tagline)", name, got)
		}
		if strings.Contains(string(b), "Bots request actions") {
			t.Errorf("%s: contains the tagline", name)
		}
	}
	icon, err := os.ReadFile("../assets/icon.svg")
	if err != nil {
		t.Fatal(err)
	}
	ui, err := os.ReadFile("../internal/server/static/icon.svg")
	if err != nil {
		t.Fatal(err)
	}
	if string(icon) != string(ui) {
		t.Error("assets/icon.svg differs from internal/server/static/icon.svg; run contrib/make-icons.sh")
	}
}
