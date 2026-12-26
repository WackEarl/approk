package action

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

const (
	intRangeMsg    = "must be between -9223372036854775808 and 9223372036854775807"
	intNotationMsg = "too large for this notation; write it as plain digits"
)

func resolveOne(d Param, v any) (string, error) {
	d.Name = "p"
	out, err := ResolveParams([]Param{d}, map[string]any{"p": v})
	return out["p"], err
}

// An int parameter is the integer that was sent, or it is refused: no value
// is rounded on the way to the approver.
func TestIntParamExact(t *testing.T) {
	for _, tc := range []struct {
		digits string
		value  int64
	}{
		{"9007199254740991", 9007199254740991},
		{"9007199254740992", 9007199254740992},
		{"9007199254740993", 9007199254740993},
		{"123456789012345678", 123456789012345678},
		{"-123456789012345678", -123456789012345678},
		{"9223372036854775807", math.MaxInt64},
		{"-9223372036854775808", math.MinInt64},
	} {
		for _, v := range []any{tc.digits, json.Number(tc.digits), int(tc.value), tc.value} {
			if got, err := resolveOne(Param{Type: "int"}, v); err != nil || got != tc.digits {
				t.Errorf("int %T %v = %q, %v; want %s", v, v, got, err, tc.digits)
			}
		}
	}

	for _, tc := range []struct {
		v    any
		want string
	}{
		{"9223372036854775808", intRangeMsg},
		{json.Number("9223372036854775808"), intRangeMsg},
		{uint64(9223372036854775808), intRangeMsg}, // how YAML reads it
		{"-9223372036854775809", intRangeMsg},
		{json.Number("-9223372036854775809"), intRangeMsg},
		{"1e18", intNotationMsg},
		{json.Number("1e18"), intNotationMsg},
		{"9007199254740993.0", intNotationMsg},
		{json.Number("9007199254740993.0"), intNotationMsg},
		{float64(1 << 53), intNotationMsg},
		{-float64(1 << 53), intNotationMsg},
		{"5.5", "must be an integer"},
		{json.Number("5.5"), "must be an integer"},
		{"x", "must be a number"},
		{json.Number("1e400"), "must be a number"},
	} {
		if got, err := resolveOne(Param{Type: "int"}, tc.v); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("int %T %v = %q, %v; want the error %q", tc.v, tc.v, got, err, tc.want)
		}
	}

	for in, want := range map[string]string{"5": "5", "5.0": "5", "1e3": "1000", "+5": "5", "007": "7", "-0": "0", "0x10p0": "16"} {
		if got, err := resolveOne(Param{Type: "int"}, in); err != nil || got != want {
			t.Errorf("int %q = %q, %v; want %s", in, got, err, want)
		}
	}
}

func TestIntParamExactBounds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		min, max *float64
		in       string
		want     string // error, "" when the value is accepted
	}{
		{"above 2^53", nil, new(float64(1 << 53)), "9007199254740993", "greater than"},
		{"at 2^53", nil, new(float64(1 << 53)), "9007199254740992", ""},
		{"below -2^53", new(-float64(1 << 53)), nil, "-9007199254740993", "less than"},
		{"largest int64", nil, new(float64(math.MaxInt64)), "9223372036854775807", ""},
		{"smallest int64", new(float64(math.MinInt64)), nil, "-9223372036854775808", ""},
		{"fraction", nil, new(4.5), "5", "greater than"},
		{"infinite", new(math.Inf(-1)), new(math.Inf(1)), "5", ""},
		{"min NaN", new(math.NaN()), nil, "5", "min is not a number"},
		{"max NaN", nil, new(math.NaN()), "5", "max is not a number"},
	} {
		got, err := resolveOne(Param{Type: "int", Min: tc.min, Max: tc.max}, tc.in)
		switch {
		case tc.want == "" && (err != nil || got != tc.in):
			t.Errorf("%s: %s = %q, %v; want it accepted", tc.name, tc.in, got, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %s = %q, %v; want the error %q", tc.name, tc.in, got, err, tc.want)
		}
	}
}

// The other types take a JSON number that was read as json.Number the way they
// took the float64 before.
func TestIntParamExactLeavesOtherTypes(t *testing.T) {
	for in, want := range map[string]string{
		"5": "5", "5.0": "5", "-0": "-0", "2.5": "2.5", "1e3": "1000", "0.1": "0.1",
		"123456789012345678": "123456789012345680", "9223372036854775808": "9223372036854776000", "1e21": "1000000000000000000000",
	} {
		if got, err := resolveOne(Param{Type: "number"}, json.Number(in)); err != nil || got != want {
			t.Errorf("number %s = %q, %v; want %s", in, got, err, want)
		}
	}
	if got, err := resolveOne(Param{Type: "number"}, json.Number("1e400")); err == nil {
		t.Errorf("number 1e400 = %q, want an error", got)
	}

	values := []string{"5", "1000000", "123456789012345678", "9223372036854775808", "2.5"}
	for in, want := range map[string]string{
		"5": "5", "5.0": "5", "1000000": "1000000", "123456789012345678": "123456789012345678",
		"9223372036854775808": "9223372036854775808", "2.5": "2.5",
	} {
		if got, err := resolveOne(Param{Type: "choice", Values: values}, json.Number(in)); err != nil || got != want {
			t.Errorf("choice %s = %q, %v; want %s", in, got, err, want)
		}
	}
	if got, err := resolveOne(Param{Type: "choice", Values: values}, json.Number("123456789012345679")); err == nil {
		t.Errorf("choice …679 = %q, want an error", got)
	}
	for _, typ := range []string{"string", "bool"} {
		if got, err := resolveOne(Param{Type: typ}, json.Number("1")); err == nil {
			t.Errorf("%s 1 = %q, want an error", typ, got)
		}
	}
}
