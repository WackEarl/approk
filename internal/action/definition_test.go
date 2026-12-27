package action

import (
	"encoding/base64"
	"slices"
	"strings"
	"testing"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// A file with binary content is accepted with a warning that names it; text is
// text in both fields.
func TestDefinitionBinaryFileWarning(t *testing.T) {
	for _, tc := range []struct {
		name string
		file File
		want bool
	}{
		{"text", File{Name: "f", Content: "echo ü\n"}, false},
		{"text as base64", File{Name: "f", ContentBase64: b64("echo ü\n")}, false},
		{"empty", File{Name: "f"}, false},
		{"invalid byte", File{Name: "f", ContentBase64: b64("echo \xff\n")}, true},
		{"NUL as base64", File{Name: "f", ContentBase64: b64("echo \x00\n")}, true},
		{"NUL in content", File{Name: "f", Content: "echo \x00\n"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := invisibleBase()
			a.Files = []File{tc.file}
			res, err := Validate(a, opts())
			if err != nil {
				t.Fatal(err)
			}
			const w = "file f: binary content, the bytes that are not text are shown as <0x...>"
			if got := slices.Contains(res.Warnings, w); got != tc.want {
				t.Fatalf("warning %v, want %v: %q", got, tc.want, res.Warnings)
			}
		})
	}
	d := DescribeWarnings([]string{"file f: binary content, the bytes that are not text are shown as <0x...>"})
	if d.Headline != "1 warning: binary file" || d.Items[0].Part != "file f" {
		t.Errorf("digest %+v", d)
	}
}

// A secret parameter with a default loads with a warning (the operator's own
// file) and is refused as a submission. No message has the value.
func TestDefinitionSecretDefault(t *testing.T) {
	const value = "hunter2hunter2"
	a := invisibleBase()
	a.Params = []Param{{Name: "token", Type: "string", Secret: true, Default: value}, {Name: "plain", Type: "string", Default: "x"}, {Name: "open", Type: "string", Secret: true}}
	res, err := Validate(a, opts())
	if err != nil {
		t.Fatalf("does not load: %v", err)
	}
	const w = `parameter "token": secret with a default, the value is not shown`
	if len(res.Warnings) != 1 || res.Warnings[0] != w {
		t.Fatalf("warnings %q", res.Warnings)
	}
	if d := DescribeWarnings(res.Warnings); d.Items[0].Kind != kindParam || !strings.Contains(d.Items[0].Text, `"token" has a default`) {
		t.Errorf("digest %+v", d)
	}
	err = CheckSubmitted(a)
	if err == nil || !strings.Contains(err.Error(), `parameter "token"`) || strings.Contains(err.Error(), `"plain"`) || strings.Contains(err.Error(), `"open"`) {
		t.Fatalf("submission: %v", err)
	}
	if strings.Contains(err.Error(), value) {
		t.Errorf("the message has the value: %v", err)
	}
	a.Params[0].Default = false // a falsy default is a default too
	a.Params[0].Type = "bool"
	if CheckSubmitted(a) == nil {
		t.Error("a secret default false is accepted")
	}
	a.Params[0].Default = nil
	if err := CheckSubmitted(a); err != nil {
		t.Errorf("without a default: %v", err)
	}
}

// The messages about env values come in the order of the names, so that the
// same definition always gives the same text.
func TestDefinitionEnvProblemsAreSorted(t *testing.T) {
	a := invisibleBase()
	a.Env = map[string]string{}
	var want []string
	for _, n := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		a.Env[n] = "x\u200b"
		want = append(want, `env "`+n+`": contains the invisible character U+200B (not allowed)`)
	}
	for range 20 {
		if got := HiddenControlProblems(a); !slices.Equal(got, want) {
			t.Fatalf("got %q", got)
		}
	}
}
