package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// No card and no message has a coloured stripe on the left; only the lines
// that show an indentation or a quote are wider than 1 px. Every message in
// the templates has its row.
func TestNoLeftStripe(t *testing.T) {
	t.Parallel()
	width := regexp.MustCompile(`(\d*\.?\d+)px`)
	for _, bl := range cssBlocks(readFile(t, "static/style.css")) {
		for k, v := range cssDecls(bl[1]) {
			if k != "border-left" && k != "border-left-width" {
				continue
			}
			m := width.FindStringSubmatch(v)
			if m == nil {
				continue
			}
			if px, _ := strconv.ParseFloat(m[1], 64); px > 1 && !strings.Contains(bl[0], "arg-list") && !strings.Contains(bl[0], ".reason blockquote") {
				t.Errorf("%s { %s: %s }", bl[0], k, v)
			}
		}
	}
	files, _ := filepath.Glob("templates/*.html")
	message := regexp.MustCompile(`<(p|div) class="(flash|error|warn)[ "{]`)
	n := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			if message.MatchString(line) {
				n++
				if !strings.Contains(line, `{{template "mrib"`) {
					t.Errorf("%s: message without its row: %.150s", f, line)
				}
			}
		}
	}
	if n < 10 {
		t.Errorf("only %d messages found", n)
	}
}
