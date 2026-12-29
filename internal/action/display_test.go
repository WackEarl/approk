package action

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// displayYAML is the example of docs/actions.md: an action that unlocks a
// server for a bot. %s takes the display block.
const displayYAML = `
id: unlock
title: Unlock a server
params:
  - {name: server, type: string}
  - {name: tool, type: string}
  - {name: bot, type: string}
  - {name: minutes, type: int, default: 0}
  - {name: code, type: string}
  - {name: request, type: string}
  - {name: arguments, type: string}
  - {name: token, type: string, secret: true}
parts:
  - id: a
    title: Unlock
    purpose: Unlocks the server.
    category: safe
    executor: host-ssh
    language: bash
    code: echo hello
%s`

const displayBlock = `
display:
  title: "Unlock ${server}"
  requested_by: bot
  highlight:
    - {param: tool,    label: "Tool"}
    - {param: minutes, label: "Access", values: {"0": "one call"}, suffix: " min"}
    - {param: code,    label: "Code"}
  details: [request]
`

func displayAction(t *testing.T, block string) *Action {
	t.Helper()
	a, err := ParseYAML(fmt.Appendf(nil, displayYAML, block), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestDisplayExampleIsValid(t *testing.T) {
	plain, a := displayAction(t, ""), displayAction(t, displayBlock)
	for _, x := range []*Action{plain, a} {
		if _, err := Validate(x, opts()); err != nil {
			t.Fatal(err)
		}
	}
	if plain.Display != nil {
		t.Error("an action without the block has a display")
	}
	if a.Version == plain.Version {
		t.Error("the display block does not count for Version")
	}
	if CodeHash(a) != CodeHash(plain) {
		t.Error("the display block changes the code hash")
	}
	other := *a.Display
	other.Details = nil
	b := *a
	b.Display = &other
	if Version(&b) == a.Version {
		t.Error("a change inside the display block does not count for Version")
	}
}

func TestDisplayValidation(t *testing.T) {
	many := func(n int, f func(i int) string) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(f(i))
		}
		return b.String()
	}
	values := func(n int) string {
		return "{" + many(n, func(i int) string { return fmt.Sprintf(`"%d": x, `, i) }) + "}"
	}
	for _, tc := range []struct {
		name, block string
		want        string // empty: valid
	}{
		{"title only", `{title: T}`, ""},
		{"title at the limit", `{title: "` + strings.Repeat("\u00e4", 100) + `"}`, ""},
		{"title too long", `{title: "` + strings.Repeat("a", 101) + `"}`, "display.title: at most 100 characters, got 101"},
		{"title missing", `{requested_by: bot}`, "display.title: must have 1 to 100 characters"},
		{"title blank", `{title: "  "}`, "display.title: must have 1 to 100 characters"},
		{"title two lines", `{title: "a\nb"}`, "display.title: must be one line"},
		{"title invisible", `{title: "a\u202eb"}`, "display.title: contains the invisible character U+202E"},
		{"title unknown parameter", `{title: "X ${nope}"}`, `display.title: unknown parameter "nope"`},
		{"title secret parameter", `{title: "X ${token}"}`, `display.title: parameter "token" is secret`},
		{"title empty name", `{title: "X ${}"}`, "display.title: only ${param}"},
		{"title bad name", `{title: "X ${Server}"}`, "display.title: only ${param}"},
		{"title open brace", `{title: "X ${server"}`, "display.title: only ${param}"},
		{"title default value form", `{title: "X ${server:-a}"}`, "display.title: only ${param}"},
		{"title dollar alone", `{title: "5 $ for ${server}"}`, ""},

		{"requested_by unknown", `{title: T, requested_by: nope}`, `display.requested_by: unknown parameter "nope"`},
		{"requested_by secret", `{title: T, requested_by: token}`, `display.requested_by: parameter "token" is secret`},
		{"requested_by also highlighted", `{title: T, requested_by: bot, highlight: [{param: bot, label: B}]}`, ""},

		{"highlight unknown", `{title: T, highlight: [{param: nope, label: L}]}`, `display.highlight 1: unknown parameter "nope"`},
		{"highlight secret", `{title: T, highlight: [{param: token, label: L}]}`, `display.highlight 1: parameter "token" is secret`},
		{"highlight arguments", `{title: T, highlight: [{param: arguments, label: L}]}`, `display.highlight 1: parameter "arguments" keeps its own view`},
		{"highlight twice", `{title: T, highlight: [{param: tool, label: L}, {param: tool, label: M}]}`, `display.highlight 2: parameter "tool" is listed twice`},
		{"highlight six", `{title: T, highlight: [` + many(6, func(i int) string {
			return fmt.Sprintf("{param: %s, label: L},", []string{"server", "tool", "bot", "minutes", "code", "request"}[i])
		}) + `]}`, ""},
		{"highlight seven", `{title: T, highlight: [` + many(7, func(int) string { return "{param: tool, label: L}," }) + `]}`, "display.highlight: at most 6 entries, got 7"},

		{"label missing", `{title: T, highlight: [{param: tool}]}`, "display.highlight 1: label: must have 1 to 40 characters"},
		{"label at the limit", `{title: T, highlight: [{param: tool, label: ` + strings.Repeat("a", 40) + `}]}`, ""},
		{"label too long", `{title: T, highlight: [{param: tool, label: ` + strings.Repeat("a", 41) + `}]}`, "display.highlight 1: label: at most 40 characters, got 41"},
		{"label invisible", `{title: T, highlight: [{param: tool, label: "a\u200bb"}]}`, "display.highlight 1: label: contains the invisible character U+200B"},

		{"values twenty", `{title: T, highlight: [{param: tool, label: L, values: ` + values(20) + `}]}`, ""},
		{"values too many", `{title: T, highlight: [{param: tool, label: L, values: ` + values(21) + `}]}`, "display.highlight 1: at most 20 values, got 21"},
		{"value text at the limit", `{title: T, highlight: [{param: tool, label: L, values: {a: ` + strings.Repeat("b", 40) + `}}]}`, ""},
		{"value text too long", `{title: T, highlight: [{param: tool, label: L, values: {a: ` + strings.Repeat("b", 41) + `}}]}`, `display.highlight 1: the text for value "a": at most 40 characters, got 41`},
		{"value text empty", `{title: T, highlight: [{param: tool, label: L, values: {a: ""}}]}`, `display.highlight 1: the text for value "a": must have 1 to 40 characters`},
		{"value text invisible", `{title: T, highlight: [{param: tool, label: L, values: {a: "b\u2066"}}]}`, "contains the invisible character U+2066"},
		{"value key invisible", `{title: T, highlight: [{param: tool, label: L, values: {"a\u2066": b}}]}`, "display.highlight 1: values: contains the invisible character U+2066"},

		{"suffix at the limit", `{title: T, highlight: [{param: tool, label: L, suffix: ` + strings.Repeat("s", 20) + `}]}`, ""},
		{"suffix too long", `{title: T, highlight: [{param: tool, label: L, suffix: ` + strings.Repeat("s", 21) + `}]}`, "display.highlight 1: suffix: at most 20 characters, got 21"},
		{"suffix invisible", `{title: T, highlight: [{param: tool, label: L, suffix: "\u200d"}]}`, "display.highlight 1: suffix: contains the invisible character U+200D"},

		{"details unknown", `{title: T, details: [nope]}`, `display.details: unknown parameter "nope"`},
		{"details secret", `{title: T, details: [token]}`, `display.details: parameter "token" is secret`},
		{"details arguments", `{title: T, details: [arguments]}`, `display.details: parameter "arguments" keeps its own view`},
		{"details twice", `{title: T, details: [tool, tool]}`, `display.details: parameter "tool" is listed twice`},
		{"highlight and details", `{title: T, highlight: [{param: tool, label: L}], details: [tool]}`, `display.details: parameter "tool" is listed twice`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Validate(displayAction(t, "display: "+tc.block+"\n"), opts())
			if tc.want == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(err, &ve) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestDisplayOnlyForFixedActions(t *testing.T) {
	_, a := loadAdhoc(t)
	a.Display = &Display{Title: "T"}
	if _, err := Validate(a, opts()); err == nil || !strings.Contains(err.Error(), "display is only for fixed actions") {
		t.Errorf("ad-hoc action with a display: %v", err)
	}
}

func TestDisplayUnknownKeyIsRefused(t *testing.T) {
	if _, err := ParseYAML(fmt.Appendf(nil, displayYAML, "display: {title: T, colour: red}\n"), t.TempDir()); err == nil {
		t.Error("an unknown key in the display block is accepted")
	}
}

func TestDisplayResolve(t *testing.T) {
	a := displayAction(t, displayBlock)
	if _, err := Validate(a, opts()); err != nil {
		t.Fatal(err)
	}
	params := func(kv ...string) map[string]string {
		p := map[string]string{"server": "uptime-kuma", "tool": "edit_monitor", "bot": "homey", "minutes": "0", "code": "K7M2QX", "request": "req-1"}
		for i := 0; i < len(kv); i += 2 {
			p[kv[i]] = kv[i+1]
		}
		return p
	}
	title, got := a.Display.Resolve(a, params(), "mcportal", "client:mcportal")
	want := &RunDisplay{
		Requester: "homey (via mcportal)", RequestedBy: "homey", Via: "mcportal",
		Highlight: []Highlighted{{"tool", "Tool", "edit_monitor"}, {"minutes", "Access", "one call"}, {"code", "Code", "K7M2QX"}},
		Details:   []string{"request"},
	}
	if title != "Unlock uptime-kuma" || !reflect.DeepEqual(got, want) {
		t.Errorf("Resolve = %q, %+v, want %+v", title, got, want)
	}

	t.Run("requester", func(t *testing.T) {
		long := strings.Repeat("a", 64)
		for bot, want := range map[string]string{
			"homey": "homey (via mcportal)", "Bot-1.a_b": "Bot-1.a_b (via mcportal)", long: long + " (via mcportal)",
			long + "a": "client:mcportal", "": "client:mcportal", "ho mey": "client:mcportal", "homey\u202e": "client:mcportal",
			"-homey": "client:mcportal", "homey\n": "client:mcportal", "homey (via x)": "client:mcportal", "h\u00f6mey": "client:mcportal",
		} {
			_, d := a.Display.Resolve(a, params("bot", bot), "mcportal", "client:mcportal")
			if d.Requester != want || (d.RequestedBy != "") != (want != "client:mcportal") || (d.Via != "") != (d.RequestedBy != "") {
				t.Errorf("bot %q: %+v, want requester %q", bot, d, want)
			}
		}
		_, d := a.Display.Resolve(a, params(), "", "user:alice")
		if d.Requester != "user:alice" || d.RequestedBy != "" || d.Via != "" {
			t.Errorf("request of a user: %+v", d)
		}
	})

	t.Run("title", func(t *testing.T) {
		long := strings.Repeat("a", 64)
		for server, want := range map[string]string{
			"a.b_c:/@-9": "Unlock a.b_c:/@-9", long: "Unlock " + long,
			long + "a": "Unlock a server", "": "Unlock a server", "up time": "Unlock a server", "up\u200b": "Unlock a server",
			"up\n": "Unlock a server", "${tool}": "Unlock a server", "<b>": "Unlock a server",
		} {
			if title, _ := a.Display.Resolve(a, params("server", server), "mcportal", "client:mcportal"); title != want {
				t.Errorf("server %q: title %q, want %q", server, title, want)
			}
		}
	})

	t.Run("highlight", func(t *testing.T) {
		long := strings.Repeat("\u00e4", 200)
		for _, tc := range []struct{ param, value, want string }{
			{"minutes", "15", "15 min"}, {"minutes", "0", "one call"}, {"minutes", "", ""},
			{"tool", long, long}, {"tool", long + "a", ""}, {"tool", "a\nb", ""}, {"tool", "a\rb", ""}, {"tool", "a\u202eb", ""}, {"tool", "a b", "a b"},
		} {
			_, d := a.Display.Resolve(a, params(tc.param, tc.value), "mcportal", "client:mcportal")
			got := ""
			for _, h := range d.Highlight {
				if h.Param == tc.param {
					got = h.Value
				}
			}
			if got != tc.want {
				t.Errorf("%s = %q: highlighted as %q, want %q", tc.param, tc.value, got, tc.want)
			}
		}
	})

	t.Run("secret", func(t *testing.T) {
		d := &Display{Title: "X ${token}", RequestedBy: "token", Highlight: []Highlight{{Param: "token", Label: "L"}}}
		title, got := d.Resolve(a, params("token", "s3cret"), "mcportal", "client:mcportal")
		if title != a.Title || got.RequestedBy != "" || len(got.Highlight) != 0 {
			t.Errorf("a secret value is shown: %q %+v", title, got)
		}
	})
}
