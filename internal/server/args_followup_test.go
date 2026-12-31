package server

import (
	"html"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// submitScriptArgs is what a call of approk_submit_script carries: an action
// with parts. code is the code of the first part.
func submitScriptArgs(code string) string {
	return `{"parts":[{"category":"reversible","code":` + jsonString(code) + `,"timeout":"60s","title":"callback"}],"reason":"because","title":"set callback"}`
}

// A decided approval says "approved", not "approval approved".
func TestDecidedApprovalStatusDoesNotRepeatApproval(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	_, apID := requestCall(t, en, map[string]any{"server": "box"})
	alice := webLogin(t, en, "alice")
	if st, _, _ := alice.form("/approvals/"+apID+"/approve", nil); st != 303 {
		t.Fatalf("approve: %d", st)
	}
	_, body := alice.page("/approvals/" + apID)
	if strings.Contains(body, "approval approved") {
		t.Error(`the approval page says "approval approved"`)
	}
	if !strings.Contains(body, `· approved</dd>`) {
		t.Error(`the approval page does not show "· approved" in the status`)
	}
}

// Long values are expanded by default, and the toggle can fold them.
func TestLongArgumentValuesAreExpandedByDefault(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	_, apID := requestCall(t, en, map[string]any{"arguments": callArguments(longScript(40))})
	_, body := webLogin(t, en, "alice").page("/approvals/" + apID)
	if !strings.Contains(body, `<details class="arg-more" open>`) {
		t.Error("a long value is not expanded by default")
	}
	if strings.Contains(body, `<details class="arg-more">`) {
		t.Error("a long value is collapsed by default")
	}
}

// callToolArguments is the arguments of a call_tool call: the inner tool's
// arguments travel as a JSON string.
func callToolArguments(inner string) string {
	return `{"arguments":` + jsonString(inner) + `,"server":"approk","tool":"approk_submit_script"}`
}

// A string value that is itself a JSON object is shown as a structure, with
// the parts of the inner tool as cards, like a direct submission.
func TestNestedJSONStringIsStructured(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	inner := submitScriptArgs("set -e\numask 077\necho hi")
	runID, apID := requestCall(t, en, map[string]any{"server": "approk", "tool": "call_tool", "arguments": callToolArguments(inner)})
	alice := webLogin(t, en, "alice")
	for _, p := range []string{"/approvals/" + apID, "/runs/" + runID} {
		_, body := alice.page(p)
		sec := argsSectionRe.FindString(body)
		if sec == "" {
			t.Fatalf("%s: no arguments section", p)
		}
		for _, want := range []string{
			`class="arg-nested"`,
			`Part 1 of 1`,
			`<p class="ribbon cat-reversible">`,
			"<pre class=\"code\">set -e\numask 077\necho hi</pre>",
			`<dt>timeout</dt>`,
			`<summary>JSON text</summary>`,
		} {
			if !strings.Contains(sec, want) {
				t.Errorf("%s: nested arguments lack %q", p, want)
			}
		}
		// The JSON text of the inner document is not shown as one string.
		if strings.Contains(sec, `<div class="arg-text"><pre class="code">{&#34;parts&#34;`) {
			t.Errorf("%s: the nested JSON is still shown as one string", p)
		}
		// The original text of the nested document stays reachable.
		if !strings.Contains(sec, html.EscapeString(inner)) {
			t.Errorf("%s: the JSON text of the nested document is not kept", p)
		}
	}
}

// A nested JSON array is structured too, and a string that only looks like
// JSON stays text.
func TestNestedJSONArrayAndNonJSONStrings(t *testing.T) {
	t.Parallel()
	v := paramView(map[string]string{"arguments": `{"list":"[1,{\"a\":2}]","broken":"{not json","plain":"{oops","num":"12","obj":"{}"}`})
	if v.Args == nil {
		t.Fatal("no structured arguments")
	}
	got := map[string]argNode{}
	for _, c := range v.Args.Root.Children {
		got[c.Key] = c
	}
	if n := got["list"]; n.Kind != "array" || len(n.Children) != 2 {
		t.Errorf("list: kind %s children %d, want array with 2 children", n.Kind, len(n.Children))
	}
	for _, k := range []string{"broken", "plain", "num"} {
		if n := got[k]; n.Kind != "scalar" && n.Kind != "text" {
			t.Errorf("%s: kind %s, want plain text", k, n.Kind)
		}
	}
	if n := got["obj"]; n.Kind != "scalar" {
		t.Errorf("an empty object has no structure to show, got nested")
	}
}

// Markup inside a nested JSON string is text.
func TestNestedJSONStringIsEscaped(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	evil := `<script>alert(1)</script><img src=x onerror=alert(2)>`
	inner := `{"parts":[{"category":` + jsonString(evil) + `,"code":` + jsonString("echo\n"+evil) + `}],` + jsonString(evil) + ":" + jsonString(evil) + "}"
	_, apID := requestCall(t, en, map[string]any{"arguments": callToolArguments(inner)})
	_, body := webLogin(t, en, "alice").page("/approvals/" + apID)
	sec := argsSectionRe.FindString(body)
	if !strings.Contains(sec, `class="arg-nested"`) {
		t.Fatal("the nested JSON string is not structured")
	}
	for _, bad := range []string{"<script>alert", "<img src=x"} {
		if strings.Contains(sec, bad) {
			t.Errorf("unescaped %q in the arguments section", bad)
		}
	}
	if strings.Count(sec, html.EscapeString(evil)) < 4 {
		t.Errorf("the markup is not shown as text everywhere (%d times)", strings.Count(sec, html.EscapeString(evil)))
	}
}

var _ = store.Final
