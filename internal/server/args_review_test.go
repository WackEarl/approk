package server

import (
	"fmt"
	"strings"
	"testing"
)

func countArgNodes(n argNode) int {
	c := 1
	for _, ch := range n.Children {
		c += countArgNodes(ch)
	}
	return c
}

func argsOf(t *testing.T, arguments string) *argView {
	t.Helper()
	v := paramView(map[string]string{"arguments": arguments})
	if v == nil || v.Args == nil {
		t.Fatal("no structured arguments")
	}
	return v.Args
}

// R-A-1: a wide document draws at most argMaxNodes values as a structure;
// the rest stays JSON text, and nothing is lost.
func TestArgumentsViewCapsTheNodeCount(t *testing.T) {
	t.Parallel()
	// A flat list of about 64 KiB.
	var b strings.Builder
	b.WriteString("{\"list\":[")
	for i := 0; b.Len() < 64*1024; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%d", 100000+i)
	}
	b.WriteString("]}")
	a := argsOf(t, b.String())
	if n := countArgNodes(a.Root); n > 2002 {
		t.Errorf("a 64 KiB list draws %d nodes, want at most %d", n, 2002)
	}
	list := a.Root.Children[0]
	last := list.Children[len(list.Children)-1]
	rest := last.Preview + last.Rest
	if last.Kind != "text" || !strings.HasSuffix(strings.TrimSpace(rest), "]") || !strings.Contains(rest, "1") {
		t.Errorf("the rest of the list is not kept as JSON text: kind %s %q", last.Kind, rest)
	}

	// A wide object is capped too.
	var o strings.Builder
	o.WriteString("{")
	for i := range 5000 {
		if i > 0 {
			o.WriteByte(',')
		}
		fmt.Fprintf(&o, "%q:%d", fmt.Sprintf("k%d", i), i)
	}
	o.WriteString("}")
	a = argsOf(t, o.String())
	if n := countArgNodes(a.Root); n > 2002 {
		t.Errorf("an object with 5000 keys draws %d nodes, want at most %d", n, 2002)
	}
	last = a.Root.Children[len(a.Root.Children)-1]
	if last.Kind != "text" || !strings.Contains(last.Preview+last.Rest, "\"k4999\":4999") {
		t.Errorf("the rest of the object is not kept as JSON text: kind %s %q", last.Kind, last.Preview+last.Rest)
	}

	// A small document is not capped.
	a = argsOf(t, "{\"list\":[1,2,3],\"o\":{\"a\":1}}")
	if n := countArgNodes(a.Root); n != 7 {
		t.Errorf("a small document draws %d nodes, want 7", n)
	}
}

// R-A-2: a JSON document that was passed as a string is marked as such, so
// that it can be told apart from an object that was passed as an object.
func TestNestedJSONStringIsMarked(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	inner := submitScriptArgs("echo hi")
	_, apID := requestCall(t, en, map[string]any{"server": "approk", "tool": "call_tool", "arguments": callToolArguments(inner)})
	_, body := webLogin(t, en, "alice").page("/approvals/" + apID)
	sec := argsSectionRe.FindString(body)
	if !strings.Contains(sec, "Passed as JSON text") {
		t.Error("a JSON string is not marked as passed as JSON text")
	}

	// The same document passed as an object is not marked.
	_, apID = requestCall(t, en, map[string]any{"server": "approk", "tool": "approk_submit_script", "arguments": inner})
	_, body = webLogin(t, en, "alice").page("/approvals/" + apID)
	sec = argsSectionRe.FindString(body)
	if sec == "" {
		t.Fatal("no arguments section")
	}
	if strings.Contains(sec, "Passed as JSON text") {
		t.Error("an object that was passed as an object is marked as JSON text")
	}
}

// R-A-3: bidi controls, zero-width characters and other invisible characters
// are shown as <U+XXXX>, in values, keys and plain parameters.
func TestInvisibleCharactersAreVisible(t *testing.T) {
	t.Parallel()
	v := paramView(map[string]string{
		"arguments": "{\"cmd\":\"echo safe\\u202egnp.exe\",\"a\\u200bb\":\"x\\u200by\",\"ctl\":\"a\\u0007b\",\"keep\":\"line\\nbreak\\ttab\",\"deep\":{\"k\":[\"\\ufeffv\"]},\"js\":\"{\\\"s\\\":\\\"\\u2066x\\\"}\"}",
		"note":      "a\u202db",
	})
	if v == nil || v.Args == nil {
		t.Fatal("no structured arguments")
	}
	var all strings.Builder
	var walk func(n argNode)
	walk = func(n argNode) {
		all.WriteString(n.Key + "\x00" + n.Text + "\x00" + n.Preview + n.Rest + "\x00" + n.JSON + "\x00")
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(v.Args.Root)
	for _, r := range v.Rows {
		all.WriteString(r.Key + "\x00" + r.Value + "\x00")
	}
	got := all.String()
	for _, bad := range []string{"\u202e", "\u200b", "\u0007", "\ufeff", "\u2066", "\u202d"} {
		if strings.Contains(got, bad) {
			t.Errorf("the view still contains the invisible character U+%04X", []rune(bad)[0])
		}
	}
	for _, want := range []string{"echo safe<U+202E>gnp.exe", "a<U+200B>b", "x<U+200B>y", "a<U+0007>b", "line\nbreak\ttab", "<U+FEFF>v", "<U+2066>x", "a<U+202D>b"} {
		if !strings.Contains(got, want) {
			t.Errorf("the view lacks %q", want)
		}
	}

	en := newEnv(t, argsAction())
	_, apID := requestCall(t, en, map[string]any{"arguments": "{\"cmd\":\"echo safe\\u202egnp.exe\"}"})
	_, body := webLogin(t, en, "alice").page("/approvals/" + apID)
	if strings.Contains(body, "\u202e") || !strings.Contains(body, "echo safe&lt;U&#43;202E&gt;gnp.exe") {
		t.Error("the approval page does not show U+202E as <U+202E>")
	}
}

// R-A-5: the headings of the parameters and the arguments follow the h1
// without skipping a level.
func TestParameterHeadingsFollowTheOrder(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	runID, apID := requestCall(t, en, map[string]any{"arguments": "{\"cmd\":\"echo hi\"}"})
	alice := webLogin(t, en, "alice")
	for _, p := range []string{"/approvals/" + apID, "/runs/" + runID} {
		_, body := alice.page(p)
		for _, bad := range []string{"<h3>Parameters</h3>", "<h4 id=\"args-title\">"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s: still has %s", p, bad)
			}
		}
		for _, want := range []string{"<h2 class=\"section\">Parameters</h2>", "<h3 id=\"args-title\">Arguments</h3>"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: lacks %s", p, want)
			}
		}
	}
}
