package action

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/lint"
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
		fmt.Sprintf(warnDryRunCode, "part x"),
	} {
		it := DescribeWarnings([]string{w}).Items[0]
		if it.Kind == kindOther || it.Part != "part x" {
			t.Errorf("%q was read as %+v", w, it)
		}
	}
}

func TestPatternNames(t *testing.T) {
	for _, expr := range []string{`(?:^|[^\w-])rm\s`, `>>`} {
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

// What the default patterns find and what they leave alone. They are hints,
// not a parser: the cases show the limits as well as the rules.
func TestDefaultSafePatterns(t *testing.T) {
	res := make([]*regexp.Regexp, len(DefaultSafePatterns))
	for i, p := range DefaultSafePatterns {
		res[i] = regexp.MustCompile(p.Expr)
	}
	names := func(code string) []string {
		var out []string
		seen := map[string]bool{}
		text := withoutCommentLines(code)
		for i, re := range res {
			if re.MatchString(text) && !seen[DefaultSafePatterns[i].Name] {
				seen[DefaultSafePatterns[i].Name] = true
				out = append(out, DefaultSafePatterns[i].Name)
			}
		}
		return out
	}
	for code, want := range map[string]string{
		// A write to a file, relative or absolute.
		"echo hi > out.txt":              "redirect >",
		"echo hi >out.txt":               "redirect >",
		"echo hi > /etc/passwd":          "redirect >",
		"echo hi >/tmp/x":                "redirect >",
		"echo hi > /d":                   "redirect >",
		"echo hi > /dev/sda":             "redirect >",
		"echo hi > /dev/null.txt":        "redirect >",
		"echo hi > /dev/nullx":           "redirect >",
		"echo hi > /dev/":                "redirect >",
		"cmd 2> err.log":                 "redirect >",
		"cmd 2>/tmp/err.log":             "redirect >",
		"cmd &> all.log":                 "redirect >",
		"cmd >| out":                     "redirect >",
		"echo a\n> out.txt":              "redirect >",
		"cat x >> log":                   "append >>",
		"echo hi | tee out.txt":          "tee",
		"echo hi | tee -a out.txt":       "tee",
		"shred -u secret":                "shred/truncate",
		"truncate -s 0 log":              "shred/truncate",
		"find /tmp -name x -delete":      "find -delete",
		"rsync -a --delete a/ b/":        "rsync --delete",
		"chmod 600 key":                  "chmod/chown",
		"chown root file":                "chmod/chown",
		"systemctl restart nginx":        "systemctl",
		"systemctl --user stop x":        "systemctl",
		"docker rmi image":               "docker rm",
		"docker system prune -f":         "docker rm",
		"docker container rm web":        "docker rm",
		"mkfs.ext4 /dev/sdb1":            "mkfs",
		"kill -9 123":                    "kill -9",
		"sed -i s/a/b/ f":                "sed -i",
		"sed -ni s/a/b/p f":              "sed -i",
		"sed -n -i s/a/b/p f":            "sed -i",
		"sed --in-place s/a/b/ f":        "sed -i",
		"rm -f x":                        "rm",
		"dd if=/dev/zero of=x":           "dd",
		"mv a b":                         "mv",
		"echo hi > ../up.txt":            "redirect >",
		"echo pwned ->out.txt":           "redirect >", // "-" and then a redirect: writes out.txt
		"echo a->b":                      "redirect >",
		"echo pwned ->/etc/x":            "redirect >",
		"echo pwned --> out.txt":         "redirect >",
		"echo hi >&datei":                "redirect >",
		"echo hi >& datei":               "redirect >",
		"echo hi >&/tmp/datei":           "redirect >",
		"echo 'foo\n# bar'; rm victim":   "rm", // the # line is inside the quote
		"echo \"foo\n# bar\"; rm victim": "rm",
		"echo $(\n# c\nrm victim)":       "rm",
		"echo\u00a0#; rm victim2":        "rm", // a no-break space is no blank: no comment
		"\u00a0# x\nrm victim3":          "rm",
		"\u2003# x; rm victim4":          "rm",
		"echo hi >/tmp/a >/dev/null":     "redirect >",
		"[ \"$a\" > \"$b\" ] && echo x":  "redirect >", // in [ ] the > is a real redirect
		"echo 'a' ->out.txt":             "redirect >", // an arrow behind a quote on the line writes out.txt too
		"echo \"a\" ->out.txt":           "redirect >",
		"x='a'; echo pwned ->out.txt":    "redirect >",
		"echo \"a -> b\"":                "redirect >", // a false alarm: the text of an echo looks like a redirect
		"echo hi >&2x":                   "redirect >", // writes the file 2x
		"echo hi >&1file":                "redirect >",
		"echo hi >&2.log":                "redirect >",
		"echo hi >&10x":                  "redirect >",
		"echo hi >&-x":                   "redirect >",
		// A carriage return or a form feed is no blank for bash (RE2's \s has
		// them): >&2<CR> writes the file "2\r", >&<CR> and ><CR> write "\r".
		"echo hi >&2\r":                  "redirect >",
		"echo hi >&2\f":                  "redirect >",
		"echo hi >&10\r":                 "redirect >",
		"echo hi >&\r":                   "redirect >",
		"echo hi >\r":                    "redirect >",
		"echo foo\\\n# c; rm victim":     "rm", // the # line is joined to the line before
		"ls\\\n# a; rm victim":           "rm",
		"echo \"a\n# $(rm victim)\nb\"":  "rm", // $( in a # line inside a quoted text runs
		"cat <<EOF\n# $(rm victim)\nEOF": "rm",
		"echo \"a\n# `rm victim`\nb\"":   "rm", // a backtick does too
		"echo \"a\n# rm it's\nb\"":       "rm", // a quote in a # line: not dropped (an apostrophe in a real comment is found too)
		"echo foo \\\n# c; rm victim":    "rm", // with a blank before the backslash it is a comment in bash; it is found anyway (a hint is not quieter than needed)
	} {
		if !slices.Contains(names(code), want) {
			t.Errorf("%q: %v, want %q among them", code, names(code), want)
		}
	}
	for _, code := range []string{
		"echo hi > /dev/null",
		"echo hi >/dev/null",
		"echo hi > /dev/null 2>&1",
		"echo hi >/dev/null 2>&1",
		"echo hi 2>/dev/null",
		"echo hi 2> /dev/null; ls",
		"echo hi &>/dev/null",
		"echo hi >&2",
		"echo hi 2>&1",
		"echo hi 1>&2",
		"echo hi >&-",
		"echo hi >&2;",
		"echo hi >&2\n",
		"echo hi >&2\t",
		"echo hi >&2 \r", // a blank first: the CR is behind the word, nothing is written
		"echo hi >&2 | cat",
		"(echo hi >&2)",
		"echo hi >&10",
		"echo hi >&-;",
		"echo hi 2>&-",
		"echo hi >&/dev/null",
		"echo 'x' | sed s/a/b/",
		"sed -n 5p file",
		"sed -e s/a/b/ file",
		"# rm -rf / > /etc/passwd\nls",
		"  # echo > file\nls",
		"ls | tee",
		"tee",
		"ls -l | grep x",
		"systemctl status nginx",
		"systemctl is-active x",
		"docker ps",
		"docker run --rm img",
		"find . -name x",
		"rsync -a a/ b/",
		"echo committee",
		"kill -0 123",
		"kill 123",
	} {
		if n := names(code); len(n) != 0 {
			t.Errorf("%q is read as %v", code, n)
		}
	}
	// A comment behind code stays a finding: a # can be part of a string.
	if n := names("echo a # rm x"); !slices.Contains(n, "rm") {
		t.Errorf("trailing comment: %v", n)
	}
}

// Every default has a plain name, an expression that compiles, and none is
// listed twice; the table is the only place that names them.
func TestDefaultSafePatternsAreNamed(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range DefaultSafePatterns {
		if p.Name == "" || p.What == "" || strings.HasPrefix(p.Name, "pattern") {
			t.Errorf("%q has no plain name: %+v", p.Expr, p)
		}
		if _, err := regexp.Compile(p.Expr); err != nil {
			t.Errorf("%q: %v", p.Expr, err)
		}
		if seen[p.Expr] {
			t.Errorf("%q is listed twice", p.Expr)
		}
		seen[p.Expr] = true
		if n, w := patternName(p.Expr); n != p.Name || w != p.What {
			t.Errorf("patternName(%q) = %q, %q", p.Expr, n, w)
		}
	}
	if got := DefaultPatternExprs(); len(got) != len(DefaultSafePatterns) || got[0] != DefaultSafePatterns[0].Expr {
		t.Errorf("DefaultPatternExprs: %v", got)
	}
}

// A long expression of the operator does not fill the risk line; the text of
// the warning keeps it whole.
func TestLongPatternIsShortInTheHeadline(t *testing.T) {
	expr := `curl\s+.*--upload-file\s+\S+\s+https://example\.com/backup`
	w := fmt.Sprintf(warnContains, "part x", patternNameFor(expr), "matches a ui.safe_patterns entry")
	d := DescribeWarnings([]string{w})
	if n := len([]rune(d.Items[0].Kind)); n > maxKindRunes || !strings.HasSuffix(d.Items[0].Kind, "…") {
		t.Errorf("kind %q (%d runes)", d.Items[0].Kind, n)
	}
	if !strings.Contains(d.Items[0].Text, strconv.Quote(expr)) {
		t.Errorf("the text lost the expression: %q", d.Items[0].Text)
	}
	if d.Headline != "1 warning: "+d.Items[0].Kind {
		t.Errorf("headline %q", d.Headline)
	}
	if k := DescribeWarnings([]string{fmt.Sprintf(warnContains, "part x", `pattern "foo(bar)"`, "x")}).Items[0].Kind; k != `pattern "foo(bar)"` {
		t.Errorf("a short one is kept: %q", k)
	}
}

func patternNameFor(expr string) string {
	n, _ := patternName(expr)
	return n
}

// Two default patterns with the same name (the two redirect patterns) give
// one warning, not two.
func TestSamePatternNameWarnsOnce(t *testing.T) {
	a := loadExample(t)
	o := opts()
	o.SafePatterns = nil
	for _, p := range DefaultSafePatterns {
		o.SafePatterns = append(o.SafePatterns, regexp.MustCompile(p.Expr))
	}
	a.Parts[0].Code += "\necho a > rel.txt\necho b > /etc/abs.txt\n"
	res, err := Validate(a, o)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, w := range res.Warnings {
		if strings.Contains(w, "redirect >") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d warnings for the redirect: %q", n, res.Warnings)
	}
}

// The text of a shellcheck finding is made in the lint package, the prefix
// is read back by DescribeWarnings: this runs the real linter (with a
// shellcheck that finds one thing) through the real validator, so a change
// of the prefix on one side shows up here.
func TestShellcheckFindingsAreDescribed(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\ncat >/dev/null\necho '-:3:5: note: Double quote to prevent globbing and word splitting. [SC2086]'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "shellcheck"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is needed for the syntax check")
	}
	a := loadExample(t)
	o := opts()
	o.Linter = lint.Local{UseShellcheck: true}
	res, err := Validate(a, o)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, w := range res.Warnings {
		if !strings.Contains(w, "shellcheck: ") {
			continue
		}
		found = true
		it := DescribeWarnings([]string{w}).Items[0]
		if it.Kind != kindShell || it.Part == "" || !strings.Contains(it.Text, "SC2086") {
			t.Errorf("%q was read as %+v", w, it)
		}
	}
	if !found {
		t.Fatalf("the validator gave no shellcheck warning: %q", res.Warnings)
	}
}

// Every warning the validator can make, made by the validator, is read by
// DescribeWarnings as something other than a bare note.
func TestEveryValidatorWarningIsDescribed(t *testing.T) {
	a := loadExample(t)
	for i := range a.Parts {
		a.Parts[i].Code += "\nrm /tmp/x\ncat /protected/file\n" + strings.Repeat("# long\n", 20)
	}
	a.Params = append(a.Params, Param{Name: "optional_one", Type: "string"})
	a.Parts[0].Code += "\necho \"$optional_one\"\n"
	res, err := Validate(a, opts())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("no warnings to read")
	}
	kinds := map[string]bool{}
	for _, w := range res.Warnings {
		it := DescribeWarnings([]string{w}).Items[0]
		kinds[it.Kind] = true
		if it.Kind == kindOther {
			t.Errorf("the validator wrote %q and DescribeWarnings does not know it", w)
		}
	}
	for _, want := range []string{`pattern "\\brm\\b"`, kindPath, kindSize} {
		if !kinds[want] {
			t.Errorf("no %q among %v (warnings %q)", want, kinds, res.Warnings)
		}
	}
}

// The comment lines are left out in Validate itself (not only in the helper of
// the table test above): a pattern in a full-line comment is no warning, but
// a # line that is the middle of a quoted string, or that starts with a
// character that is no blank, still runs.
func TestCommentLinesInValidate(t *testing.T) {
	o := opts()
	o.SafePatterns = nil
	for _, p := range DefaultSafePatterns {
		o.SafePatterns = append(o.SafePatterns, regexp.MustCompile(p.Expr))
	}
	warns := func(code string) []string {
		a := loadExample(t)
		a.Parts[0].Code += "\n" + code + "\n"
		res, err := Validate(a, o)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, w := range res.Warnings {
			if strings.Contains(w, "rm") || strings.Contains(w, "redirect") {
				out = append(out, w)
			}
		}
		return out
	}
	base := warns("") // the example has findings of its own
	for _, code := range []string{"# rm -rf old\n  # echo x > file", "\t#rm x"} {
		if w := warns(code); !slices.Equal(w, base) {
			t.Errorf("%q: a comment line was found: %q (without it %q)", code, w, base)
		}
	}
	for _, code := range []string{
		"echo 'foo\n# bar'; rm victim",
		"echo \"foo\n# bar\"; rm victim",
		"echo\u00a0#; rm victim2",
		"echo foo\\\n# c; rm victim",
		"echo \"a\n# $(rm victim)\nb\"",
		"echo \"a\n# `rm victim`\nb\"",
		"\u00a0# x\nrm victim3",
	} {
		if w := warns(code); !strings.Contains(strings.Join(w, ""), "contains rm (") {
			t.Errorf("%q: not found: %q", code, w)
		}
	}
}

// A shebang that contradicts the language and an open here-document come from
// the linter as warnings and are described in plain words, with their own word
// in the risk line.
func TestShebangAndHeredocAreDescribed(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is needed for the syntax check")
	}
	a := loadExample(t)
	part := &a.Parts[0]
	part.Language = "bash"
	part.Code = "#!/usr/bin/env perl: code contains rm (x)\necho hi\ncat <<EOF\necho never runs\n"
	res, err := Validate(a, opts())
	if err != nil {
		t.Fatalf("a warning must not block: %v", err)
	}
	got := map[string]WarningItem{}
	for _, it := range DescribeWarnings(res.Warnings).Items {
		got[it.Kind] = it
	}
	label := fmt.Sprintf("part 1 (%s): code", part.ID)
	if it := got[kindShebang]; it.Part != label || !strings.Contains(it.Text, `names "perl:", but the language of this part is bash. The language decides`) {
		t.Errorf("shebang: %+v", it)
	}
	if it := got[kindHeredoc]; it.Part != label || !strings.Contains(it.Text, "starts in line 3 has no end line \u201cEOF\u201d") {
		t.Errorf("here-document: %+v", it)
	}
	if h := DescribeWarnings(res.Warnings).Headline; !strings.Contains(h, "shebang") || !strings.Contains(h, "open here-document") {
		t.Errorf("risk line: %s", h)
	}
	if it := DescribeWarnings([]string{"part 1 (a): code: line 4: warning: something new"}).Items[0]; it.Kind != kindBash || !strings.Contains(it.Text, "line 4: something new") {
		t.Errorf("another warning of bash: %+v", it)
	}

	part.Code = "#!/bin/sh\ncat <<EOF\nhi\nEOF\n"
	if res, err = Validate(a, opts()); err != nil {
		t.Fatal(err)
	}
	for _, it := range DescribeWarnings(res.Warnings).Items {
		if it.Kind == kindShebang || it.Kind == kindHeredoc || it.Kind == kindBash {
			t.Errorf("unexpected: %+v", it)
		}
	}

	// A syntax error still blocks.
	part.Code = "#!/bin/bash\nif true; then\n"
	if _, err := Validate(a, opts()); err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Errorf("syntax error: %v", err)
	}
}
