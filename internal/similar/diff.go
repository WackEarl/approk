package similar

import (
	"slices"
	"strconv"
)

// Diff operations of a Line.
const (
	OpSame   = " " // present in both
	OpAdded  = "+" // only in the new text
	OpRemove = "-" // only in the old text
	OpSkip   = "~" // unchanged lines left out; Text says how many
)

// Line is one line of a diff.
type Line struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

// maxDiffCells bounds the work of a diff: lines that both texts share at the
// start and at the end are cut off first, and the rest must have at most
// this many pairs of lines.
const maxDiffCells = 4_000_000

// Diff compares two texts line by line (longest common subsequence). Runs of
// unchanged lines longer than 2*context are folded into one OpSkip line.
// same is true when the texts are equal; ok is false when they differ in
// too many lines to compare, in which case no lines are returned.
func Diff(oldLines, newLines []string, context int) (out []Line, same, ok bool) {
	pre := 0
	for pre < len(oldLines) && pre < len(newLines) && oldLines[pre] == newLines[pre] {
		pre++
	}
	suf := 0
	for suf < len(oldLines)-pre && suf < len(newLines)-pre && oldLines[len(oldLines)-1-suf] == newLines[len(newLines)-1-suf] {
		suf++
	}
	midOld, midNew := oldLines[pre:len(oldLines)-suf], newLines[pre:len(newLines)-suf]
	if len(midOld) == 0 && len(midNew) == 0 {
		return nil, true, true
	}
	if (len(midOld)+1)*(len(midNew)+1) > maxDiffCells {
		return nil, false, false
	}
	ops := lcs(midOld, midNew)
	all := make([]Line, 0, pre+len(ops)+suf)
	for _, l := range oldLines[:pre] {
		all = append(all, Line{OpSame, l})
	}
	all = append(all, ops...)
	for _, l := range oldLines[len(oldLines)-suf:] {
		all = append(all, Line{OpSame, l})
	}
	return fold(all, context), false, true
}

// lcs returns the lines of a diff of a and b without any unchanged line at
// the start or the end.
func lcs(a, b []string) []Line {
	w := len(b) + 1
	t := make([]int32, (len(a)+1)*w)
	for i := range slices.Backward(a) {
		for j := range slices.Backward(b) {
			if a[i] == b[j] {
				t[i*w+j] = t[(i+1)*w+j+1] + 1
			} else {
				t[i*w+j] = max(t[(i+1)*w+j], t[i*w+j+1])
			}
		}
	}
	var out []Line
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			out = append(out, Line{OpSame, a[i]})
			i++
			j++
		case t[(i+1)*w+j] >= t[i*w+j+1]:
			out = append(out, Line{OpRemove, a[i]})
			i++
		default:
			out = append(out, Line{OpAdded, b[j]})
			j++
		}
	}
	for ; i < len(a); i++ {
		out = append(out, Line{OpRemove, a[i]})
	}
	for ; j < len(b); j++ {
		out = append(out, Line{OpAdded, b[j]})
	}
	return out
}

// fold keeps context unchanged lines around every change and replaces the
// longer runs of unchanged lines between them by one OpSkip line.
func fold(all []Line, context int) []Line {
	keep := make([]bool, len(all))
	for i, l := range all {
		if l.Op == OpSame {
			continue
		}
		for k := max(0, i-context); k <= min(len(all)-1, i+context); k++ {
			keep[k] = true
		}
	}
	var out []Line
	skipped := 0
	flush := func() {
		if skipped > 0 {
			text := strconv.Itoa(skipped) + " unchanged lines"
			if skipped == 1 {
				text = "1 unchanged line"
			}
			out = append(out, Line{OpSkip, text})
			skipped = 0
		}
	}
	for i, l := range all {
		if keep[i] {
			flush()
			out = append(out, l)
		} else {
			skipped++
		}
	}
	flush()
	return out
}

// Reasons why a diff is left out (DiffSummary.Reason).
const (
	OmitLines = "lines" // more lines than the limit
	OmitBytes = "bytes" // more bytes than the limit
	OmitCells = "cells" // too many differing lines to compute (maxDiffCells)
)

// Measure returns the size of a finished diff, as it is shown: the number of
// lines (the OpSkip lines count) and their bytes. A line is len(Text) bytes
// (UTF-8 bytes, not characters) plus 3 for the operation, the space after it
// and the end of the line.
func Measure(lines []Line) (n, bytes int) {
	for _, l := range lines {
		bytes += len(l.Text) + 3
	}
	return len(lines), bytes
}

// Exceeds reports whether a finished diff is too large to show: it returns
// OmitLines or OmitBytes when the diff has more than maxLines lines or more
// than maxBytes bytes (see Measure), else "". A diff of exactly the limit is
// not too large. The lines limit is checked first.
func Exceeds(lines []Line, maxLines, maxBytes int) string {
	n, b := Measure(lines)
	switch {
	case n > maxLines:
		return OmitLines
	case b > maxBytes:
		return OmitBytes
	}
	return ""
}

// Changes counts the added and the removed lines of a diff.
func Changes(lines []Line) (added, removed int) {
	for _, l := range lines {
		switch l.Op {
		case OpAdded:
			added++
		case OpRemove:
			removed++
		}
	}
	return added, removed
}

// TextBytes is the size of a text of lines in bytes, one byte per line end
// included. It is what DiffSummary reports for the compared texts.
func TextBytes(lines []string) int {
	n := 0
	for _, l := range lines {
		n += len(l) + 1
	}
	return n
}
