package action

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// invisibleBase is a valid action with every field that a person reads on the
// approval page: two parts, one reversible (revert and its test) and one
// irreversible (precheck, backup and its test), each with a purpose and
// targets.
func invisibleBase() *Action {
	test := func() *Script {
		return &Script{Run: "true", Retries: 1, Interval: Duration(time.Second), Timeout: Duration(time.Second)}
	}
	return &Action{
		ID: "inv", Title: "Invisible", Kind: KindFixed,
		Parts: []Part{
			{ID: "a", Title: "Part A", Purpose: "Changes a.", Category: Reversible, Executor: "local", Language: "bash",
				Code: "echo a", Test: test(), Targets: []string{"svc:a"},
				Revert: &Step{Run: "echo undo", Test: test()}},
			{ID: "b", Title: "Part B", Purpose: "Changes b.", Category: Irreversible, Executor: "local", Language: "bash",
				Code: "echo b", Precheck: "true", Test: test(), Targets: []string{"svc:b"},
				Backup: &Step{Run: "echo save", Test: test()}},
		},
	}
}

// invisibleFields sets one text of the action that a person reads.
var invisibleFields = []struct {
	name string
	set  func(a *Action, s string)
	// at is what the message names: the field with the part it belongs to.
	at string
}{
	{"action title", func(a *Action, s string) { a.Title = s }, "title: "},
	{"env value", func(a *Action, s string) { a.Env = map[string]string{"MODE": s} }, `env "MODE": `},
	{"part title", func(a *Action, s string) { a.Parts[0].Title = s }, "part 1 (a): title: "},
	{"purpose", func(a *Action, s string) { a.Parts[0].Purpose = s }, "part 1 (a): purpose: "},
	{"target", func(a *Action, s string) { a.Parts[0].Targets = []string{"svc:ok", s} }, "part 1 (a): target 2: "},
	{"code", func(a *Action, s string) { a.Parts[0].Code = s }, "part 1 (a): code: "},
	{"precheck", func(a *Action, s string) { a.Parts[1].Precheck = s }, "part 2 (b): precheck: "},
	{"test", func(a *Action, s string) { a.Parts[0].Test.Run = s }, "part 1 (a): test: "},
	{"revert", func(a *Action, s string) { a.Parts[0].Revert.Run = s }, "part 1 (a): revert: "},
	{"revert test", func(a *Action, s string) { a.Parts[0].Revert.Test.Run = s }, "part 1 (a): revert test: "},
	{"backup", func(a *Action, s string) { a.Parts[1].Backup.Run = s }, "part 2 (b): backup: "},
	{"backup test", func(a *Action, s string) { a.Parts[1].Backup.Test.Run = s }, "part 2 (b): backup test: "},
}

// invisibleChars are the characters that hide or reorder text: bidi
// overrides and isolates, zero-width space, the byte order mark, a bell, a
// next-line control, the carriage return and one of each further group.
var invisibleChars = []rune{0x202E, 0x2066, 0x200B, 0xFEFF, 0x0007, 0x0085, 0x000D,
	0x034F, 0x3164, 0x180B, 0xFE00, 0xE0100, 0x2028, 0x2029, 0x2800, 0xE0080}

func TestInvisibleBaseIsValid(t *testing.T) {
	if _, err := Validate(invisibleBase(), opts()); err != nil {
		t.Fatalf("the base action of the invisible tests is not valid: %v", err)
	}
}

// Every text that the approver reads is refused when it has a character that
// is not visible; the message names the field and the character as U+XXXX
// and does not carry the character itself.
func TestInvisibleCharactersAreRejected(t *testing.T) {
	for _, f := range invisibleFields {
		for _, ch := range invisibleChars {
			t.Run(fmt.Sprintf("%s/U+%04X", f.name, ch), func(t *testing.T) {
				a := invisibleBase()
				f.set(a, "ok"+string(ch)+"ok")
				_, err := Validate(a, opts())
				if err == nil {
					t.Fatal("accepted")
				}
				want := fmt.Sprintf("%scontains the invisible character U+%04X (not allowed)", f.at, ch)
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
				if strings.ContainsRune(err.Error(), ch) {
					t.Errorf("the error carries the character itself: %q", err)
				}
			})
		}
	}
}

// A line break and a tab are text, not a trap.
func TestInvisibleLineBreakAndTabStayAllowed(t *testing.T) {
	for _, f := range invisibleFields {
		t.Run(f.name, func(t *testing.T) {
			a := invisibleBase()
			f.set(a, "ok\n\tok")
			_, err := Validate(a, opts())
			if ve, ok := errors.AsType[*ValidationError](err); ok {
				for _, p := range ve.Problems {
					if strings.Contains(p, "invisible character") {
						t.Errorf("%q refused: %s", f.name, p)
					}
				}
			}
		})
	}
}

// Files may hold any bytes: they are not refused, the pages make them visible.
func TestInvisibleFilesStayUntouched(t *testing.T) {
	a := invisibleBase()
	a.Files = []File{{Name: "data.bin", Content: "a\u202eb\x00c"}}
	if _, err := Validate(a, opts()); err != nil {
		t.Fatalf("a file with control characters is refused: %v", err)
	}
}

func TestInvisibleCheckVisible(t *testing.T) {
	if err := CheckVisible("reason", "plain\ntext\t"); err != nil {
		t.Fatal(err)
	}
	err := CheckVisible("reason", "a\u200bb")
	if err == nil || err.Error() != "reason: contains the invisible character U+200B (not allowed)" {
		t.Fatalf("got %v", err)
	}
	if r, ok := HiddenControl("x\u2066y\u202e"); !ok || r != 0x2066 {
		t.Fatalf("first hidden character: %U %v", r, ok)
	}
	// Printable text, other spaces and emoji are not refused.
	for _, s := range []string{"Zürich", "日本語", "emoji 🙂", "a\u00a0b", "\u2764\ufe0f", "\u2764\ufe0e"} {
		if _, ok := HiddenControl(s); ok {
			t.Errorf("%q is refused", s)
		}
	}
}

// HiddenControlProblems (a stored version read back without Validate) names
// the same fields in the same words as Validate, and nothing for a clean
// action.
func TestInvisibleHiddenControlProblemsMatchValidate(t *testing.T) {
	if got := HiddenControlProblems(invisibleBase()); len(got) != 0 {
		t.Fatalf("clean action: %v", got)
	}
	for _, f := range invisibleFields {
		for _, ch := range invisibleChars {
			t.Run(fmt.Sprintf("%s/U+%04X", f.name, ch), func(t *testing.T) {
				a := invisibleBase()
				f.set(a, "ok"+string(ch)+"ok")
				want := fmt.Sprintf("%scontains the invisible character U+%04X (not allowed)", f.at, ch)
				got := HiddenControlProblems(a)
				if len(got) != 1 || got[0] != want {
					t.Fatalf("got %q, want [%q]", got, want)
				}
				if _, err := Validate(a, opts()); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("Validate does not say the same: %v", err)
				}
			})
		}
	}
}

type runeRange struct{ lo, hi rune }

// Every range of the rule, with its ends; also unassigned default ignorables.
func TestInvisibleRuleRanges(t *testing.T) {
	for _, rg := range []runeRange{
		{0x034F, 0x034F}, {0x115F, 0x1160}, {0x17B4, 0x17B5}, {0x180B, 0x180F},
		{0x2028, 0x2029}, {0x2065, 0x2065}, {0x2800, 0x2800}, {0x3164, 0x3164},
		{0xFE00, 0xFE0D}, {0xFFA0, 0xFFA0}, {0xFFF0, 0xFFF8}, {0xE0000, 0xE0000},
		{0xE0002, 0xE001F}, {0xE0080, 0xE00FF}, {0xE0100, 0xE01EF}, {0xE01F0, 0xE0FFF},
	} {
		for r := rg.lo; r <= rg.hi; r++ {
			if !IsHiddenControl(r) || !IsShownAsCode(r) {
				t.Fatalf("%U is not refused or not shown", r)
			}
		}
	}
}

func TestInvisibleShownButNotRefused(t *testing.T) {
	for _, r := range []rune{0xFE0E, 0xFE0F, 0x00A0, 0x1680, 0x2000, 0x200A, 0x202F, 0x205F, 0x3000} {
		if IsHiddenControl(r) || !IsShownAsCode(r) {
			t.Errorf("%U: refused %v, shown %v", r, IsHiddenControl(r), IsShownAsCode(r))
		}
	}
	for _, r := range []rune{'\n', '\t', ' ', 'a', 0x00E9, 0x2801} {
		if IsHiddenControl(r) || IsShownAsCode(r) {
			t.Errorf("%U: refused %v, shown %v", r, IsHiddenControl(r), IsShownAsCode(r))
		}
	}
	for _, r := range []rune{0x200C, 0x200D} {
		if !IsHiddenControl(r) {
			t.Errorf("%U is not refused", r)
		}
	}
}
