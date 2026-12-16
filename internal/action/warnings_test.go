package action

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestDescribeWarnings(t *testing.T) {
	none := DescribeWarnings(nil)
	if none.Headline != "" || len(none.Items) != 0 {
		t.Fatalf("no warnings gave %+v", none)
	}
	one := DescribeWarnings([]string{`part a: safe part contains rm (deletes files), but a safe part must change nothing`})
	if one.Headline != "1 warning: rm" || one.Items[0].Part != "part a" || !strings.Contains(one.Items[0].Text, "marked safe") {
		t.Fatalf("one warning: %+v", one)
	}
	d := DescribeWarnings([]string{
		`part a: code contains rm (deletes files)`,
		`part b: code contains rm (deletes files)`,
		`part b: mentions protected path "/etc/"`,
		`part b: shellcheck: In - line 2: SC2086`,
		`something an executor said`,
	})
	if want := "5 warnings: rm, protected path, shell check, note"; d.Headline != want {
		t.Fatalf("headline %q, want %q", d.Headline, want)
	}
	if d.Items[4].Text != "something an executor said" || d.Items[4].Raw != d.Items[4].Text {
		t.Fatalf("unknown warning: %+v", d.Items[4])
	}
}

// Every message of the validator is understood by DescribeWarnings, so none
// of them ends up as a bare "note".
func TestValidatorMessagesAreDescribed(t *testing.T) {
	for _, w := range []string{
		fmt.Sprintf(warnSafeContains, "part x", "sed -i", "edits files in place"),
		fmt.Sprintf(warnContains, "part x", "dd", "writes raw data"),
		fmt.Sprintf(warnProtected, "part x", "/boot/"),
		fmt.Sprintf(warnLong, "part x", 9000, 8000),
		fmt.Sprintf(warnRestarts, "part x"),
		fmt.Sprintf(warnOptional, "part x", "name"),
	} {
		it := DescribeWarnings([]string{w}).Items[0]
		if it.Kind == kindOther || it.Part != "part x" {
			t.Errorf("%q was read as %+v", w, it)
		}
	}
}

func TestPatternNames(t *testing.T) {
	for expr := range patternNames {
		if _, err := regexp.Compile(expr); err != nil {
			t.Errorf("%q: %v", expr, err)
		}
	}
	for _, expr := range []string{`\brm\s`, `>>`} {
		if n, w := patternName(expr); n == "" || w == "" || strings.HasPrefix(n, "pattern") {
			t.Errorf("%q has no plain name: %q %q", expr, n, w)
		}
	}
	if n, _ := patternName(`foo(bar)`); n != `pattern "foo(bar)"` {
		t.Errorf("own pattern named %q", n)
	}
}

// The patterns are not only for safe parts: an irreversible part that
// deletes something shows it in the risk line, in plain words.
func TestPatternsApplyToEveryCategory(t *testing.T) {
	a := loadExample(t)
	hits := 0
	for i := range a.Parts {
		a.Parts[i].Code += "\nrm /tmp/x\n"
	}
	res, err := Validate(a, opts())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range res.Warnings {
		if strings.Contains(w, "contains pattern") {
			hits++
		}
	}
	if hits < len(a.Parts) {
		t.Fatalf("%d hits for %d parts: %q", hits, len(a.Parts), res.Warnings)
	}
	if h := DescribeWarnings(res.Warnings).Headline; !strings.Contains(h, "rm") {
		t.Fatalf("headline %q", h)
	}
}
