package highlight

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func text(spans []Span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.Text)
	}
	return b.String()
}

// The spans have the classes of the style sheet and add up to the script.
func TestHighlightClasses(t *testing.T) {
	for _, c := range []struct {
		language, code string
		want           []Span
	}{
		{"bash", "#!/bin/bash\n# note\nif true && a; then echo 7 \"$HOME\"; fi", []Span{
			{"hl-comment", "#!/bin/bash\n# note"}, {"hl-keyword", "if"}, {"hl-name", "true"}, {"hl-keyword", "then"},
			{"hl-name", "echo"}, {"hl-string", `"`}, {"hl-variable", "$HOME"}, {"hl-number", "7"}, {"hl-keyword", "fi"}}},
		{"sh", "A=1\n", []Span{{"hl-variable", "A"}}},
		{"python", "@deco\ndef f(x):\n    return 'a' and 1  # c", []Span{
			{"hl-name", "@deco"}, {"hl-keyword", "def"}, {"hl-name", "f"}, {"hl-keyword", "return"}, {"hl-string", "'a'"},
			{"hl-keyword", "and"}, {"hl-number", "1"}, {"hl-comment", "# c"}}},
	} {
		got, ok := Code(t.Context(), c.language, c.code)
		if !ok || text(got) != c.code {
			t.Errorf("%s: ok %v, text %q", c.language, ok, text(got))
		}
		for _, w := range c.want {
			if !slices.ContainsFunc(got, func(s Span) bool { return s.Class == w.Class && strings.Contains(s.Text, w.Text) }) {
				t.Errorf("%s lacks %q in %q", c.language, w, got)
			}
		}
	}
}

// What a lexer could change stays: carriage returns, no line feed at the end,
// control characters.
func TestHighlightKeepsTheText(t *testing.T) {
	for _, code := range []string{"echo a\r\necho b\r", "\r\n\r\n", "# end\r", "\n\necho", "echo \u202ex\x00y\ufeff", "\t \u00a0", "cat <<E\r\nx\r\nE\r\n", "é\U0001F600'"} {
		for _, language := range []string{"bash", "sh", "python"} {
			if got, ok := Code(t.Context(), language, code); !ok || text(got) != code {
				t.Errorf("%s, %q: ok %v, got %q", language, code, ok, text(got))
			}
		}
	}
}

func TestHighlightWithoutSpans(t *testing.T) {
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for name, c := range map[string]struct {
		ctx            context.Context
		language, code string
	}{
		"another language": {t.Context(), "docker", "restart web"},
		"empty":            {t.Context(), "bash", ""},
		"too long":         {t.Context(), "bash", strings.Repeat("é", MaxChars+1)},
		"no time":          {ended, "bash", "echo"},
		// The lexer gives U+FFFD for a byte that is no text: not the same.
		"not UTF-8": {t.Context(), "bash", "echo \xff"},
	} {
		if got, ok := Code(c.ctx, c.language, c.code); ok || got != nil {
			t.Errorf("%s: got %q", name, got)
		}
	}
	if _, ok := Code(t.Context(), "bash", strings.Repeat("é", MaxChars)); !ok {
		t.Error("a script of exactly MaxChars characters has no spans")
	}
}

func TestHighlightFormat(t *testing.T) {
	for name, c := range map[string]struct {
		language, code, want string
	}{
		"bash":              {"bash", "# why\nif [[ -f a ]];then\necho   hi # x\nfi", "# why\nif [[ -f a ]]; then\n  echo hi # x\nfi\n"},
		"sh":                {"sh", "for x in 1 2;do echo $x;done\n", "for x in 1 2; do echo $x; done\n"},
		"formatted already": {"bash", "echo hi\n", ""},
		"no line end":       {"bash", "echo hi", ""},
		"does not parse":    {"bash", "if   true", ""},
		"not POSIX":         {"sh", "a=(1   2)", ""},
		"python":            {"python", "x   = 1", ""},
		"docker":            {"docker", "restart   web", ""},
		"too long":          {"bash", "echo   " + strings.Repeat("a", MaxChars), ""},
	} {
		got, ok := Format(t.Context(), c.language, c.code)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%s: %q, %v", name, got, ok)
		}
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok := Format(ended, "bash", "echo   hi"); ok {
		t.Error("formatted without time")
	}
}

// nested are texts of MaxChars characters that nest as deeply as possible or
// that a regular expression could try again and again.
func nested() map[string]string {
	out := map[string]string{}
	for _, s := range []string{"(", "$(", "((", "`", "\"$(", "${a:-", "<<a\n", "[", "f'{"} {
		out[fmt.Sprintf("open %q", s)] = strings.Repeat(s, MaxChars/len(s))
	}
	for _, p := range [][3]string{{"(", "a", ")"}, {"$(", "a", ")"}, {"((", "1", "))"}, {"if a; then ", "a", "; fi"}, {"${a:-", "a", "}"}} {
		n := (MaxChars - len(p[1])) / (len(p[0]) + len(p[2]))
		for _, depth := range []int{n, n / 10} { // the parser refuses the deepest
			out[fmt.Sprintf("%d times %q", depth, p)] = strings.Repeat(p[0], depth) + p[1] + strings.Repeat(p[2], depth)
		}
	}
	return out
}

// Deep nesting must not end the process: Go cannot recover a stack overflow.
// Under the race detector some of them take many seconds, so each has only one.
func TestHighlightNestedCode(t *testing.T) {
	var slowCode, slowFormat time.Duration
	for name, code := range nested() {
		for _, language := range []string{"bash", "sh", "python"} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			start := time.Now()
			if got, ok := Code(ctx, language, code); ok && text(got) != code {
				t.Errorf("%s, %s: the text changed", language, name)
			} else if !ok {
				t.Logf("%s, %s: no spans", language, name)
			}
			slowCode = max(slowCode, time.Since(start))
			cancel()
			ctx, cancel = context.WithTimeout(t.Context(), time.Second)
			start = time.Now()
			if got, ok := Format(ctx, language, code); ok && len([]rune(got)) > MaxChars {
				t.Errorf("%s, %s: %d characters", language, name, len([]rune(got)))
			}
			slowFormat = max(slowFormat, time.Since(start))
			cancel()
		}
	}
	t.Logf("slowest: colours %v, formatting %v", slowCode, slowFormat)
}

// The result is there or the time is over, whatever the work does. A panic in
// it does not end the process.
func TestHighlightBounded(t *testing.T) {
	if v, ok := bounded(t.Context(), func() (int, error) { return 1, nil }); !ok || v != 1 {
		t.Errorf("got %d, %v", v, ok)
	}
	if _, ok := bounded(t.Context(), func() (int, error) { return 1, errors.New("no") }); ok {
		t.Error("an error counts as a result")
	}
	if _, ok := bounded(t.Context(), func() (int, error) { panic("no") }); ok {
		t.Error("a panic counts as a result")
	}
	// All workers hang: nobody waits longer than its own time.
	release := make(chan struct{})
	for range maxWorkers + 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
		if _, ok := bounded(ctx, func() (int, error) { <-release; return 1, nil }); ok {
			t.Error("a result without the work")
		}
		cancel()
	}
	close(release)
	if _, ok := bounded(t.Context(), func() (int, error) { return 1, nil }); !ok {
		t.Error("the workers do not come back")
	}
}
