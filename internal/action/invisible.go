package action

import (
	"fmt"
	"unicode"
)

// IsHiddenControl reports whether r is a character that a person cannot see
// or that changes how the text around it is shown: every format character
// (Unicode category Cf: the bidi controls U+202A to U+202E and U+2066 to
// U+2069, the zero-width characters, the byte order mark, the soft hyphen)
// and every control character (category Cc) except the line break and the
// tab. The web interface writes such a character as <U+XXXX> and the
// validation refuses it, both through this one function, so what is refused
// and what is made visible cannot drift apart.
func IsHiddenControl(r rune) bool {
	if r == '\n' || r == '\t' {
		return false
	}
	return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Cc, r)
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
// character, for the texts that Validate checks (title, and per part title,
// purpose, targets and every script). It is for a definition that was stored
// before the check existed and is read back without Validate; the messages
// are the ones Validate gives.
func HiddenControlProblems(a *Action) []string {
	var out []string
	check := func(label, s string) {
		if err := CheckVisible(label, s); err != nil {
			out = append(out, err.Error())
		}
	}
	check("title", a.Title)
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

// visible records a problem when s has a hidden character; it reports
// whether s is clean.
func (v *validator) visible(label, s string) bool {
	if err := CheckVisible(label, s); err != nil {
		v.bad("%s", err.Error())
		return false
	}
	return true
}
