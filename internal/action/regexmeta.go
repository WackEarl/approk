package action

import (
	"fmt"
	"regexp/syntax"
	"strings"
)

// metaChar is a character that a shell treats as syntax: it ends a command,
// starts another one or redirects. A value that can carry one of them into a
// script that runs without a human (approval: none) is not restricted in a
// meaningful way. Space, quotes and brackets are not in the list: they are
// common in legitimate patterns and do not change which command runs.
type metaChar struct {
	r    rune
	what string
}

// metaChars is the list of characters that approval: none refuses. The order
// is the order of the names in the message of approk validate.
var metaChars = []metaChar{
	{'\n', "a newline"}, {'\r', "a carriage return"}, {';', "a semicolon"},
	{'`', "a backtick"}, {'$', "a dollar sign $"}, {'|', "a pipe |"},
	{'&', "an ampersand &"}, {'>', "a greater-than sign >"}, {'<', "a less-than sign <"},
}

// metaSet is a set of metaChars, bit i for metaChars[i].
type metaSet uint16

const (
	allMeta     metaSet = 1<<9 - 1
	newlineMeta metaSet = 1 // metaChars[0]
)

// effectivePattern is the pattern as the validation of a value sees it: a
// pattern that starts with ^ and ends with an unescaped $ is wrapped as
// ^(?:...)$, so that neither an alternation (^foo|bar$) nor an inline flag
// ((?m) makes ^ and $ match at every line) can break out of the anchors: the
// outer ^ and $ stay outside the group and only ever match the start and the
// end of the whole value. Other patterns keep their search semantics (they
// are refused for approval: none anyway).
func effectivePattern(p string) string {
	if !anchoredPattern(p) {
		return p
	}
	return "^(?:" + p + ")$"
}

// patternMeta returns the metacharacters that the pattern can match at all,
// read from the syntax tree of the pattern and not found by trying values:
// every literal, every character class (negated ones are already resolved to
// ranges) and the wildcards (. matches everything but a newline unless (?s)
// is set, which the parser has resolved too). The result is an upper bound:
// a branch that can never match (a class with {0}) still counts, so the
// check errs on the side of refusing. Any value that the pattern accepts
// and that holds a metacharacter has that metacharacter in the set.
func patternMeta(p string) (metaSet, error) {
	// What does not compile as a value check does not count as read: the
	// wrapper could make a broken pattern parse (^a)(b$).
	if _, err := compilePattern(p); err != nil {
		return 0, err
	}
	re, err := syntax.Parse(effectivePattern(p), syntax.Perl)
	if err != nil {
		return 0, err
	}
	return metaOf(re), nil
}

func metaOf(re *syntax.Regexp) metaSet {
	var set metaSet
	switch re.Op {
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			set |= metaIn(r, r)
		}
	case syntax.OpCharClass:
		// Pairs of lo, hi.
		for i := 0; i+1 < len(re.Rune); i += 2 {
			set |= metaIn(re.Rune[i], re.Rune[i+1])
		}
	case syntax.OpAnyChar:
		set = allMeta
	case syntax.OpAnyCharNotNL:
		set = allMeta &^ newlineMeta
	}
	for _, s := range re.Sub {
		set |= metaOf(s)
	}
	return set
}

// metaIn returns the metacharacters in the range lo to hi.
func metaIn(lo, hi rune) metaSet {
	var set metaSet
	for i, m := range metaChars {
		if lo <= m.r && m.r <= hi {
			set |= 1 << i
		}
	}
	return set
}

// describe names the metacharacters in the set for approk validate: up to
// three, then the number of the others.
func (s metaSet) describe() string {
	var names []string
	for i, m := range metaChars {
		if s&(1<<i) != 0 {
			names = append(names, m.what)
		}
	}
	if len(names) > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), len(names)-3)
	}
	return strings.Join(names, ", ")
}
