package action

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// numbersYAML is a valid definition. params is put in as the list of
// parameters in flow style, top holds further top-level keys.
func numbersYAML(params, top string) string {
	return `
id: numbers
title: Numbers
` + top + `
params: [` + params + `]
parts:
  - id: a
    title: Part A
    purpose: Prints a line.
    category: safe
    executor: host-ssh
    language: bash
    code: echo hello
`
}

// validateNoPanic validates the YAML definition and returns its problems. A
// panic is reported as a failure of the test instead of ending it.
func validateNoPanic(t *testing.T, src string) (problems []string) {
	t.Helper()
	a, err := ParseYAML([]byte(src), t.TempDir())
	if err != nil {
		t.Fatalf("ParseYAML: %v\n%s", err, src)
	}
	return problemsOf(t, a)
}

func problemsOf(t *testing.T, a *Action) (problems []string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("Validate panics: %v", r)
			problems = []string{fmt.Sprintf("panic: %v", r)}
		}
	}()
	_, err := Validate(a, opts())
	var ve *ValidationError
	switch {
	case errors.As(err, &ve):
		return ve.Problems
	case err != nil:
		t.Fatalf("Validate = %v, want a ValidationError", err)
	}
	return nil
}

// A value that JSON cannot hold must be a problem of the definition: the
// version is a hash over JSON, and computing it would panic.
func TestNonFiniteParams(t *testing.T) {
	types := []struct{ name, param string }{
		{"string", "name: n, type: string"},
		{"int", "name: n, type: int"},
		{"number", "name: n, type: number"},
		{"bool", "name: n, type: bool"},
		{"choice", "name: n, type: choice, values: [a]"},
	}
	for _, typ := range types {
		for _, bound := range []string{"min", "max"} {
			for _, value := range []string{".nan", ".inf", "-.inf"} {
				t.Run(typ.name+"/"+bound+" "+value, func(t *testing.T) {
					got := validateNoPanic(t, numbersYAML("{"+typ.param+", "+bound+": "+value+"}", ""))
					if want := []string{`parameter "n": ` + bound + " must be a finite number"}; !slices.Equal(got, want) {
						t.Errorf("problems = %q, want %q", got, want)
					}
				})
			}
		}
	}

	const finite, single = "default must be a finite number", "default must be a single value"
	for _, tc := range []struct{ name, param, want string }{
		{"number .nan", "type: number, default: .nan", finite},
		{"number .inf", "type: number, default: .inf", finite},
		{"number -.inf", "type: number, default: -.inf", finite},
		{"int .nan", "type: int, default: .nan", finite},
		{"int .inf", "type: int, default: .inf", finite},
		{"int -.inf", "type: int, default: -.inf", finite},
		{"choice .nan", "type: choice, values: ['NaN'], default: .nan", finite},
		{"choice .inf", "type: choice, values: ['+Inf'], default: .inf", finite},
		{"choice map with a bool key", "type: choice, values: ['map[true:1]'], default: {true: 1}", single},
		{"choice NaN in a map", "type: choice, values: ['map[a:NaN]'], default: {a: .nan}", single},
		{"choice NaN in a list", "type: choice, values: ['[NaN]'], default: [.nan]", single},
		{"choice timestamp", "type: choice, values: ['2001-01-01 00:00:00 +2400 +2400'], default: 2001-01-01T00:00:00+24:00", single},
	} {
		t.Run("default/"+tc.name, func(t *testing.T) {
			got := validateNoPanic(t, numbersYAML("{name: n, "+tc.param+"}", ""))
			if want := []string{`parameter "n": ` + tc.want}; !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		})
	}

	// The bounds are reported once, not a second time by the check of the
	// default against them.
	t.Run("bounds and default", func(t *testing.T) {
		got := validateNoPanic(t, numbersYAML("{name: n, type: int, min: .nan, max: .inf, default: 5}", ""))
		want := []string{`parameter "n": max must be a finite number`, `parameter "n": min must be a finite number`}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})

	for _, until := range []string{"2099-01-01T00:00:00+24:00", "2099-01-01T00:00:00-24:00"} {
		t.Run("approval_until "+until, func(t *testing.T) {
			got := validateNoPanic(t, numbersYAML("", "approval: none\napproval_until: "+until))
			if want := []string{"approval_until: time zone offset must be less than 24 hours"}; !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		})
	}

	for _, tc := range []struct{ name, param, top string }{
		{"bounds of a string", "{name: n, type: string, min: 1, max: 10, default: x}", ""},
		{"bounds of an int", "{name: n, type: int, min: 1, max: 10, default: 5}", ""},
		{"bounds of a number", "{name: n, type: number, min: -0.5, max: 1e300, default: 2.5}", ""},
		{"bounds of a bool", "{name: n, type: bool, min: 1, max: 10, default: true}", ""},
		{"bounds of a choice", "{name: n, type: choice, values: [a], min: 1, max: 10, default: a}", ""},
		{"large int", "{name: n, type: int, default: 9223372036854775807}", ""},
		{"int as text", "{name: n, type: int, default: '5'}", ""},
		{"choice of an int", "{name: n, type: choice, values: ['1'], default: 1}", ""},
		{"choice of a uint64", "{name: n, type: choice, values: ['18446744073709551615'], default: 18446744073709551615}", ""},
		{"choice of a fraction", "{name: n, type: choice, values: ['1.5'], default: 1.5}", ""},
		{"choice of a bool", "{name: n, type: choice, values: ['true'], default: true}", ""},
		{"the text NaN", "{name: n, type: choice, values: ['NaN'], default: 'NaN'}", ""},
		{"approval_until +23:59", "", "approval: none\napproval_until: 2099-01-01T00:00:00+23:59"},
		{"approval_until -23:59", "", "approval: none\napproval_until: 2099-01-01T00:00:00-23:59"},
	} {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if got := validateNoPanic(t, numbersYAML(tc.param, tc.top)); len(got) > 0 {
				t.Errorf("problems = %q, want none", got)
			}
		})
	}

	// YAML has no json.Number, a caller in Go may.
	for _, tc := range []struct {
		value json.Number
		want  []string
	}{
		{"5", nil},
		{"1.5", nil},
		{"NaN", []string{`parameter "n": ` + finite}},
		{"1e999", []string{`parameter "n": ` + finite}},
	} {
		t.Run("json.Number "+tc.value.String(), func(t *testing.T) {
			a, err := ParseYAML([]byte(numbersYAML("{name: n, type: number}", "")), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			a.Params[0].Default = tc.value
			if got := problemsOf(t, a); !slices.Equal(got, tc.want) {
				t.Errorf("problems = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadDirNonFinite(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("LoadDir panics: %v", r)
		}
	}()
	dir := t.TempDir()
	for name, src := range map[string]string{
		"nan.yaml":   numbersYAML("{name: n, type: number, min: .nan}", ""),
		"until.yaml": numbersYAML("", "approval: none\napproval_until: 2099-01-01T00:00:00+24:00"),
		"valid.yaml": numbersYAML("{name: n, type: number, min: 1}", ""),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ls, err := LoadDir(dir, opts())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"nan.yaml":   `parameter "n": min must be a finite number`,
		"until.yaml": "approval_until: time zone offset must be less than 24 hours",
		"valid.yaml": "",
	}
	if len(ls) != len(want) {
		t.Errorf("LoadDir returns %d files, want %d", len(ls), len(want))
	}
	for _, l := range ls {
		switch w := want[l.Path]; {
		case w == "" && (l.Err != nil || l.Action.Version == ""):
			t.Errorf("%s: error %v, version %q, want it loaded", l.Path, l.Err, l.Action.Version)
		case w != "" && (l.Err == nil || !strings.Contains(l.Err.Error(), w)):
			t.Errorf("%s: error %v, want %q", l.Path, l.Err, w)
		}
	}
}
