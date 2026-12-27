package action

import (
	"fmt"
	"maps"
	"slices"
	"unicode"
)

// IsHiddenControl reports whether r is a character that a person cannot see
// or that changes how the text around it is shown:
//
//   - every format character (Unicode category Cf: the bidi controls U+202A to
//     U+202E and U+2066 to U+2069, the zero-width characters, the byte order
//     mark, the soft hyphen),
//   - every control character (category Cc) except the line break and the tab,
//   - every other default ignorable code point, also the unassigned ones
//     (Other_Default_Ignorable_Code_Point: fillers, the combining grapheme
//     joiner and others),
//   - every variation selector except U+FE0E and U+FE0F, which are part of
//     ordinary emoji,
//   - the line and paragraph separators U+2028 and U+2029 and the blank braille
//     pattern U+2800.
//
// The validation refuses such a character. The pages make all of them visible,
// and a few more (IsShownAsCode), so what is refused is always visible.
func IsHiddenControl(r rune) bool {
	switch r {
	case '\n', '\t', 0xFE0E, 0xFE0F:
		return false
	case 0x2028, 0x2029, 0x2800:
		return true
	}
	return unicode.In(r, unicode.Cf, unicode.Cc,
		unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// IsShownAsCode reports whether the pages write r as <U+XXXX>: every character
// that is refused (IsHiddenControl) and, without refusing them, U+FE0E, U+FE0F
// and every space other than U+0020 (category Zs).
func IsShownAsCode(r rune) bool {
	return IsHiddenControl(r) || r == 0xFE0E || r == 0xFE0F || (r != ' ' && unicode.Is(unicode.Zs, r))
}

// HiddenControl returns the first hidden character of s (see
// IsHiddenControl).
func HiddenControl(s string) (r rune, ok bool) {
	for _, r := range s {
		if IsHiddenControl(r) {
			return r, true
		}
	}
	return 0, false
}

// CheckVisible returns an error that names the field and the first hidden
// character of s as U+XXXX (the character itself is not in the message), or
// nil when s has none.
func CheckVisible(label, s string) error {
	if r, ok := HiddenControl(s); ok {
		return fmt.Errorf("%s: contains the invisible character U+%04X (not allowed)", label, r)
	}
	return nil
}

// HiddenControlProblems returns one message per text of a with a hidden
// character, for the texts that Validate checks (title, the values of env, and
// per part title, purpose, targets and every script). It is for a definition
// that was stored before the check existed and is read back without Validate;
// the messages are the ones Validate gives. The order is always the same (env
// by name): a caller compares the messages with the ones it recorded before.
func HiddenControlProblems(a *Action) []string {
	var out []string
	check := func(label, s string) {
		if err := CheckVisible(label, s); err != nil {
			out = append(out, err.Error())
		}
	}
	check("title", a.Title)
	for _, name := range slices.Sorted(maps.Keys(a.Env)) {
		check(envLabel(name), a.Env[name])
	}
	for i, p := range a.Parts {
		label := fmt.Sprintf("part %d (%s)", i+1, p.ID)
		check(label+": title", p.Title)
		check(label+": purpose", p.Purpose)
		check(label+": code", p.Code)
		check(label+": precheck", p.Precheck)
		if p.Test != nil {
			check(label+": test", p.Test.Run)
		}
		for _, st := range []struct {
			name string
			step *Step
		}{{"revert", p.Revert}, {"backup", p.Backup}} {
			if st.step == nil {
				continue
			}
			check(label+": "+st.name, st.step.Run)
			if st.step.Test != nil {
				check(label+": "+st.name+" test", st.step.Test.Run)
			}
		}
		for j, t := range p.Targets {
			check(fmt.Sprintf("%s: target %d", label, j+1), t)
		}
	}
	return out
}

// envLabel names an env value in a message.
func envLabel(name string) string { return fmt.Sprintf("env %q", name) }

// visible records a problem when s has a hidden character; it reports
// whether s is clean.
func (v *validator) visible(label, s string) bool {
	if err := CheckVisible(label, s); err != nil {
		v.bad("%s", err.Error())
		return false
	}
	return true
}
