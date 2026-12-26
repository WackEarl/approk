package executor

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/mcpfake"
)

// Above 2^53 a float64 cannot hold every integer: read as one, both numbers
// become 123456789012345680.
const (
	largeInt = "123456789012345678"
	nextInt  = "123456789012345679"
)

// What the server receives is the number that the approver read, for a
// placeholder and for a number of the configuration.
func TestMCPLargeInt(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	c := mcpConfig(s.URL)
	c.Calls["id"] = config.MCPCall{Tool: "record", Arguments: map[string]any{"id": "${n}"}}
	c.Calls["amount"] = config.MCPCall{Tool: "record", Arguments: map[string]any{"amount": "${n}"}}
	c.Calls["fixed"] = config.MCPCall{Tool: "record", Arguments: map[string]any{"id": 123456789012345678}}
	c.Calls["nested"] = config.MCPCall{Tool: "record", Arguments: map[string]any{
		"data": map[string]any{"list": []any{1, 123456789012345678, map[string]any{"id": -123456789012345678}}, "max": uint64(18446744073709551615)}}}
	m := newMCPExec(t, c)
	for _, tc := range []struct {
		code string
		n    string // parameter
		want string // arguments in the body
	}{
		{"call id", largeInt, `{"id":123456789012345678}`},
		{"call id", "-" + largeInt, `{"id":-123456789012345678}`},
		{"call id", "2", `{"id":2}`},
		{"call amount", largeInt, `{"amount":123456789012345678}`},
		{"call amount", "2", `{"amount":2}`},
		{"call amount", "2.5", `{"amount":2.5}`},
		{"call amount", "1e3", `{"amount":1000}`},
		{"call fixed", "", `{"id":123456789012345678}`},
		{"call nested", "", `{"data":{"list":[1,123456789012345678,{"id":-123456789012345678}],"max":18446744073709551615}}`},
	} {
		before := len(s.CallBodies())
		res, log, err := mcpExec(t, m, ModeRun, tc.code, params("n", tc.n), 5*time.Second)
		if err != nil || !res.OK() {
			t.Errorf("%s %s: %+v %v\n%s", tc.code, tc.n, res, err, log)
			continue
		}
		bodies := s.CallBodies()[before:]
		if len(bodies) != 1 || !strings.Contains(bodies[0], `"arguments":`+tc.want) {
			t.Errorf("%s %s: the server got %q, want the arguments %s", tc.code, tc.n, bodies, tc.want)
		}
	}

	// A value that the schema refuses, or that a float64 would change, is
	// refused before anything is called.
	before := len(s.Calls())
	for _, tc := range []struct{ code, n, want string }{
		{"call id", "1000000000000000001", "maximum"},
		{"call amount", "1000000000000000001", "maximum"},
		{"call amount", "9007199254740993.0", "type"},
		{"call amount", "0.1234567890123456789", "type"},
	} {
		res, log, err := mcpExec(t, m, ModeRun, tc.code, params("n", tc.n), 5*time.Second)
		if err == nil || !strings.Contains(err.Error(), "do not match the input schema") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s: %+v %v, want the schema error %q\n%s", tc.code, tc.n, res, err, tc.want, log)
		}
	}
	if n := len(s.Calls()); n != before {
		t.Errorf("%d calls were made with refused arguments", n-before)
	}
}

func TestMCPLargeIntCoerceNumber(t *testing.T) {
	number := []string{"number"}
	for _, s := range []string{
		"9007199254740993.0", "-9007199254740993.0", "0.1234567890123456789", "12345678901234567.8", "1e400", "1e-400",
		"1e-999999999999", "1.00000000000000000001", "+5", "05", "5.", "",
	} {
		if got := coerceScalar(s, number); got != s {
			t.Errorf("coerceScalar(%q) = %T(%v), want the string", s, got, got)
		}
	}
	for s, want := range map[string]float64{
		"0": 0, "-0": 0, "0.0": 0, "0e5": 0, "5": 5, "5.0": 5, "5.10": 5.1, "0.1": 0.1, "1E3": 1000, "1e+3": 1000, "12e-1": 1.2, "1e21": 1e21,
		"9007199254740991": 1<<53 - 1, "9007199254740992.0": 1 << 53, "5e-324": 5e-324, "1.7976931348623157e308": 1.7976931348623157e308,
	} {
		if got := coerceScalar(s, number); got != want {
			t.Errorf("coerceScalar(%q) = %T(%v), want %v", s, got, got, want)
		}
	}
}

// largeIntChecks returns functions that run a call whose response is the document body and whose
// expectation is id == equals, over each way a document is read.
func largeIntChecks(t *testing.T) map[string]func(t *testing.T, equals any, body string) (ExecResult, string) {
	t.Helper()
	checks := []config.HTTPJSONCheck{{Path: "id"}}
	overMCP := func(tool, arg string) func(*testing.T, any, string) (ExecResult, string) {
		s := newMCPFake(t, mcpfake.Options{})
		return func(t *testing.T, equals any, body string) (ExecResult, string) {
			t.Helper()
			c := mcpConfig(s.URL)
			ck := slices.Clone(checks)
			ck[0].Equals = equals
			c.Calls["check"] = config.MCPCall{Tool: tool, Arguments: map[string]any{arg: "${doc}"}, Expect: config.MCPExpect{JSON: ck}}
			res, log, err := mcpExec(t, newMCPExec(t, c), ModeRun, "call check", params("doc", body), 5*time.Second)
			if err != nil {
				t.Fatalf("%s: %v\n%s", body, err, log)
			}
			return res, log
		}
	}
	ht := newHTTPTarget(t, false)
	return map[string]func(*testing.T, any, string) (ExecResult, string){
		"mcp structured": overMCP("structured", "json"),
		"mcp text":       overMCP("echo", "text"),
		"http": func(t *testing.T, equals any, body string) (ExecResult, string) {
			t.Helper()
			ht.setHandler(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
			c := httpConfig(ht.URL)
			ck := slices.Clone(checks)
			ck[0].Equals = equals
			c.Requests["check"] = config.HTTPRequest{Method: "GET", Path: "/x", Expect: config.HTTPExpect{JSON: ck}}
			res, log, err := httpExec(t, newHTTPExec(t, c), ModeRun, "call check", nil, 5*time.Second)
			if err != nil {
				t.Fatalf("%s: %v\n%s", body, err, log)
			}
			return res, log
		},
	}
}

// A check compares the numbers themselves, so an answer with another ID does
// not pass because both round to the same float64.
func TestLargeIntCheck(t *testing.T) {
	for name, check := range largeIntChecks(t) {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				equals any
				body   string
				exit   int
				log    string
			}{
				{123456789012345678, `{"id":123456789012345679}`, 1, "failed: id is " + nextInt + "; expected " + largeInt},
				{123456789012345678, `{"id":123456789012345678}`, 0, "ok: id == " + largeInt},
				{123456789012345678, `{"id":"123456789012345678"}`, 1, "failed: id is"},
				{5, `{"id":5.0}`, 0, "ok: id == 5"},
				{5.0, `{"id":5}`, 0, "ok: id == 5"},
				{0.1, `{"id":0.1}`, 0, "ok: id == 0.1"},
				{0.1, `{"id":0.2}`, 1, "failed: id is 0.2; expected 0.1"},
				{1 << 53, `{"id":9007199254740992.0}`, 0, "ok: id == 9007199254740992"},
				{[]any{1, map[string]any{"n": 123456789012345678, "f": 0.1}}, `{"id":[1,{"f":0.1,"n":123456789012345678}]}`, 0, "ok: id == "},
				{[]any{1, map[string]any{"n": 123456789012345678, "f": 0.1}}, `{"id":[1,{"f":0.1,"n":123456789012345679}]}`, 1, "failed: id is "},
				{true, `{"id":1}`, 1, "failed: id is 1; expected true"},
				{"x", `{"id":null}`, 1, "failed: id is null"},
			} {
				if res, log := check(t, tc.equals, tc.body); res.ExitCode != tc.exit || !strings.Contains(log, tc.log) {
					t.Errorf("%s against %v: exit %d, want %d and %q\n%s", tc.body, tc.equals, res.ExitCode, tc.exit, tc.log, log)
				}
			}
		})
	}
}

func TestLargeIntCheckHTTPBody(t *testing.T) {
	ht := newHTTPTarget(t, false)
	c := httpConfig(ht.URL)
	c.Requests["send"] = config.HTTPRequest{Method: "POST", Path: "/x", JSON: map[string]any{"id": 123456789012345678}}
	if res, log, err := httpExec(t, newHTTPExec(t, c), ModeRun, "call send", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("%+v %v\n%s", res, err, log)
	}
	if rs := ht.requests(); len(rs) != 1 || rs[0].Body != `{"id":123456789012345678}` {
		t.Errorf("the server got %+v", rs)
	}
}

// After the document there is only white space. mcp is checked with the text
// of a result; structured content is part of the protocol message.
func TestTrailingJSON(t *testing.T) {
	checks := largeIntChecks(t)
	for _, name := range []string{"http", "mcp text"} {
		t.Run(name, func(t *testing.T) {
			for body, exit := range map[string]int{
				"{\"id\":1}}": 1, "{\"id\":1}]": 1, "{\"id\":1} {}": 1, "{\"id\":1} x": 1,
				"{\"id\":1}": 0, "{\"id\":1}\n": 0, " {\"id\":1}\r\n\t ": 0,
			} {
				res, log := checks[name](t, 1, body)
				if res.ExitCode != exit || (exit == 1) != strings.Contains(log, "is not a JSON document") {
					t.Errorf("%q: exit %d, want %d\n%s", body, res.ExitCode, exit, log)
				}
			}
		})
	}
}
