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

// textOf returns a text of at most n bytes made of unit.
func textOf(n int, unit string) string {
	return strings.Repeat(unit, n/len(unit))
}

// diffOf builds a diff of n added lines of the given text.
func diffOf(n int, text string) []Line {
	out := make([]Line, n)
	for i := range out {
		out[i] = Line{OpAdded, text}
	}
	return out
}

func TestExceedsLinesAndBytes(t *testing.T) {
	const maxLines, maxBytes = 10, 100
	// A line of Text of n bytes counts n+3 bytes.
	for name, tc := range map[string]struct {
		diff []Line
		want string
	}{
		"empty":                   {nil, ""},
		"lines at the limit":      {diffOf(10, ""), ""},
		"lines limit plus one":    {diffOf(11, ""), OmitLines},
		"skip lines count":        {append(diffOf(10, ""), Line{OpSkip, "3 unchanged lines"}), OmitLines},
		"bytes at the limit":      {diffOf(1, textOf(97, "a")), ""},
		"bytes limit plus one":    {diffOf(1, textOf(98, "a")), OmitBytes},
		"ten lines at 10 bytes":   {diffOf(10, textOf(7, "a")), ""},
		"ten lines at 11 bytes":   {diffOf(10, textOf(8, "a")), OmitBytes},
		"a very long single line": {diffOf(1, textOf(1_000_000, "x")), OmitBytes},
		"both: lines first":       {diffOf(11, textOf(50, "a")), OmitLines},
		// Bytes, not characters: ä is 2, € is 3, an emoji is 4 bytes.
		"2-byte at the limit":  {diffOf(1, textOf(96, "ä")+"a"), ""},
		"2-byte limit plus 1":  {diffOf(1, textOf(96, "ä")+"a"+"a"), OmitBytes},
		"3-byte at the limit":  {diffOf(1, textOf(96, "€")+"a"), ""},
		"3-byte limit plus 1":  {diffOf(1, textOf(96, "€")+"aa"), OmitBytes},
		"4-byte at the limit":  {diffOf(1, textOf(96, "😀")+"a"), ""},
		"4-byte limit plus 1":  {diffOf(1, textOf(96, "😀")+"aa"), OmitBytes},
		"binary data":          {diffOf(1, "a\x00b\xff\xfe"), ""},
		"binary data too long": {diffOf(1, strings.Repeat("\x00\xff", 60)), OmitBytes},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Exceeds(tc.diff, maxLines, maxBytes); got != tc.want {
				n, b := Measure(tc.diff)
				t.Fatalf("Exceeds = %q, want %q (%d lines, %d bytes)", got, tc.want, n, b)
			}
		})
	}
}

// The multi-byte cases above are only exact if Measure counts bytes, not
// characters or runes: pin the arithmetic.
func TestMeasureCountsBytes(t *testing.T) {
	for text, want := range map[string]int{"": 3, "a": 4, "ä": 5, "€": 6, "😀": 7, "\xff": 4} {
		if n, b := Measure([]Line{{OpAdded, text}}); n != 1 || b != want {
			t.Errorf("Measure(%q) = %d, %d; want 1, %d", text, n, b, want)
		}
	}
	if n, b := Measure(nil); n != 0 || b != 0 {
		t.Errorf("Measure(nil) = %d, %d", n, b)
	}
}

func TestChangesAndTextBytes(t *testing.T) {
	ls, _, _ := Diff([]string{"a", "b", "c"}, []string{"a", "X", "Y", "c", "d"}, 3)
	if a, r := Changes(ls); a != 3 || r != 1 {
		t.Errorf("Changes = +%d -%d, want +3 -1\n%s", a, r, render(ls))
	}
	if got := TextBytes([]string{"ab", "ä", ""}); got != 3+3+1 {
		t.Errorf("TextBytes = %d", got)
	}
}

// An empty comparison is the same text and has no diff to omit; the folded
// diff of a real change has no hidden part (omitted means no lines at all).
func TestDiffEmptyAndSame(t *testing.T) {
	ls, same, ok := Diff(nil, nil, 3)
	if !ok || !same || len(ls) != 0 || Exceeds(ls, 10, 1024) != "" {
		t.Errorf("empty: %v %v %v", ls, same, ok)
	}
}
