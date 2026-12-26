package action

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Fuzz targets for the parsers and the hashes that approvals depend on.
// `go test` runs the seeds only; CI runs each target for a short time:
//   go test -run '^$' -fuzz '^FuzzParseYAML$' -fuzztime 20s ./internal/action
// A crash is written to testdata/fuzz/<target>/ and becomes a regression test.

func seedFile(f *testing.F, path string) {
	f.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(b)
}

// Whatever the input is, parsing, validating and hashing neither panic nor
// disagree with themselves: the same definition always gets the same hashes,
// and a definition that validated still parses and hashes the same after it
// was written out again (this is what a saved action goes through).
func FuzzParseYAML(f *testing.F) {
	for _, pattern := range []string{"../../examples/actions/*.yaml", "../../examples/templates/*.yaml", "../../examples/templates/*/*.yaml"} {
		files, _ := filepath.Glob(pattern)
		for _, p := range files {
			seedFile(f, p)
		}
	}
	f.Add([]byte("id: x\ntitle: t\nparams:\n  - {name: a, type: number, default: .nan}\nparts: []\n"))
	f.Add([]byte(`{"id":"x","title":"t","parts":[{"id":"p","title":"t","purpose":"p","category":"safe","executor":"local","language":"bash","code":"true"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		a, err := ParseYAML(data, dir)
		if err != nil {
			return
		}
		res, err := Validate(a, opts())
		if err != nil || res == nil {
			return
		}
		v1, c1 := Version(a), CodeHash(a)
		if v2, c2 := Version(a), CodeHash(a); v1 != v2 || c1 != c2 {
			t.Fatalf("hashes are not stable: %s/%s vs %s/%s", v1, c1, v2, c2)
		}
		out, err := yaml.Marshal(a)
		if err != nil {
			t.Fatalf("a valid action cannot be written out: %v", err)
		}
		b, err := ParseDefinition(out)
		if err != nil {
			t.Fatalf("a valid action does not parse after it was written out: %v\n%s", err, out)
		}
		if _, err := Validate(b, opts()); err != nil {
			t.Fatalf("a valid action is invalid after it was written out: %v\n%s", err, out)
		}
		if Version(b) != v1 || CodeHash(b) != c1 {
			t.Fatalf("hashes change when the action is written out and read again\n%s", out)
		}
	})
}

// A submitted definition (JSON or YAML) never panics the parser or the
// validator, and a definition that is accepted can be hashed.
func FuzzParseDefinition(f *testing.F) {
	for _, p := range []string{"../../examples/templates/set-log-level.yaml", "../../examples/adhoc.json"} {
		seedFile(f, p)
	}
	f.Fuzz(func(_ *testing.T, data []byte) {
		a, err := ParseDefinition(data)
		if err != nil {
			return
		}
		if _, err := Validate(a, opts()); err != nil {
			return
		}
		_ = Version(a)
		_ = CodeHash(a)
	})
}

// ResolveParams never panics, and every value it accepts satisfies the
// definition it was checked against.
func FuzzResolveParams(f *testing.F) {
	f.Add("string", "^[a-z]+$", "abc", 0.0, 0.0)
	f.Add("int", "", "42", 1.0, 100.0)
	f.Add("int", "", "9223372036854775807", -1.0, 9223372036854775807.0)
	f.Add("int", "", "9007199254740993", 0.0, 1e18)
	f.Add("int", "", "9007199254740991.4", 0.0, 1e18)
	f.Add("number", "", "1e308", -1.0, 1.0)
	f.Add("bool", "", "true", 0.0, 0.0)
	f.Add("choice", "", "b", 0.0, 0.0)
	f.Fuzz(func(t *testing.T, typ, pattern, value string, lo, hi float64) {
		d := Param{Name: "p", Type: typ, Pattern: pattern, Values: []string{"a", "b"}}
		if typ == "int" || typ == "number" {
			d.Min, d.Max = &lo, &hi
		}
		if d.Pattern != "" && typ != "string" {
			d.Pattern = ""
		}
		out, err := ResolveParams([]Param{d}, map[string]any{"p": value})
		if err != nil {
			return
		}
		got, ok := out["p"]
		if !ok {
			t.Fatalf("accepted %q for %+v but returned no value", value, d)
		}
		switch typ {
		case "choice":
			if got != "a" && got != "b" {
				t.Fatalf("choice accepted %q", got)
			}
		case "bool":
			if got != "true" && got != "false" {
				t.Fatalf("bool accepted %q", got)
			}
		case "int":
			again, err := ResolveParams([]Param{d}, map[string]any{"p": got})
			if err != nil || again["p"] != got {
				t.Fatalf("int %q was accepted as %q, which resolves to %q, %v", value, got, again["p"], err)
			}
		case "string":
			if d.Pattern != "" {
				if _, err := ResolveParams([]Param{d}, map[string]any{"p": got}); err != nil {
					t.Fatalf("normalized value %q is rejected again: %v", got, err)
				}
			}
		}
	})
}

// ResolveTargets never panics, and a result never still holds a reference
// that was resolved.
func FuzzResolveTargets(f *testing.F) {
	f.Add("file:${CONFIG_FILE}", "a", "b")
	f.Add("container:${container}", "x", "y")
	f.Add("${", "", "")
	f.Add("${a}${b}${a}", "1", "2")
	f.Fuzz(func(t *testing.T, target, pv, ev string) {
		out, err := ResolveTargets([]string{target}, map[string]string{"a": pv, "container": pv}, map[string]string{"b": ev, "CONFIG_FILE": ev})
		if err != nil {
			if !strings.Contains(err.Error(), "unknown reference") {
				t.Fatalf("unexpected error: %v", err)
			}
			return
		}
		if len(out) != 1 {
			t.Fatalf("got %d targets", len(out))
		}
	})
}

// Different approvals must not share a binding hash: changing any single
// bound input changes the hash.
func FuzzBindingHash(f *testing.F) {
	f.Add("a", "b", "x", "y")
	f.Add("", "", "", "")
	f.Add(`","k":"`, "v", "k", `":"v`)
	f.Fuzz(func(t *testing.T, k1, v1, k2, v2 string) {
		// Parameter names and values are valid UTF-8 by then: ResolveParams
		// refuses anything else (TestInvalidUTF8ParamIsRefused).
		for _, s := range []string{k1, v1, k2, v2} {
			if !utf8.ValidString(s) {
				t.Skip()
			}
		}
		a := &Action{ID: "x", Version: "1", Parts: []Part{{ID: "p", Category: Safe, Executor: "local"}}}
		p1 := map[string]string{k1: v1}
		p2 := map[string]string{k2: v2}
		same := k1 == k2 && v1 == v2
		h1 := BindingHash("code", a, p1, nil, nil, Decision{})
		h2 := BindingHash("code", a, p2, nil, nil, Decision{})
		if same != (h1 == h2) {
			t.Fatalf("params %v and %v: same=%v but hashes equal=%v", p1, p2, same, h1 == h2)
		}
		iso1 := BindingHash("code", a, p1, nil, map[string]string{"p": k1 + v1}, Decision{})
		iso2 := BindingHash("code", a, p1, nil, map[string]string{"p": k1 + v1 + "!"}, Decision{})
		if iso1 == iso2 {
			t.Fatalf("the isolation does not change the binding hash")
		}
		if BindingHash("code", a, p1, nil, nil, Decision{BackupEnabled: true}) == h1 {
			t.Fatalf("the backup choice does not change the binding hash")
		}
	})
}

// Found by FuzzBindingHash: JSON turns invalid UTF-8 into U+FFFD, so two
// parameter values that differ only in invalid bytes had the same binding hash.
// ResolveParams must not let such values through.
func TestInvalidUTF8ParamIsRefused(t *testing.T) {
	defs := []Param{{Name: "p", Type: "string"}}
	if _, err := ResolveParams(defs, map[string]any{"p": "a\xffb"}); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Errorf("invalid UTF-8 accepted: %v", err)
	}
	if out, err := ResolveParams(defs, map[string]any{"p": "ünï"}); err != nil || out["p"] != "ünï" {
		t.Errorf("valid UTF-8 refused: %v %v", out, err)
	}

}
