package action

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Warning kinds. They are the short words of the risk line at the top of an
// approval, so they are phrased for a person and not for a linter.
const (
	kindCommand = "command"
	kindPath    = "protected path"
	kindShell   = "shell check"
	kindSize    = "long script"
	kindRestart = "restarts approk"
	kindParam   = "parameter"
	kindBinary  = "binary file"
	kindDryRun  = "dry run"
	kindShebang = "shebang"
	kindHeredoc = "open here-document"
	kindBash    = "bash warning"
	kindOther   = "note"
)

// SafePattern is an entry of ui.safe_patterns with the words for the risk
// line: Name is the short word, What says in plain words what it finds.
type SafePattern struct {
	Expr, Name, What string
}

// notDevNull matches what follows a "/" that is not "dev/null".
const notDevNull = `(?:[^d]|d(?:[^e]|$)|de(?:[^v]|$)|dev(?:[^/]|$)|dev/(?:$|[^n]|n(?:[^u]|$)|nu(?:[^l]|$)|nul(?:[^l]|$)|null[\w.\-/]))`

// DefaultSafePatterns are the patterns of ui.safe_patterns when the
// configuration has none. A pattern is a hint and not a parser: it can name
// something that is only text (a quoted "a -> b", a heredoc) and can miss
// what a shell builds at run time, so no warning does not mean harmless.
// Full-line comments are left out before the patterns are applied.
//
// The redirect patterns find a write to a file (> file, 2> file, &> file,
// >| file, >&file) and exempt >&N and >&- (only when a blank, ; & | ) or the
// end follows: >&2x writes the file 2x). A carriage return or a form feed is
// no blank for bash (RE2's \s has them), so >&2<CR> writes the file "2\r" and
// the patterns name the blanks (space, tab, newline) themselves. /dev/null is
// exempt too. The target below / is a second pattern because RE2 has no
// look-ahead: it matches everything except /dev/null. An arrow "->" is found
// like any >: echo x ->file writes file in bash, and the pattern cannot tell it
// from the text of echo "a -> b", so the text is a false alarm. A hint that is
// too loud costs a look, one that is silent costs the warning.
var DefaultSafePatterns = []SafePattern{
	{`(?:^|[^\w-])rm\s`, "rm", "deletes files"},
	{`\bmv\s`, "mv", "moves or renames files"},
	{`\bdd\s`, "dd", "writes raw data"},
	{`\bsed\b[^|;&\n]*\s(?:-[a-zA-Z]*i|--in-place)`, "sed -i", "edits files in place"},
	{`docker\s+(?:\w+\s+)?(?:rm|rmi|prune)\b`, "docker rm", "removes containers, images or volumes"},
	{`(?m)(?:^|[^>])>(?:[ \t]*[^&/> \t\n]|&[ \t]*(?:[^\d\- \t\n/]|\d+[^\d \t\n;&|)]|-[^ \t\n;&|)]))`, "redirect >", "writes to a file and replaces it"},
	{`(?m)(?:^|[^>])>&?[ \t]*/` + notDevNull, "redirect >", "writes to a file and replaces it"},
	{`>>`, "append >>", "appends to a file"},
	{`\btee\s+[^|;&\s]`, "tee", "writes to a file"},
	{`\b(?:shred|truncate)\s`, "shred/truncate", "destroys or cuts file content"},
	{`\bfind\s[^|;&\n]*-delete\b`, "find -delete", "deletes files"},
	{`\brsync\s[^|;&\n]*--(?:delete|remove-source-files)`, "rsync --delete", "deletes files at the target or the source"},
	{`\bch(?:mod|own|grp)\s`, "chmod/chown", "changes permissions or owners"},
	{`\bsystemctl\s+(?:--\S+\s+)*(?:start|stop|restart|reload|kill|enable|disable|mask|unmask)\b`, "systemctl", "starts, stops or changes a service"},
	{`\bmkfs\b`, "mkfs", "creates a file system and destroys the data on it"},
	{`\bkill(?:all)?\s+-(?:9|KILL|SIGKILL)\b`, "kill -9", "kills a process without letting it clean up"},
}

// DefaultPatternExprs are the expressions of DefaultSafePatterns.
func DefaultPatternExprs() []string {
	out := make([]string, len(DefaultSafePatterns))
	for i, p := range DefaultSafePatterns {
		out[i] = p.Expr
	}
	return out
}

// patternName returns the short name and the plain description of a pattern.
// A pattern of the operator that is not a default is shown by its expression.
func patternName(expr string) (name, what string) {
	for _, p := range DefaultSafePatterns {
		if p.Expr == expr {
			return p.Name, p.What
		}
	}
	return "pattern " + strconv.Quote(expr), "matches a ui.safe_patterns entry"
}

// maxKindRunes is the longest word a warning kind can be in the risk line;
// the full name stays in the text of the warning.
const maxKindRunes = 24

// shortKind keeps the risk line short when an operator's own pattern is a
// long expression.
func shortKind(name string) string {
	r := []rune(name)
	if len(r) <= maxKindRunes {
		return name
	}
	return string(r[:maxKindRunes-1]) + "\u2026"
}

// Messages of the validator. DescribeWarnings reads them back, so both sides
// use these formats.
const (
	warnSafeContains = "%s: safe part contains %s (%s), but a safe part must change nothing"
	warnContains     = "%s: code contains %s (%s)"
	warnProtected    = "%s: mentions protected path %q"
	warnLong         = "%s: %d characters exceeds the soft limit of %d"
	warnRestarts     = "%s: this part restarts approk itself; the run continues after the restart with the test of this part"
	warnOptional     = "%s: parameter %q is optional without a default, but the code needs a value"
	warnBinary       = "%s: binary content, the bytes that are not text are shown as <0x...>"
	warnUnshown      = "parameter %q: secret with a default, the value is not shown"
	warnDryRunCode   = "%s: dry_run: true, but the code never reads APPROK_DRY_RUN; a dry run would run it for real"
)

// WarnNoDryRun is the warning of a run whose request asked for a dry run
// although no part of the action takes part in one.
const WarnNoDryRun = "dry run requested, but no part of this action has dry_run: true: no dry run was run"

var (
	containsRE  = regexp.MustCompile(`^(.+?): (safe part |code )contains (.+) \(([^()]+)\)(?:, .*)?$`)
	protectedRE = regexp.MustCompile(`^(.+?): mentions protected path (".*")$`)
	longRE      = regexp.MustCompile(`^(.+?): \d+ characters exceeds the soft limit of \d+$`)
	restartRE   = regexp.MustCompile(`^(.+?): this part restarts approk itself`)
	optionalRE  = regexp.MustCompile(`^(.+?): parameter (".*") is optional without a default`)
	binaryRE    = regexp.MustCompile(`^(file .+?): binary content, `)
	secretRE    = regexp.MustCompile(`^parameter (".*"): secret with a default, `)
	dryRunRE    = regexp.MustCompile(`^(.+?): dry_run: true, but the code never reads APPROK_DRY_RUN`)
	// The next three are written by internal/lint. They quote the script, so
	// the label is matched exactly and they are tried first.
	shebangRE = regexp.MustCompile(`^([^:]+: [^:]+): shebang: the first line (".*") names (".*"), but the language is (\w+); `)
	heredocRE = regexp.MustCompile("^([^:]+: [^:]+): line \\d+: warning: here-document at line (\\d+) delimited by end-of-file \\(wanted `(.+)'\\)$")
	bashRE    = regexp.MustCompile(`^([^:]+: [^:]+): line (\d+): warning: (.+)$`)
	shellRE   = regexp.MustCompile(`^(.+?): shellcheck: (.*)$`)
)

// WarningItem is one warning in plain language.
type WarningItem struct {
	// Kind is the short word for the risk line, for example "rm".
	Kind string `json:"kind"`
	// Part names where it was found ("part cleanup"), or is empty.
	Part string `json:"part,omitempty"`
	// Text says what it means for the person who approves.
	Text string `json:"text"`
	// Raw is the warning as the validator wrote it.
	Raw string `json:"raw"`
}

// WarningDigest condenses the warnings of a run into one line plus details.
type WarningDigest struct {
	// Headline is the risk line, for example "2 warnings: rm, protected path".
	Headline string        `json:"headline"`
	Items    []WarningItem `json:"items"`
}

// DescribeWarnings turns the warnings of a run into a digest. It reads every
// warning, also those of runs that were created before the digest existed;
// what it does not know is shown as a note with its own text.
func DescribeWarnings(ws []string) WarningDigest {
	var d WarningDigest
	var kinds []string
	for _, w := range ws {
		it := describeWarning(w)
		d.Items = append(d.Items, it)
		dup := false
		for _, k := range kinds {
			dup = dup || k == it.Kind
		}
		if !dup {
			kinds = append(kinds, it.Kind)
		}
	}
	switch len(ws) {
	case 0:
	case 1:
		d.Headline = "1 warning: " + kinds[0]
	default:
		d.Headline = fmt.Sprintf("%d warnings: %s", len(ws), strings.Join(kinds, ", "))
	}
	return d
}

func describeWarning(w string) WarningItem {
	it := WarningItem{Kind: kindOther, Text: w, Raw: w}
	switch {
	case shebangRE.MatchString(w):
		m := shebangRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], kindShebang
		it.Text = fmt.Sprintf("The first line %s names %s, but the language of this part is %s. The language decides: approk runs the script with %s and ignores the first line.", m[2], m[3], m[4], m[4])
	case heredocRE.MatchString(w):
		m := heredocRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], kindHeredoc
		it.Text = fmt.Sprintf("The here-document that starts in line %s has no end line \u201c%s\u201d. Everything after it is text and does not run.", m[2], m[3])
	case bashRE.MatchString(w):
		m := bashRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], kindBash
		it.Text = fmt.Sprintf("bash can read the script, but warns about line %s: %s", m[2], m[3])
	case containsRE.MatchString(w):
		m := containsRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], shortKind(m[3])
		if m[2] == "safe part " {
			it.Text = fmt.Sprintf("This part is marked safe but %s (%s). A safe part must change nothing.", m[4], m[3])
		} else {
			it.Text = fmt.Sprintf("The code %s (%s).", m[4], m[3])
		}
	case protectedRE.MatchString(w):
		m := protectedRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], kindPath
		it.Text = "The code mentions the protected path " + m[2] + "."
	case longRE.MatchString(w):
		it.Part, it.Kind = longRE.FindStringSubmatch(w)[1], kindSize
		it.Text = "The script is long. Read it fully before you approve."
	case restartRE.MatchString(w):
		it.Part, it.Kind = restartRE.FindStringSubmatch(w)[1], kindRestart
		it.Text = "This part restarts approk. The run goes on after the restart; only its test decides whether it worked."
	case optionalRE.MatchString(w):
		m := optionalRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], kindParam
		it.Text = "The parameter " + m[2] + " may stay empty, but the code needs a value."
	case binaryRE.MatchString(w):
		it.Part, it.Kind = binaryRE.FindStringSubmatch(w)[1], kindBinary
		it.Text = "This file is not plain text. The page shows all of it, with the bytes that are not text as <0x...>."
	case secretRE.MatchString(w):
		it.Kind = kindParam
		it.Text = "The secret parameter " + secretRE.FindStringSubmatch(w)[1] + " has a default. It is used when a request gives no value, and it is not shown."
	case dryRunRE.MatchString(w):
		it.Part, it.Kind = dryRunRE.FindStringSubmatch(w)[1], kindDryRun
		it.Text = "This part takes part in a dry run, but its code never reads APPROK_DRY_RUN. A dry run would make the real change."
	case w == WarnNoDryRun:
		it.Kind = kindDryRun
		it.Text = "The request asked for a dry run, but no part of this action has dry_run: true. No dry run was run, so there is no plan."
	case shellRE.MatchString(w):
		m := shellRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], kindShell
		it.Text = "The shell check found a spot that often goes wrong: " + m[2]
	}
	return it
}
