package server

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
)

// flat lists the keys and values of a node tree as "key=value" lines, so a
// test can compare the order and the content of a parsed document.
func flat(n argNode, prefix string, out *[]string) {
	switch n.Kind {
	case "scalar":
		*out = append(*out, fmt.Sprintf("%s%s=%s (%s)", prefix, n.Key, n.Text, n.Class))
	case "text":
		*out = append(*out, fmt.Sprintf("%s%s=text %q", prefix, n.Key, n.Preview+n.Rest))
	default:
		*out = append(*out, prefix+n.Key+"="+n.Kind)
		for _, c := range n.Children {
			flat(c, prefix+"  ", out)
		}
	}
}

func TestParamViewKeepsOrderAndTypes(t *testing.T) {
	t.Parallel()
	v := paramView(map[string]string{
		"server":    "hub",
		"tool":      "run",
		"arguments": `{"b": 1, "a": "x", "n": null, "t": true, "e": "", "o": {}, "l": [], "dup": 1, "dup": 2, "f": 1.50, "u": "\u00e4"}`,
	})
	if v == nil || v.Args == nil {
		t.Fatalf("no structured arguments: %+v", v)
	}
	var got []string
	flat(v.Args.Root, "", &got)
	want := []string{
		"=object",
		"  b=1 (number)",
		"  a=x (string)",
		"  n=null (null)",
		"  t=true (bool)",
		"  e=\"\" (empty)",
		"  o={} (empty)",
		"  l=[] (empty)",
		"  dup=1 (number)",
		"  dup=2 (number)",
		"  f=1.50 (number)",
		"  u=ä (string)",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("tree (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]paramRow{{"server", "hub"}, {"tool", "run"}}, v.Rows); diff != "" {
		t.Errorf("rows (-want +got):\n%s", diff)
	}
}

func TestParamViewPartsAndSummary(t *testing.T) {
	t.Parallel()
	args := `{"parts":[{"category":"reversible","code":"set -euo pipefail\numask 077"},{"category":"irreversible","code":"rm x"},{"category":"<b>x</b>","code":"y"}],"note":"n"}`
	v := paramView(map[string]string{"server": "box", "tool": "exec", "arguments": args})
	if v == nil || v.Args == nil {
		t.Fatal("no structured arguments")
	}
	var parts *argNode
	for i := range v.Args.Root.Children {
		if v.Args.Root.Children[i].Key == "parts" {
			parts = &v.Args.Root.Children[i]
		}
	}
	if parts == nil || parts.Kind != "parts" || len(parts.Children) != 3 {
		t.Fatalf("parts: %+v", parts)
	}
	for i, wantCat := range []string{"reversible", "irreversible", ""} {
		p := parts.Children[i]
		if p.Cat != wantCat || p.N != i+1 || p.Total != 3 {
			t.Errorf("part %d: cat %q n %d total %d", i, p.Cat, p.N, p.Total)
		}
		if len(p.Children) != 1 || p.Children[0].Key != "code" {
			t.Errorf("part %d keeps only its code besides the category: %+v", i, p.Children)
		}
	}
	if got := parts.Children[2].CatText; got != "<b>x</b>" {
		t.Errorf("unknown category text %q", got)
	}
	if got := parts.Children[0].Children[0]; got.Kind != "text" || got.Preview != "set -euo pipefail\numask 077" {
		t.Errorf("code of part 1: %+v", got)
	}
	want := []argFact{{"Server", "box"}, {"Tool", "exec"}, {"Parts", "3"}, {"Size", fmt.Sprintf("%d bytes", len(args))}}
	if diff := cmp.Diff(want, v.Args.Summary); diff != "" {
		t.Errorf("summary (-want +got):\n%s", diff)
	}
	if v.Args.Raw != args {
		t.Error("the raw text must stay exactly as it was sent")
	}
}

func TestParamViewPartsNeedObjects(t *testing.T) {
	t.Parallel()
	v := paramView(map[string]string{"arguments": `{"parts":["a","b"]}`})
	if v.Args == nil || v.Args.Root.Children[0].Kind != "array" {
		t.Errorf("a parts list without objects is an ordinary list: %+v", v.Args)
	}
	for _, f := range v.Args.Summary {
		if f.Label == "Parts" {
			t.Error("the summary counts parts only for a list of part objects")
		}
	}
}

func TestParamViewFallsBackToTheRawRow(t *testing.T) {
	t.Parallel()
	for name, arguments := range map[string]string{
		"invalid":       `{"a": `,
		"truncated":     `{"a": "b"`,
		"array":         `[1, 2]`,
		"string":        `"text"`,
		"number":        "12",
		"empty object":  "{}",
		"empty":         "",
		"plain text":    "line one\nline two",
		"trailing data": `{"a": 1} x`,
		"two documents": `{"a": 1}{"b": 2}`,
	} {
		v := paramView(map[string]string{"arguments": arguments, "who": "moon"})
		if v == nil || v.Args != nil {
			t.Errorf("%s: arguments must stay a plain row, got %+v", name, v)
			continue
		}
		if diff := cmp.Diff([]paramRow{{"arguments", arguments}, {"who", "moon"}}, v.Rows); diff != "" {
			t.Errorf("%s: rows (-want +got):\n%s", name, diff)
		}
	}
	if paramView(nil) != nil || paramView(map[string]string{}) != nil {
		t.Error("no parameters, no view")
	}
}

func TestParamViewOnlyStructuresArguments(t *testing.T) {
	t.Parallel()
	v := paramView(map[string]string{"payload": `{"a": 1}`})
	if v.Args != nil || len(v.Rows) != 1 {
		t.Errorf("only the parameter named arguments is structured: %+v", v)
	}
}

func TestParamViewDeepNestingIsShownAsText(t *testing.T) {
	t.Parallel()
	deep := strings.Repeat(`{"k":`, argMaxDepth+3) + "1" + strings.Repeat("}", argMaxDepth+3)
	v := paramView(map[string]string{"arguments": deep})
	if v.Args == nil {
		t.Fatal("no structured arguments")
	}
	n := v.Args.Root
	for n.Kind == "object" {
		n = n.Children[0]
	}
	if n.Kind != "text" || n.Preview+n.Rest != strings.Repeat(`{"k":`, 3)+"1"+strings.Repeat("}", 3) {
		t.Errorf("below the depth limit the JSON stays text, got %s %q", n.Kind, n.Preview+n.Rest)
	}
}

func TestTextNodeFoldsLongValues(t *testing.T) {
	t.Parallel()
	lines := func(n int) string {
		var b strings.Builder
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "line %d\n", i)
		}
		return strings.TrimSuffix(b.String(), "\n")
	}
	tests := []struct {
		name         string
		in           string
		wantFolded   bool
		wantPreview  string
		wantMoreText string
	}{
		{name: "one line", in: "echo hi"},
		{name: "exactly the preview", in: lines(argPreviewLines)},
		{name: "trailing newlines only", in: lines(argPreviewLines) + "\n\n\n"},
		{name: "one line over", in: lines(argPreviewLines + 1), wantFolded: true, wantPreview: lines(argPreviewLines) + "\n", wantMoreText: "Show all (11 lines)"},
		{name: "long script", in: lines(120), wantFolded: true, wantPreview: lines(argPreviewLines) + "\n", wantMoreText: "Show all (120 lines)"},
		{name: "long single line", in: strings.Repeat("x", 5000), wantFolded: true, wantPreview: strings.Repeat("x", argPreviewBytes), wantMoreText: "Show all (5000 characters)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := textNode("code", tt.in)
			if n.Preview+n.Rest != tt.in {
				t.Fatal("preview and rest must add up to the whole text")
			}
			if (n.Rest != "") != tt.wantFolded {
				t.Fatalf("folded %v, want %v", n.Rest != "", tt.wantFolded)
			}
			if !tt.wantFolded {
				if n.MoreLabel != "" {
					t.Errorf("label %q without a fold", n.MoreLabel)
				}
				return
			}
			if n.Preview != tt.wantPreview || n.MoreLabel != tt.wantMoreText {
				t.Errorf("preview %.40q label %q, want %.40q %q", n.Preview, n.MoreLabel, tt.wantPreview, tt.wantMoreText)
			}
		})
	}
}

func TestTextNodeCutsOnACharacterBoundary(t *testing.T) {
	t.Parallel()
	in := strings.Repeat("ä", argPreviewBytes) // two bytes each, the limit falls inside one
	n := textNode("code", in)
	if !utf8.ValidString(n.Preview) || !utf8.ValidString(n.Rest) || n.Preview+n.Rest != in || n.Rest == "" {
		t.Errorf("cut inside a character: preview %d bytes, rest %d bytes", len(n.Preview), len(n.Rest))
	}
}

func TestByteSize(t *testing.T) {
	t.Parallel()
	for in, want := range map[int]string{0: "0 bytes", 1023: "1023 bytes", 1024: "1.0 KiB", 5400: "5.3 KiB", 3 << 20: "3.0 MiB"} {
		if got := byteSize(in); got != want {
			t.Errorf("byteSize(%d) = %q, want %q", in, got, want)
		}
	}
}

// FuzzParamView: whatever the arguments are, building the view neither
// panics nor loses text: a folded text is the preview plus the rest.
func FuzzParamView(f *testing.F) {
	for _, s := range []string{"", "{}", `{"a":"b"}`, `{"parts":[{"category":"safe","code":"a\nb"}]}`, `{"a":[[[[[[[[1]]]]]]]]}`, "{\"a\":\"\xff\"}", `{"a":`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v := paramView(map[string]string{"arguments": s})
		if v == nil || v.Args == nil {
			return
		}
		var walk func(n argNode)
		walk = func(n argNode) {
			if n.Kind == "text" && n.Rest != "" && (n.Preview == "" || n.MoreLabel == "") {
				t.Fatalf("folded text without preview or label: %+v", n)
			}
			for _, c := range n.Children {
				walk(c)
			}
		}
		walk(v.Args.Root)
	})
}
