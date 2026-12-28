package docs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocumentTextImportPath(t *testing.T) {
	p := pngBytes(t, 2, 2)
	dir := t.TempDir()
	ds, st := newStore(t, 4096)
	ds.WithImages(DefaultMaxImageBytes, DefaultMaxImages, dir)
	share := func(rel string) error {
		// The name is given, so the path check decides and not the check of
		// the file name.
		_, err := ds.CreateAs(t.Context(), "c1", "bot", md(Attachment{Name: "a.png", Path: rel}))
		return err
	}
	put := func(rel string) {
		full := filepath.Join(dir, "bot", rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, rel := range map[string]string{
		"line feed":            "run\n1/a.png",
		"tab":                  "run\t1/a.png",
		"right-to-left":        "run\u202e1/a.png",
		"carriage return":      "run\r1/a.png",
		"in the file name":     "run1/a\u202e.png",
		"line separator":       "run\u20281/a.png",
		"zero width joiner":    "run\u200d1/a.png",
		"variation selector 1": "run\ufe001/a.png",
	} {
		put(rel)
		err := share(rel)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "not found or not allowed") {
			t.Errorf("%s: %v", name, err)
		} else if strings.ContainsAny(err.Error(), "\n\t\r\u202e\u2028\u200d") {
			t.Errorf("%s: raw character in %q", name, err)
		}
	}
	if got, err := st.Documents(t.Context(), 10); err != nil || len(got) != 0 {
		t.Fatalf("documents = %d, %v", len(got), err)
	}
	put("run1/a.png")
	if err := share("run1/a.png"); err != nil {
		t.Fatalf("normal path: %v", err)
	}
}

func TestDocumentTextTitleAndAlt(t *testing.T) {
	p := pngBytes(t, 2, 2)
	ds, st := newStore(t, 4096)
	titled := md()
	titled.Title = "invoice\u202egnp.exe"
	alted := attach("a.png", p)
	alted.Alt = "before\u202eafter"
	for field, in := range map[string]Input{"title:": titled, "attachment a.png: alt text:": md(alted)} {
		_, err := ds.Create(t.Context(), "c1", in)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), field) || !strings.Contains(err.Error(), "U+202E") {
			t.Errorf("%s %v", field, err)
		}
	}
	if got, err := st.Documents(t.Context(), 10); err != nil || len(got) != 0 {
		t.Fatalf("documents = %d, %v", len(got), err)
	}
	fine := attach("a.png", p)
	fine.Alt = "Überblick ✅ 🎉 ❤\ufe0f"
	in := md(fine)
	in.Title = "Änderungen für Köln ✅ 🎉 ❤\ufe0f"
	if _, err := ds.Create(t.Context(), "c1", in); err != nil {
		t.Fatalf("umlauts and emoji: %v", err)
	}
}
