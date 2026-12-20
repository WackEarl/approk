// Package similar recognises ad-hoc scripts that resemble scripts a person
// approved before. It is a hint for the approver and nothing else: it never
// approves, skips or weakens an approval, and the approval binding (code
// hash and binding hash) does not use it. Two scripts count as similar when
// the SimHash of their normalised lines is close; the exact difference is
// always shown as a line diff.
package similar

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/bits"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/WackEarl/approk/internal/action"
)

// script is one piece of code of an action: where it is and what it is.
type script struct {
	field string // code, precheck, test, revert, revert-test, backup, backup-test
	part  action.Part
	text  string
}

// scripts lists every script of the action in a fixed order: for each part
// its code, precheck, test, revert, revert test, backup and backup test.
func scripts(a *action.Action) []script {
	var out []script
	for _, p := range a.Parts {
		add := func(field, text string) {
			if text != "" {
				out = append(out, script{field: field, part: p, text: text})
			}
		}
		add("code", p.Code)
		add("precheck", p.Precheck)
		if p.Test != nil {
			add("test", p.Test.Run)
		}
		if p.Revert != nil {
			add("revert", p.Revert.Run)
			if p.Revert.Test != nil {
				add("revert-test", p.Revert.Test.Run)
			}
		}
		if p.Backup != nil {
			add("backup", p.Backup.Run)
			if p.Backup.Test != nil {
				add("backup-test", p.Backup.Test.Run)
			}
		}
	}
	return out
}

var (
	longHex = regexp.MustCompile(`\b[0-9a-fA-F]{12,}\b`)
	number  = regexp.MustCompile(`\b[0-9]+(?:\.[0-9]+)*\b`)
)

// NormalizeLine reduces one line of a script to its shape: comments, string
// literals (in single or double quotes), long hexadecimal values, numbers
// and the amount of white space do not count. A line that is nothing but a
// comment becomes empty. Backslash escapes the next character.
func NormalizeLine(line string) string {
	var b strings.Builder
	var quote rune
	escaped := false
	prevSpace := true
loop:
	for _, r := range line {
		switch {
		case escaped:
			escaped = false
			if quote == 0 {
				b.WriteRune(r)
			}
		case r == '\\':
			escaped = true
			if quote == 0 {
				b.WriteRune(r)
			}
		case quote != 0:
			if r == quote {
				quote = 0
				b.WriteString("Q")
			}
		case r == '\'' || r == '"':
			quote = r
		case r == '#' && prevSpace:
			break loop
		default:
			b.WriteRune(r)
		}
		prevSpace = quote == 0 && (r == ' ' || r == '\t')
	}
	if quote != 0 {
		b.WriteString("Q") // a string that goes on in the next line
	}
	s := longHex.ReplaceAllString(b.String(), "H")
	s = number.ReplaceAllString(s, "N")
	return strings.Join(strings.Fields(s), " ")
}

// Features returns what the SimHash counts: the normalised lines of every
// script, each with the kind of script it belongs to, the executor and
// category of every part, and the names of the files that ship with the
// action. Empty lines are left out.
func Features(a *action.Action) []string {
	var out []string
	for _, p := range a.Parts {
		out = append(out, "part|"+p.Executor+"|"+string(p.Category))
	}
	for _, s := range scripts(a) {
		for line := range strings.SplitSeq(s.text, "\n") {
			if n := NormalizeLine(line); n != "" {
				out = append(out, s.field+"|"+n)
			}
		}
	}
	for _, f := range a.Files {
		out = append(out, "file|"+f.Name)
	}
	return out
}

// SimHash is the 64-bit SimHash of the features of an action. Equal
// features give equal hashes; a change in a few lines changes few bits.
// ok is false when there is nothing to hash (an action without code).
func SimHash(a *action.Action) (hash uint64, ok bool) {
	if len(scripts(a)) == 0 {
		return 0, false
	}
	count := map[string]int{}
	for _, f := range Features(a) {
		count[f]++
	}
	var v [64]int
	for f, n := range count {
		sum := sha256.Sum256([]byte(f))
		h := binary.BigEndian.Uint64(sum[:8])
		for i := range v {
			if h>>i&1 == 1 {
				v[i] += n
			} else {
				v[i] -= n
			}
		}
	}
	for i, x := range v {
		if x > 0 {
			hash |= 1 << i
		}
	}
	return hash, true
}

// Hex writes a SimHash as 16 hexadecimal digits, as it is stored.
func Hex(h uint64) string { return fmt.Sprintf("%016x", h) }

// ParseHex reads a SimHash written by Hex.
func ParseHex(s string) (uint64, error) {
	if len(s) != 16 {
		return 0, fmt.Errorf("simhash %q: need 16 hexadecimal digits", s)
	}
	h, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return 0, fmt.Errorf("simhash %q: %w", s, err)
	}
	return h, nil
}

// Distance is the Hamming distance of two SimHashes: the number of bits in
// which they differ (0 to 64).
func Distance(a, b uint64) int { return bits.OnesCount64(a ^ b) }

// Group returns the two keys that candidates must share before their
// SimHash is compared: the sorted executor aliases and the sorted
// languages ("kind of script") of the parts, each joined by a comma.
func Group(a *action.Action) (executors, languages string) {
	var ex, lang []string
	for _, p := range a.Parts {
		ex = append(ex, p.Executor)
		lang = append(lang, p.Language)
	}
	return key(ex), key(lang)
}

// targetList writes the targets of a part for a heading; "-" for none.
func targetList(t []string) string {
	if len(t) == 0 {
		return "-"
	}
	return strings.Join(t, ",")
}

func key(list []string) string {
	slices.Sort(list)
	return strings.Join(slices.Compact(list), ",")
}

// Document is the text a diff compares: a heading for every part with what
// the approver confirms besides the code (executor, category, targets, time
// limit, dry run, restart of approk); for every script a heading with the
// part, the kind of script and the language, then its lines unchanged;
// then the files of the action with a short hash of their content. It
// holds what the code hash of the action covers, except the file content,
// which is represented by its hash, and the settings above. The sandbox
// of an executor is configured per executor, not in the action, and is not
// part of it.
func Document(a *action.Action) []string {
	var out []string
	for _, p := range a.Parts {
		h := fmt.Sprintf("== part %s: executor %s, category %s, targets %s, timeout %s, dry run %t",
			p.ID, p.Executor, p.Category, targetList(p.Targets), p.Timeout, p.DryRunEnabled())
		if p.RestartsApprok {
			h += ", restarts approk"
		}
		out = append(out, h)
	}
	for _, s := range scripts(a) {
		out = append(out, fmt.Sprintf("-- %s %s (%s)", s.part.ID, s.field, s.part.Language))
		out = append(out, strings.Split(strings.TrimSuffix(s.text, "\n"), "\n")...)
	}
	for _, f := range a.Files {
		data, err := action.FileData(f)
		if err != nil {
			out = append(out, fmt.Sprintf("-- file %s (unreadable)", f.Name))
			continue
		}
		sum := sha256.Sum256(data)
		out = append(out, fmt.Sprintf("-- file %s (sha256 %x)", f.Name, sum[:6]))
	}
	return out
}
