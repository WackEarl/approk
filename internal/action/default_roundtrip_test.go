package action

import (
	"encoding/json"
	"reflect"
	"testing"
)

// A stored definition is read back with the version it was stored with, and
// with the exact default. Only a default of plain digits from 2^53 on is read
// as an int64; every other number stays the float64 that it always was.
func TestDefaultRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   any
		want any // after the round trip
	}{
		{"large int", 123456789012345678, int64(123456789012345678)},
		{"large negative int", -123456789012345678, int64(-123456789012345678)},
		{"large float64", float64(123456789012345680), int64(123456789012345680)},
		{"2^53", 1 << 53, int64(1 << 53)},
		{"2^53-1", 1<<53 - 1, float64(1<<53 - 1)},
		{"above int64", uint64(9223372036854775808), float64(9223372036854775808)},
		{"exponent", 1e21, 1e21},
		{"int", 5, 5.0},
		{"float64", 1e3, 1e3},
		{"fraction", 2.5, 2.5},
		{"string", "x", "x"},
		{"digits in a string", "123456789012345678", "123456789012345678"},
		{"bool", true, true},
		{"none", nil, nil},
	} {
		a := Action{ID: "x", Params: []Param{{Name: "p", Type: "int", Description: "d", Min: new(1.0), Default: tc.in}}}
		b, err := json.Marshal(&a)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var back Action
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := back.Params[0].Default; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: default %T(%v) is read back as %T(%v), want %T(%v)", tc.name, tc.in, tc.in, got, got, tc.want, tc.want)
		}
		// Above int64 the default is refused for an int and rounded for a
		// number, and the version was never stable; that has not changed.
		if v, got := Version(&a), Version(&back); got != v && tc.name != "above int64" {
			t.Errorf("%s: version %s after the round trip, want %s", tc.name, got, v)
		}
		back.Params[0].Default = tc.in
		if !reflect.DeepEqual(back, a) {
			t.Errorf("%s: %+v is read back as %+v", tc.name, a, back)
		}
	}
}
