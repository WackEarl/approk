package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDocumentsDefaults(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	d := c.Documents
	if d.MaxBytes != 1<<20 || d.MaxImageBytes != 2<<20 || d.MaxImages != 6 || d.ImportDir != "" {
		t.Fatalf("defaults: %+v", d)
	}
}

func TestDocumentsValidation(t *testing.T) {
	const bytes, count = "documents.max_image_bytes must be between 65536 (64 KiB) and 16777216 (16 MiB)", "documents.max_images must be between 1 and 20"
	for _, tc := range []struct{ key, val, want string }{
		{"max_image_bytes", "65535", bytes}, {"max_image_bytes", "16777217", bytes}, {"max_image_bytes", "-1", bytes},
		{"max_images", "21", count}, {"max_images", "-1", count},
		{"import_dir", "/does/not/exist", "documents.import_dir must be an existing directory"},
	} {
		if _, err := Parse([]byte("documents:\n  " + tc.key + ": " + tc.val + "\n")); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %s = %v, want %q", tc.key, tc.val, err, tc.want)
		}
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte("documents:\n  import_dir: " + file + "\n")); err == nil {
		t.Error("a file was accepted as import_dir")
	}
	dir := t.TempDir()
	for _, in := range []string{
		"documents:\n  max_image_bytes: 65536\n  max_images: 1\n",
		"documents:\n  max_image_bytes: 16777216\n  max_images: 20\n  import_dir: " + dir + "\n",
	} {
		if _, err := Parse([]byte(in)); err != nil {
			t.Errorf("%q: %v", in, err)
		}
	}
}
