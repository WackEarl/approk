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
	kindOther   = "note"
)

// patternNames says in plain words what the default safe_patterns find. A
// pattern of the operator that is not listed here is shown by its expression.
var patternNames = map[string][2]string{
	`\brm\s`:             {"rm", "deletes files"},
	`\bmv\s`:             {"mv", "moves or renames files"},
	`\bdd\s`:             {"dd", "writes raw data"},
	`sed\s+-i`:           {"sed -i", "edits files in place"},
	`docker\s+rm\b`:      {"docker rm", "removes a container"},
	`[^0-9&2]>\s*[^&/ ]`: {"redirect >", "writes to a file and replaces it"},
	`>>`:                 {"append >>", "appends to a file"},
}

// patternName returns the short name and the plain description of a pattern.
func patternName(expr string) (name, what string) {
	if n, ok := patternNames[expr]; ok {
		return n[0], n[1]
	}
	return "pattern " + strconv.Quote(expr), "matches a ui.safe_patterns entry"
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
)

var (
	containsRE  = regexp.MustCompile(`^(.+?): (safe part |code )contains (.+) \(([^()]+)\)(?:, .*)?$`)
	protectedRE = regexp.MustCompile(`^(.+?): mentions protected path (".*")$`)
	longRE      = regexp.MustCompile(`^(.+?): \d+ characters exceeds the soft limit of \d+$`)
	restartRE   = regexp.MustCompile(`^(.+?): this part restarts approk itself`)
	optionalRE  = regexp.MustCompile(`^(.+?): parameter (".*") is optional without a default`)
	shellRE     = regexp.MustCompile(`^(.+?): shellcheck: (.*)$`)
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
	case containsRE.MatchString(w):
		m := containsRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], m[3]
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
	case shellRE.MatchString(w):
		m := shellRE.FindStringSubmatch(w)
		it.Part, it.Kind = m[1], kindShell
		it.Text = "The shell check found a spot that often goes wrong: " + m[2]
	}
	return it
}
