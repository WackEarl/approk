package server

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// argsAction takes the parameters of a call that a client asks to have
// approved: where it goes, what it calls and the arguments as JSON text.
func argsAction() action.Action {
	return action.Action{ID: "call", Title: "Run a call", Group: "demo",
		Params: []action.Param{{Name: "server", Type: "string"}, {Name: "tool", Type: "string"}, {Name: "arguments", Type: "string"}},
		Parts:  []action.Part{part("run", action.Reversible, "true")}}
}

// longScript is a shell script of n lines; its last line is unique.
func longScript(n int) string {
	var b strings.Builder
	b.WriteString("set -euo pipefail\numask 077\n")
	for i := 3; i < n; i++ {
		fmt.Fprintf(&b, "echo step %d\n", i)
	}
	b.WriteString("echo last-line-marker")
	return b.String()
}

// callClients numbers the clients of requestCall, which a test may call repeatedly.
var callClients atomic.Int32

// requestCall asks for a run of the call action with the given parameters.
func requestCall(t *testing.T, en *env, params map[string]any) (runID, apID string) {
	t.Helper()
	bot := en.bearer(en.client(fmt.Sprintf("bot%d", callClients.Add(1)), store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/call/runs", map[string]any{"params": params}, &rr); st != 200 && st != 201 && st != 202 {
		t.Fatalf("request run: %d", st)
	}
	return rr.RunID, approvalID(t, rr.ApprovalURL)
}

// callArguments is the document that a client sends: parts with a category
// and a script each.
func callArguments(codes ...string) string {
	var parts []string
	for i, c := range codes {
		cat := []string{"reversible", "safe", "irreversible"}[i%3]
		parts = append(parts, fmt.Sprintf(`{"category":%q,"code":%s}`, cat, jsonString(c)))
	}
	return `{"parts":[` + strings.Join(parts, ",") + "]}"
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

var argsSectionRe = regexp.MustCompile(`(?s)<section class="args".*?</section>`)

// The arguments of a call are shown as a structure on the approval page and
// on the run page: summary, one card per part with its category and code as
// real lines, long code folded, and the raw text behind "Show raw".
func TestArgumentsAreStructuredOnApprovalAndRunPages(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	long := longScript(40)
	arguments := callArguments(long, "echo second")
	runID, apID := requestCall(t, en, map[string]any{"server": "box", "tool": "exec", "arguments": arguments})
	alice := webLogin(t, en, "alice")
	for _, p := range []string{"/approvals/" + apID, "/runs/" + runID} {
		st, body := alice.page(p)
		if st != 200 {
			t.Fatalf("%s: %d", p, st)
		}
		sec := argsSectionRe.FindString(body)
		if sec == "" {
			t.Fatalf("%s: no arguments section", p)
		}
		for _, want := range []string{
			`<h3 id="args-title">Arguments</h3>`,
			`<dt>Server</dt><dd>box</dd>`,
			`<dt>Tool</dt><dd>exec</dd>`,
			`<dt>Parts</dt><dd>2</dd>`,
			fmt.Sprintf("<dt>Size</dt><dd>%s</dd>", byteSize(len(arguments))),
			`Part 1 of 2`, `Part 2 of 2`,
			`<p class="ribbon cat-reversible">`, `<p class="ribbon cat-safe">`,
			// Real line breaks, not the escaped ones of the JSON text.
			"<pre class=\"code\">set -euo pipefail\numask 077\necho step 3\n",
			`<details class="arg-more" open><summary><span class="more-closed">Show all (40 lines)</span><span class="more-open">Show less</span></summary>`,
			`<details class="arg-raw"><summary>Show raw</summary>`,
		} {
			if !strings.Contains(sec, want) {
				t.Errorf("%s: arguments section lacks %q", p, want)
			}
		}
		// Nothing is left out: every line of the long script is on the page.
		for line := range strings.SplitSeq(long, "\n") {
			if !strings.Contains(sec, line+"\n") && !strings.Contains(sec, line+"</pre>") {
				t.Errorf("%s: line %q is missing", p, line)
			}
		}
		// Only the second script is short enough to stay unfolded.
		if strings.Count(sec, "<details class=\"arg-more\"") != 1 {
			t.Errorf("%s: want exactly one folded value", p)
		}
		// The parameters without structure stay plain rows, and the arguments
		// are not repeated as one raw JSON row.
		if !strings.Contains(body, `<dt>server</dt><dd><code class="param-value">box</code></dd>`) {
			t.Errorf("%s: the server parameter is not a plain row", p)
		}
		if strings.Contains(body, `<dt>arguments</dt>`) {
			t.Errorf("%s: the arguments are still shown as one raw row", p)
		}
	}
}

// The raw JSON text stays available exactly as it was sent.
func TestArgumentsRawTextIsKept(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	arguments := callArguments("echo \"quoted\" <tag>\necho two")
	_, apID := requestCall(t, en, map[string]any{"arguments": arguments})
	_, body := webLogin(t, en, "alice").page("/approvals/" + apID)
	sec := argsSectionRe.FindString(body)
	_, raw, found := strings.Cut(sec, "Show raw")
	if !found {
		t.Fatal("no raw section")
	}
	if !strings.Contains(raw, html.EscapeString(arguments)) {
		t.Errorf("the raw text is not in the raw section: %.300s", raw)
	}
}

// The arguments are written by the client, so every character of them is
// escaped: markup in a script, a key or a category is text.
func TestArgumentsAreEscaped(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	evil := `<script>alert(1)<\/script><img src=x onerror=alert(2)>`
	arguments := `{"parts":[{"category":"\"><img src=x onerror=alert(3)>","code":` + jsonString("echo hi\n"+evil) + `}],` +
		jsonString(evil) + `:` + jsonString(evil) + `,"list":[{"k":` + jsonString(evil) + `}]}`
	runID, apID := requestCall(t, en, map[string]any{"server": evil, "arguments": arguments})
	alice := webLogin(t, en, "alice")
	for _, p := range []string{"/approvals/" + apID, "/runs/" + runID} {
		_, body := alice.page(p)
		sec := argsSectionRe.FindString(body)
		if sec == "" {
			t.Fatalf("%s: no arguments section", p)
		}
		for _, bad := range []string{"<script>alert", "<img src=x", "onerror=alert(3)>"} {
			if strings.Contains(sec, bad) {
				t.Errorf("%s: unescaped %q in the arguments section", p, bad)
			}
		}
		if strings.Count(sec, html.EscapeString(evil)) < 5 {
			t.Errorf("%s: the markup is not shown as text everywhere (%d times)", p, strings.Count(sec, html.EscapeString(evil)))
		}
		if strings.Contains(sec, "cat-reversible") || strings.Contains(sec, "cat-\"") {
			t.Errorf("%s: an unknown category must not pick a known category style", p)
		}
	}
}

// Arguments that are not a JSON object are shown as before, as one value
// that keeps its line breaks.
func TestArgumentsThatAreNotAnObjectStayRaw(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	for name, arguments := range map[string]string{"invalid": "{\"a\": <b>", "array": "[1,2]", "text": "line one\nline <two>"} {
		runID, apID := requestCall(t, en, map[string]any{"arguments": arguments})
		alice := webLogin(t, en, "alice")
		for _, p := range []string{"/approvals/" + apID, "/runs/" + runID} {
			_, body := alice.page(p)
			if strings.Contains(body, "class=\"args\"") {
				t.Errorf("%s %s: structured view for a document that is not an object", name, p)
			}
			want := `<dt>arguments</dt><dd><code class="param-value">` + html.EscapeString(arguments) + "</code></dd>"
			if !strings.Contains(body, want) {
				t.Errorf("%s %s: no raw row", name, p)
			}
		}
	}
}

// A run without arguments, like every run before, shows its parameters as
// before.
func TestParametersWithoutArgumentsAreUnchanged(t *testing.T) {
	t.Parallel()
	en := newEnv(t, argsAction())
	_, apID := requestCall(t, en, map[string]any{"server": "box", "tool": "exec"})
	_, body := webLogin(t, en, "alice").page("/approvals/" + apID)
	if strings.Contains(body, "class=\"args\"") || !strings.Contains(body, `<dt>tool</dt><dd><code class="param-value">exec</code></dd>`) {
		t.Error("parameters without arguments changed")
	}
}
