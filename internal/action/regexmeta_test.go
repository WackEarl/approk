package action

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// restricted reports whether the check for approval: none accepts the
// pattern, and the first message if not.
func restricted(p string) (bool, string) {
	out := UnrestrictedParams([]Param{{Name: "p", Type: "string", Pattern: p}})
	if len(out) == 0 {
		return true, ""
	}
	return false, out[0]
}

// The patterns of the review of v1.1.0 (A2, #411) passed the sample values of
// 1.1.0 and each lets a metacharacter into the value. The syntax tree shows
// it, and the message names it.
func TestPatternMetaFindsWhatSamplesMissed(t *testing.T) {
	for pattern, want := range map[string]string{
		`^(a|b|c.*)$`:     "a carriage return", // . is no newline
		`^id:.+$`:         "a carriage return",
		`^/srv/.+$`:       "a carriage return",
		`^backup-.*$`:     "a carriage return",
		`^.{7}$`:          "a carriage return",
		`^[a-z]+;[0-9]+$`: "a semicolon", // a literal ; in the middle
		`^a;$`:            "a semicolon", // only at the end
		`^;a$`:            "a semicolon", // only at the start
		`^x(a|;)y$`:       "a semicolon", // in one branch of a group
		`^(?:a|b)+&$`:     "an ampersand &",
		`^[a-z]+|;$`:      "a semicolon", // wrapped, it is a whole value of letters or a single ;
	} {
		ok, msg := restricted(pattern)
		if ok {
			t.Errorf("%s: reported as restricted", pattern)
			continue
		}
		if !strings.Contains(msg, "shell metacharacters: ") || !strings.Contains(msg, want) {
			t.Errorf("%s: %q does not name %q", pattern, msg, want)
		}
	}
}

func quoteMeta(c string) string {
	switch c {
	case "\n":
		return `\n`
	case "\r":
		return `\r`
	}
	return "\\" + c
}

// One row per character and per way to write it in a pattern, so that a
// character that is dropped from the list, or a kind of node that the walk
// over the syntax tree forgets, is noticed.
func TestPatternMetaEveryCharacterInEverySpelling(t *testing.T) {
	chars := map[string]string{
		"\n": "a newline", "\r": "a carriage return", ";": "a semicolon",
		"`": "a backtick", "$": "a dollar sign $", "|": "a pipe |",
		"&": "an ampersand &", ">": "a greater-than sign >", "<": "a less-than sign <",
	}
	spell := map[string]func(c string) string{
		"class":       func(c string) string { return "^[a-z" + quoteMeta(c) + "]+$" },
		"literal":     func(c string) string { return "^a" + quoteMeta(c) + "b$" },
		"alternative": func(c string) string { return "^(?:a|" + quoteMeta(c) + ")$" },
		"group":       func(c string) string { return "^(a(" + quoteMeta(c) + ")?)+$" },
		"repeat":      func(c string) string { return "^a{2}" + quoteMeta(c) + "{1,3}$" },
		"range of one": func(c string) string {
			return fmt.Sprintf("^[%s-%s]$", quoteMeta(c), quoteMeta(c))
		},
		"hex":    func(c string) string { return fmt.Sprintf(`^\x{%x}$`, []rune(c)[0]) },
		"quoted": func(c string) string { return `^\Q` + c + `\E$` },
		"flag":   func(c string) string { return "^(?i)a" + quoteMeta(c) + "$" },
	}
	for c, want := range chars {
		for name, sp := range spell {
			p := sp(c)
			ok, msg := restricted(p)
			if ok || !strings.Contains(msg, want) {
				t.Errorf("%s of %q: %q gives %q, want %q named", name, want, p, msg, want)
			}
		}
	}
}

// Classes that cover a character without naming it, and the escapes that
// stand for such classes.
func TestPatternMetaClassesAndEscapes(t *testing.T) {
	for p, want := range map[string]string{
		`^[\x00-\x1f]+$`: "a newline",
		`^[!-/]+$`:       "a dollar sign $", // ! to /: has $ and &, not ; | < >
		`^[:-@]+$`:       "a semicolon",     // : to @: has ; < >
		`^[{-~]+$`:       "a pipe |",
		`^[^a-z]+$`:      "a newline",
		`^\s+$`:          "a newline",
		`^\W+$`:          "a newline",
		`^\D+$`:          "a newline",
		`^\S+$`:          "a semicolon", // \S has no newline and no carriage return
		`^[[:punct:]]+$`: "a semicolon",
		`^\pP+$`:         "a semicolon", // Unicode punctuation
		`^(?s).+$`:       "a newline",
		`^(?s:.)$`:       "a newline",
		`^.$`:            "a carriage return", // no newline without (?s)
	} {
		ok, msg := restricted(p)
		if ok || !strings.Contains(msg, want) {
			t.Errorf("%s: %q, want %q named", p, msg, want)
		}
	}
}

// Patterns for approval: none that stay allowed.
func TestPatternMetaLetsRestrictedPatternsThrough(t *testing.T) {
	for _, p := range []string{
		`^[a-z0-9-]{1,32}$`,
		`^(start|stop|restart)$`,
		`^[A-Za-z0-9 .,:-]{1,120}$`,
		`^[A-Za-z0-9 .,:'"()/@%+=_-]{1,200}$`, // quotes and brackets are not in the list
		`^v[0-9]+\.[0-9]+\.[0-9]+$`,
		`^[0-9a-f]{12}$`,
		`^\d{1,5}$`,
		`^\w+$`,
		`^\pL+$`,
		`^[\p{L}\p{N} ]+$`,
		`^(?i)[a-z]+$`,
		`^[a-z]+|[0-9]$`,
		// A negated class that names all nine is a list of what is not
		// allowed. It passes (the samples of 1.1.0 let it through too); an
		// allowlist is safer, and docs/actions.md says so.
		`^[^;|&$<>` + "`" + `\r\n]+$`,
	} {
		if ok, msg := restricted(p); !ok {
			t.Errorf("%s: refused: %s", p, msg)
		}
	}
}

// What cannot be read is refused: a pattern that does not compile, and one
// that only compiles with the wrapper (^a)(b$ and ^a\Q$).
func TestPatternMetaBrokenPattern(t *testing.T) {
	for _, p := range []string{`^a)(b$`, `^(a$`, `^[a$`, `^a\Q$`} {
		ok, msg := restricted(p)
		if ok || !strings.Contains(msg, "invalid pattern") {
			t.Errorf("%s: %v %q, want invalid pattern", p, ok, msg)
		}
	}
}

// The message names up to three characters, in a fixed order, and counts the
// rest.
func TestPatternMetaDescribe(t *testing.T) {
	for p, want := range map[string]string{
		`^[a;]+$`:     "(pattern allows shell metacharacters: a semicolon)",
		`^[a;|]+$`:    "a semicolon, a pipe |)",
		`^[a;|&]+$`:   "a semicolon, a pipe |, an ampersand &)",
		`^[a;|&>]+$`:  "a semicolon, a pipe |, an ampersand & and 1 more)",
		`^[a;|&<>]+$`: "a semicolon, a pipe |, an ampersand & and 2 more)",
	} {
		_, msg := restricted(p)
		if !strings.HasSuffix(msg, want) {
			t.Errorf("%s: %q, want it to end with %q", p, msg, want)
		}
	}
}

// ---- against the check of 1.1.0 ----

// oldSamples are the sample values of 1.1.0: a pattern that accepts one of
// them was refused for approval: none, and no other pattern was.
var oldSamples = []string{
	"a;b $(c) `d` 'e' \"f\" | g & h > i", "a\nb", "a\rb", "a;b", "a`b`", "a$(b)", "a|b", "a&b", "a>b", "a<b",
}

func oldRefuses(p string) bool {
	re, err := compilePattern(p)
	if err != nil {
		return true
	}
	return slices.ContainsFunc(oldSamples, re.MatchString)
}

// patternCorpus is a set of anchored patterns: every atom in some shapes,
// and every pair of atoms in a few shapes. It holds patterns with a
// metacharacter in the middle, at the start, at the end, in a branch, in a
// repetition that can be zero, and patterns with none.
func patternCorpus() []string {
	atoms := []string{
		"a", "[a-z]", "[a-z0-9-]", ";", `\n`, `\r`, "[^;]", "[^a]", ".", "(?s).", `\S`, `\s`, `\w`, `\W`, `\d`, `\D`,
		"[$]", ">", `\|`, "[<>]", "&", "`", "x", `[ -~]`, `[ -/]`, `[0-9]`, `\pL`, `[^\n;]`,
		`[^$&|<>` + "`" + `;\n\r]`,
	}
	shapes := []string{"^%s$", "^%s+$", "^%s*$", "^%s{1,5}$", "^(?:%s|b)$", "^a%sb$", "^(%s)?c$", "^%s{0}c$"}
	var out []string
	for _, a := range atoms {
		for _, sh := range shapes {
			out = append(out, fmt.Sprintf(sh, a))
		}
	}
	for _, a := range atoms {
		for _, b := range atoms {
			out = append(out, "^"+a+"+"+b+"+$", "^(?:"+a+"|"+b+")+$", "^"+a+"?"+b+"{2}$")
		}
	}
	return out
}

// Everything that the sample values refused is refused now: the patterns
// that the new check lets through are a subset of those that the old one
// let through. The new one refuses more, and the test names a few patterns
// that only it refuses.
func TestPatternMetaRefusesEverythingTheSamplesRefused(t *testing.T) {
	onlyNew := map[string]bool{}
	for _, p := range patternCorpus() {
		ok, _ := restricted(p)
		switch {
		case oldRefuses(p) && ok:
			t.Errorf("%s: refused by the samples of 1.1.0, but not by the syntax tree", p)
		case !oldRefuses(p) && !ok:
			onlyNew[p] = true
		}
	}
	for _, p := range []string{`^;$`, `^b;c$`, `^.$`, `^x.+$`, `^a\S+;b$`} {
		if ok, _ := restricted(p); ok || oldRefuses(p) {
			t.Errorf("%s: want it refused now and not by the samples of 1.1.0 (now %v, before %v)", p, !ok, oldRefuses(p))
		}
	}
	if len(onlyNew) == 0 {
		t.Fatal("the corpus holds no pattern that the samples let through")
	}
}

// ---- soundness ----

// metaValues are values with a metacharacter in every place.
var metaValues = func() []string {
	var vs []string
	for _, m := range metaChars {
		c := string(m.r)
		vs = append(vs, c, "a"+c, c+"a", "a"+c+"b", "aa"+c+"bb", "1"+c+"2", "a"+c+"c", "c"+c+"c", "b"+c)
	}
	return append(vs, "a$(b)", "a\n;b", "foo; rm -rf /", "id:$(id)", "/srv/a;b", "backup-x\n")
}()

func hasMeta(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return slices.ContainsFunc(metaChars, func(m metaChar) bool { return m.r == r })
	})
}

// checkSound fails when the check accepts a pattern that the validation of a
// value lets a metacharacter through: the set read from the tree must hold
// every character that the pattern can match.
func checkSound(t *testing.T, p string, values []string) {
	t.Helper()
	re, err := compilePattern(p)
	if err != nil || !anchoredPattern(p) {
		return
	}
	if ok, _ := restricted(p); !ok {
		return
	}
	for _, v := range values {
		if hasMeta(v) && re.MatchString(v) {
			t.Errorf("pattern %q is accepted, but it matches %q", p, v)
		}
	}
}

func TestPatternMetaIsSound(t *testing.T) {
	for _, p := range patternCorpus() {
		checkSound(t, p, metaValues)
	}
}

// FuzzPatternMetaSound runs its seeds with go test: a pattern that the check
// accepts must not match a value with a metacharacter.
func FuzzPatternMetaSound(f *testing.F) {
	for _, p := range []string{`^(a|b|c.*)$`, `^id:.+$`, `^[a-z]+;[0-9]+$`, `^foo|bar$`, `^(?m)[a-z]+$`, `^[^;]+$`, `^\w+$`, `^[a-z]+(?m)$`, `^\Q;\E$`} {
		for _, v := range []string{"abc", "foo; id", "id:$(id)", "a\nb", "a;1", "bar"} {
			f.Add(p, v)
		}
	}
	f.Fuzz(func(t *testing.T, p, v string) {
		if len(p) > 200 {
			return
		}
		checkSound(t, p, []string{v})
	})
}
