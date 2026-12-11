package yamlerr

import (
	"errors"
	"io"
	"strings"
	"testing"
)

type inner struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
}

type base struct {
	Shared string `yaml:"shared"`
}

type target struct {
	Server struct {
		Listen string `yaml:"listen"`
		Proxy  []string
	} `yaml:"server"`
	Hosts map[string]inner `yaml:"hosts"`
	List  []inner          `yaml:"list"`
	Ptr   *inner           `yaml:"ptr"`
	base  `yaml:",inline"`
	Skip  string `yaml:"-"`
	Limit int    `yaml:"limit"`
}

func TestDecodeUnknownKey(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want []string // substrings of the message, in order of the lines
	}{
		{"top level typo", "limt: 3\n", []string{`line 1: unknown key "limt" at the top level (did you mean "limit"?)`}},
		{"nested typo", "server:\n  listne: x\n", []string{`line 2: unknown key "listne" in server (did you mean "listen"?)`}},
		{"swapped letters count as one edit", "server:\n  lsiten: x\n", []string{`(did you mean "listen"?)`}},
		{"dash instead of underscore", "server:\n  Listen-: x\n", []string{`(did you mean "listen"?)`}},
		{"under a map key", "hosts:\n  a:\n    hots: x\n", []string{`unknown key "hots" in hosts.a (did you mean "host"?)`}},
		{"under a list item", "list:\n  - host: a\n  - prot: 1\n", []string{`line 3: unknown key "prot" in list.[1] (did you mean "port"?)`}},
		{"under a pointer", "ptr:\n  hots: x\n", []string{`in ptr (did you mean "host"?)`}},
		{"inline field is known", "shared: a\nsharde: b\n", []string{`unknown key "sharde" at the top level (did you mean "shared"?)`}},
		{"exported field without tag uses the lower-case name", "server:\n  proxi: [a]\n", []string{`(did you mean "proxy"?)`}},
		{"ignored field is not suggested", "skip: x\n", []string{`unknown key "skip"`}},
		{"nothing close lists the valid keys", "server:\n  zzzzzzzz: x\n", []string{`(valid keys: listen, proxy)`}},
		{"several problems", "limt: 1\nserver:\n  listne: x\n", []string{`line 1: unknown key "limt"`, `line 3: unknown key "listne"`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got target
			err := Decode([]byte(tc.yaml), &got)
			if err == nil {
				t.Fatalf("Decode(%q) accepted the document", tc.yaml)
			}
			msg := err.Error()
			for _, bad := range []string{"not found in type", "struct {", "yamlerr."} {
				if strings.Contains(msg, bad) {
					t.Errorf("Decode(%q) error leaks Go internals (%q): %s", tc.yaml, bad, msg)
				}
			}
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Errorf("Decode(%q) error = %q, want it to contain %q", tc.yaml, msg, w)
				}
			}
			if _, ok := errors.AsType[*Error](err); !ok {
				t.Errorf("Decode(%q) error is %T, want *Error", tc.yaml, err)
			}
		})
	}
}

func TestDecodeKeepsOtherErrors(t *testing.T) {
	var got target
	err := Decode([]byte("limit: abc\n"), &got)
	if err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("Decode(bad int) error = %v, want one that names line 1", err)
	}
	if err := Decode([]byte("server: [1\n"), &got); err == nil {
		t.Error("Decode(broken yaml) = nil, want an error")
	}
}

func TestDecodeValidAndEmpty(t *testing.T) {
	var got target
	if err := Decode([]byte("limit: 4\nserver:\n  listen: a\n"), &got); err != nil {
		t.Fatalf("Decode(valid) = %v", err)
	}
	if got.Limit != 4 || got.Server.Listen != "a" {
		t.Errorf("Decode(valid) = %+v", got)
	}
	if err := Decode(nil, &got); !errors.Is(err, io.EOF) {
		t.Errorf("Decode(empty) = %v, want io.EOF", err)
	}
}

func TestDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"abc", "abc", 0}, {"abc", "", 3}, {"listen", "lsiten", 1},
		{"data", "dta", 1}, {"kitten", "sitting", 3}, {"ab", "ba", 1},
	} {
		if got := distance(tc.a, tc.b); got != tc.want {
			t.Errorf("distance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
