package docs

import (
	"strings"
	"testing"
)

// TestClientDirName pins what a client name must look like to be used as a
// directory below import_dir: no path separator, no leading dot or dash, at
// most 64 characters.
func TestClientDirName(t *testing.T) {
	for name, ok := range map[string]bool{
		"bot":                   true,
		"Bot-1":                 true,
		"a.b_c-d":               true,
		"7":                     true,
		strings.Repeat("a", 64): true,
		strings.Repeat("a", 65): false,
		"":                      false,
		".":                     false,
		"..":                    false,
		".hidden":               false,
		"-x":                    false,
		"_x":                    false,
		"a/b":                   false,
		"../a":                  false,
		"a\\b":                  false,
		"a b":                   false,
		"bot\n":                 false,
		"a\x00":                 false,
		"b\u00f6t":              false,
	} {
		if got := clientDirName.MatchString(name); got != ok {
			t.Errorf("%q: accepted=%v, want %v", name, got, ok)
		}
	}
}
