package server

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// No card and no message has a coloured stripe on the left; only the lines
// that show an indentation or a quote are wider than 1 px.
func TestNoLeftStripe(t *testing.T) {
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
}
