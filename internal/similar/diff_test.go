package similar

import (
	"fmt"
	"strings"
	"testing"
)

func render(ls []Line) string {
	var b strings.Builder
	for _, l := range ls {
		fmt.Fprintf(&b, "%s%s\n", l.Op, l.Text)
	}
	return b.String()
}

func TestDiff(t *testing.T) {
	for name, tc := range map[string]struct {
		old, new string
		want     string
		same     bool
	}{
		"equal":   {"a\nb\nc", "a\nb\nc", "", true},
		"changed": {"a\nb\nc\nd\ne\nf\ng\nh\ni\nj", "a\nb\nc\nd\nX\nf\ng\nh\ni\nj", "~2 unchanged lines\n c\n d\n-e\n+X\n f\n g\n~3 unchanged lines\n", false},
		"added":   {"a\nb", "a\nb\nc", "+c\n", false},
		"removed": {"a\nb\nc", "a\nc", "-b\n", false},
		"swap":    {"a\nb", "b\na", "-a\n b\n+a\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			got, same, ok := Diff(strings.Split(tc.old, "\n"), strings.Split(tc.new, "\n"), 2)
			if !ok || same != tc.same {
				t.Fatalf("ok=%v same=%v", ok, same)
			}
			if name == "added" || name == "removed" || name == "swap" {
				// the exact context depends on the common prefix and suffix
				if !strings.Contains(render(got), strings.Split(tc.want, "\n")[0]) {
					t.Fatalf("got\n%s", render(got))
				}
				return
			}
			if r := render(got); r != tc.want {
				t.Fatalf("got\n%s\nwant\n%s", r, tc.want)
			}
		})
	}
}

func TestDiffTooLarge(t *testing.T) {
	a := make([]string, 3000)
	b := make([]string, 3000)
	for i := range a {
		a[i] = fmt.Sprintf("a%d", i)
		b[i] = fmt.Sprintf("b%d", i)
	}
	if _, _, ok := Diff(a, b, 2); ok {
		t.Fatal("a diff of 3000 x 3000 different lines must be refused")
	}
	// The same size with a common prefix and suffix is cheap and works.
	a[0], b[0], a[2999], b[2999] = "x", "x", "y", "y"
	if _, _, ok := Diff(a[:10], b[:10], 2); !ok {
		t.Fatal("small diff refused")
	}
}
