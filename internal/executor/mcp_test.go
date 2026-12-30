package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/mcpfake"
)

const mcpToken = "mcp-s3cr3t-token"

func newMCPFake(t *testing.T, o mcpfake.Options) *mcpfake.Server {
	t.Helper()
	s := mcpfake.New(mcpToken, o)
	t.Cleanup(s.Close)
	return s
}

// mcpConfig is an alias configuration for the fake MCP server at base.
func mcpConfig(base string) config.Executor {
	return config.Executor{
		Type: "mcp",
		URL:  base + "/mcp",
		Headers: map[string]config.HTTPHeader{
			"Authorization": {Env: "APPROK_TEST_MCP_TOKEN", Prefix: "Bearer "},
			"X-Client":      {Value: "approk"},
		},
		Calls: map[string]config.MCPCall{
			"pause": {
				Tool:      "pause_backups",
				Arguments: map[string]any{"reason": "${reason}", "hours": "${hours}"},
				Expect: config.MCPExpect{
					TextContains: "paused",
					JSON:         []config.HTTPJSONCheck{{Path: "paused", Equals: true}},
				},
			},
			"pause-fixed": {Tool: "pause_backups", Arguments: map[string]any{"reason": "fixed"}},
			"status":      {Tool: "backup_status", ReadOnly: true, Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "paused", Exists: true}}}},
			"paused":      {Tool: "backup_status", ReadOnly: true, Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "paused", Equals: true}, {Path: "reason", Equals: "${reason}"}}}},
			"resume":      {Tool: "resume_backups"},
			"echo":        {Tool: "echo", ReadOnly: true, Arguments: map[string]any{"text": "${text}"}},
			"fail":        {Tool: "fail"},
			"slow":        {Tool: "slow", ReadOnly: true},
			"big":         {Tool: "big", ReadOnly: true},
			"whoami":      {Tool: "whoami", ReadOnly: true},
			"missing":     {Tool: "no_such_tool"},
		},
	}
}

func newMCPExec(t *testing.T, c config.Executor) *MCP {
	t.Helper()
	t.Setenv("APPROK_TEST_MCP_TOKEN", mcpToken)
	ex, err := New("ops", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return ex.(*MCP)
}

func mcpExec(t *testing.T, m *MCP, mode Mode, code string, env map[string]string, timeout time.Duration) (ExecResult, string, error) {
	t.Helper()
	s, err := m.Prepare(context.Background(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	res, err := s.Exec(context.Background(), ExecRequest{Mode: mode, Part: "p", Language: MCPLanguage, Code: code, Env: env, Timeout: timeout}, &log)
	return res, log.String(), err
}

func toolCalls(s *mcpfake.Server) []string {
	var out []string
	for _, c := range s.Calls() {
		out = append(out, c.Tool)
	}
	return out
}

func TestMCPConfigValidation(t *testing.T) {
	t.Setenv("APPROK_TEST_MCP_TOKEN", mcpToken)
	good := mcpConfig("https://ops.internal:8443")
	if _, err := New("ops", good, Options{}); err != nil {
		t.Fatalf("good config refused: %v", err)
	}
	tests := map[string]struct {
		edit func(c *config.Executor)
		want string
	}{
		"no url":           {func(c *config.Executor) { c.URL = "" }, "url must be"},
		"ftp":              {func(c *config.Executor) { c.URL = "ftp://x/mcp" }, "scheme must be http or https"},
		"no host":          {func(c *config.Executor) { c.URL = "https:///mcp" }, "url needs a host"},
		"credentials":      {func(c *config.Executor) { c.URL = "https://u:p@x/mcp" }, "must not contain credentials"},
		"query":            {func(c *config.Executor) { c.URL = "https://x/mcp?a=1" }, "must not contain credentials, a query"},
		"placeholder":      {func(c *config.Executor) { c.URL = "https://x/${server}" }, "must not contain placeholders"},
		"tls on http":      {func(c *config.Executor) { c.URL = "http://x/mcp"; c.TLS.CAFile = "/ca.pem" }, "tls needs an https url"},
		"no calls":         {func(c *config.Executor) { c.Calls = nil }, "needs at least one entry in calls"},
		"big limit":        {func(c *config.Executor) { c.MaxResponseBytes = 2 << 20 }, "max_response_bytes must be between"},
		"session header":   {func(c *config.Executor) { c.Headers["Mcp-Session-Id"] = config.HTTPHeader{Value: "x"} }, "is set by the MCP transport"},
		"host header":      {func(c *config.Executor) { c.Headers["Host"] = config.HTTPHeader{Value: "x"} }, "is set by approk"},
		"inline and env":   {func(c *config.Executor) { c.Headers["X-A"] = config.HTTPHeader{Value: "a", Env: "B"} }, "set exactly one of value, env and file"},
		"header template":  {func(c *config.Executor) { c.Headers["X-A"] = config.HTTPHeader{Value: "${reason}"} }, "cannot contain placeholders"},
		"call name":        {func(c *config.Executor) { c.Calls["Bad Name"] = config.MCPCall{Tool: "x"} }, `invalid call name "Bad Name"`},
		"no tool":          {func(c *config.Executor) { c.Calls["x"] = config.MCPCall{} }, "calls.x: tool must be a tool name"},
		"tool name":        {func(c *config.Executor) { c.Calls["x"] = config.MCPCall{Tool: "rm -rf"} }, "calls.x: tool must be a tool name"},
		"tool placeholder": {func(c *config.Executor) { c.Calls["x"] = config.MCPCall{Tool: "${tool}"} }, "calls.x: tool must be a tool name"},
		"args not a map":   {func(c *config.Executor) { c.Calls["x"] = config.MCPCall{Tool: "t", Arguments: []any{"a"}} }, "must be a map of argument names"},
		"arg name template": {func(c *config.Executor) {
			c.Calls["x"] = config.MCPCall{Tool: "t", Arguments: map[string]any{"${k}": "v"}}
		}, "argument names must be fixed"},
		"nested arg name": {func(c *config.Executor) {
			c.Calls["x"] = config.MCPCall{Tool: "t", Arguments: map[string]any{"a": map[string]any{"${k}": 1}}}
		}, "argument names must be fixed"},
		"bad placeholder": {func(c *config.Executor) {
			c.Calls["x"] = config.MCPCall{Tool: "t", Arguments: map[string]any{"a": "${Bad}"}}
		}, "invalid placeholder ${Bad}"},
		"unterminated": {func(c *config.Executor) {
			c.Calls["x"] = config.MCPCall{Tool: "t", Arguments: map[string]any{"a": "${a"}}
		}, "unterminated placeholder"},
		"text template": {func(c *config.Executor) {
			c.Calls["x"] = config.MCPCall{Tool: "t", Expect: config.MCPExpect{TextContains: "${a}"}}
		}, "text_contains: cannot contain placeholders"},
		"json both": {func(c *config.Executor) {
			c.Calls["x"] = config.MCPCall{Tool: "t", Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "a", Exists: true, Equals: 1}}}}
		}, "set exactly one of equals and exists"},
		"json path": {func(c *config.Executor) {
			c.Calls["x"] = config.MCPCall{Tool: "t", Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "a..b", Exists: true}}}}
		}, "empty segment"},
		"probe not read-only": {func(c *config.Executor) { c.Probes = map[string]config.Probe{"p": {Code: "call resume"}} }, `probes.p: call "resume" is not read_only`},
		"probe with params":   {func(c *config.Executor) { c.Probes = map[string]config.Probe{"p": {Code: "call echo"}} }, `probes.p: call "echo" uses parameters`},
	}
	for name, tc := range tests {
		c := mcpConfig("https://ops.internal:8443")
		tc.edit(&c)
		_, err := New("ops", c, Options{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestMCPSecretSources(t *testing.T) {
	c := mcpConfig("https://ops.internal")
	t.Setenv("APPROK_TEST_MCP_TOKEN", "")
	if _, err := New("ops", c, Options{}); err == nil || !strings.Contains(err.Error(), "APPROK_TEST_MCP_TOKEN is empty or not set") {
		t.Fatalf("missing env: %v", err)
	}
	f := filepath.Join(t.TempDir(), "token")
	os.WriteFile(f, []byte(mcpToken+"\n"), 0o600)
	c.Headers["Authorization"] = config.HTTPHeader{File: f, Prefix: "Bearer "}
	ex, err := New("ops", c, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ex.(*MCP).secrets.get("Authorization"); err != nil || got != "Bearer "+mcpToken {
		t.Fatalf("secret from file %q", got)
	}
}

func TestMCPPlanShowsToolAndArgumentsButNoSecrets(t *testing.T) {
	m := newMCPExec(t, mcpConfig("https://ops.internal"))
	plan, err := m.Plan("call pause\n# comment\n\ncall status")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`call tool pause_backups on https://ops.internal/mcp with arguments {"hours":"${hours}","reason":"${reason}"}, headers Authorization: <secret from env APPROK_TEST_MCP_TOKEN>, X-Client: "approk"; expect no tool error, text contains "paused", paused == true`,
		`call tool backup_status on https://ops.internal/mcp with arguments {}, headers Authorization: <secret from env APPROK_TEST_MCP_TOKEN>, X-Client: "approk"; expect no tool error, paused exists (read-only: also called in a dry run)`,
	}
	if !reflect.DeepEqual(plan, want) {
		t.Fatalf("plan\n%q\nwant\n%q", plan, want)
	}
	for code, msg := range map[string]string{
		"":                         "no call",
		"call nope":                `line 1: call "nope" is not configured for executor ops`,
		"call pause extra":         `line 1: expected "call <name>"`,
		"tools/call pause_backups": `line 1: expected "call <name>"`,
	} {
		if _, err := m.Plan(code); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: %v, want %q", code, err, msg)
		}
	}
}

func TestMCPCallMakesTheConfiguredCall(t *testing.T) {
	for _, jsonResp := range []bool{false, true} {
		s := newMCPFake(t, mcpfake.Options{JSONResponse: jsonResp})
		m := newMCPExec(t, mcpConfig(s.URL))
		res, log, err := mcpExec(t, m, ModeRun, "call pause\ncall paused", params("reason", "Disk swap", "hours", "2"), 5*time.Second)
		if err != nil || !res.OK() {
			t.Fatalf("json=%v: %+v %v\n%s", jsonResp, res, err, log)
		}
		calls := s.Calls()
		if len(calls) != 2 || calls[0].Tool != "pause_backups" || calls[1].Tool != "backup_status" {
			t.Fatalf("calls %+v", calls)
		}
		// hours fills a whole placeholder and the schema asks for an integer.
		if !reflect.DeepEqual(calls[0].Args, map[string]any{"reason": "Disk swap", "hours": float64(2)}) {
			t.Fatalf("arguments %#v", calls[0].Args)
		}
		if p, r := s.State(); !p || r != "Disk swap" {
			t.Fatalf("state %v %q", p, r)
		}
		for _, want := range []string{"calling tool pause_backups (call pause)", "result: backups paused", `structured result: {"paused":true}`, `ok: text contains "paused"`, "ok: paused == true", `ok: reason == "Disk swap"`} {
			if !strings.Contains(log, want) {
				t.Errorf("log misses %q:\n%s", want, log)
			}
		}
		for _, r := range s.Requests() {
			if r.Header.Get("Authorization") != "Bearer "+mcpToken || r.Header.Get("X-Client") != "approk" || r.Header.Get("User-Agent") != "approk" {
				t.Errorf("%s request headers %v", r.Method, r.Header)
			}
		}
		if res.Sandbox != m.Isolation() {
			t.Errorf("sandbox %q", res.Sandbox)
		}
	}
}

// The client info names approk and its real version, not a placeholder.
func TestMCPClientInfoCarriesTheVersion(t *testing.T) {
	for _, tc := range []struct{ opt, want string }{{"1.2.3", "1.2.3"}, {"", "dev"}} {
		s := newMCPFake(t, mcpfake.Options{})
		t.Setenv("APPROK_TEST_MCP_TOKEN", mcpToken)
		ex, err := New("ops", mcpConfig(s.URL), Options{Version: tc.opt})
		if err != nil {
			t.Fatal(err)
		}
		m := ex.(*MCP)
		if res, log, err := mcpExec(t, m, ModeRun, "call echo", params("text", "x"), 5*time.Second); err != nil || !res.OK() {
			t.Fatalf("%+v %v\n%s", res, err, log)
		}
		got := s.ClientInfos()
		if len(got) == 0 || got[0].Name != "approk" || got[0].Version != tc.want {
			t.Fatalf("client info for Options.Version %q: %+v, want approk %s", tc.opt, got, tc.want)
		}
	}
}

// Parameter values are data: they fill one string value and cannot add
// arguments, change the tool or expand further placeholders.
func TestMCPParametersAreData(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	m := newMCPExec(t, mcpConfig(s.URL))
	evil := `x", "hours": 24, "extra": "${hours}`
	res, log, err := mcpExec(t, m, ModeRun, "call echo", params("text", evil), 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("%+v %v %s", res, err, log)
	}
	calls := s.Calls()
	if len(calls) != 1 || calls[0].Tool != "echo" || !reflect.DeepEqual(calls[0].Args, map[string]any{"text": evil}) {
		t.Fatalf("calls %#v", calls)
	}
	// A number-looking value stays a string where the schema wants a string,
	// and a value that is not exactly an integer stays a string (and fails
	// the schema) where it wants one.
	if res, _, err := mcpExec(t, m, ModeRun, "call echo", params("text", "42"), 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("number as text: %+v %v", res, err)
	}
	if got := s.Calls()[1].Args["text"]; got != "42" {
		t.Fatalf("text %#v", got)
	}
	for _, hours := range []string{"2.0", "02", "2 ", "1e1", "true", `{"a":1}`} {
		_, _, err := mcpExec(t, m, ModeRun, "call pause", params("reason", "r", "hours", hours), 5*time.Second)
		if err == nil || !strings.Contains(err.Error(), "do not match the input schema of tool pause_backups") {
			t.Errorf("hours %q: %v", hours, err)
		}
	}
	if n := len(s.Calls()); n != 2 {
		t.Fatalf("calls after refused arguments: %d", n)
	}
}

func TestMCPCoerceScalar(t *testing.T) {
	for _, tc := range []struct {
		in    string
		types []string
		want  any
	}{
		{"5", []string{"integer"}, int64(5)},
		{"-5", []string{"integer"}, int64(-5)},
		{"05", []string{"integer"}, "05"},
		{"5", []string{"integer", "string"}, "5"},
		{"2.5", []string{"number"}, 2.5},
		{"NaN", []string{"number"}, "NaN"},
		{"Inf", []string{"number"}, "Inf"},
		{"0x10", []string{"number"}, "0x10"},
		{"true", []string{"boolean"}, true},
		{"True", []string{"boolean"}, "True"},
		{"5", nil, "5"},
		{"5", []string{"object"}, "5"},
	} {
		if got := coerceScalar(tc.in, tc.types); got != tc.want {
			t.Errorf("%q %v: %#v, want %#v", tc.in, tc.types, got, tc.want)
		}
	}
	// Only a whole placeholder is converted.
	got := coerceArgs(map[string]any{"n": "${n}", "m": "n=${n}"}, map[string]any{"n": "3", "m": "n=3"},
		map[string]any{"properties": map[string]any{"n": map[string]any{"type": "integer"}, "m": map[string]any{"type": "integer"}}})
	if !reflect.DeepEqual(got, map[string]any{"n": int64(3), "m": "n=3"}) {
		t.Fatalf("coerceArgs %#v", got)
	}
}

// Every call is checked against the tool list before the first is made.
func TestMCPSchemaMismatchIsRefusedBeforeAnyCall(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	m := newMCPExec(t, mcpConfig(s.URL))
	long := strings.Repeat("a", 121)
	for name, tc := range map[string]struct {
		code string
		env  map[string]string
		want string
	}{
		"too long":       {"call status\ncall pause", params("reason", long, "hours", "1"), "do not match the input schema of tool pause_backups"},
		"out of range":   {"call status\ncall pause", params("reason", "r", "hours", "25"), "do not match the input schema"},
		"missing param":  {"call status\ncall pause", params("reason", "r"), "parameter hours is not set"},
		"missing tool":   {"call status\ncall missing", nil, "the server does not offer tool no_such_tool; nothing called"},
		"missing in dry": {"call missing", nil, "does not offer tool no_such_tool"},
	} {
		mode := ModeRun
		if name == "missing in dry" {
			mode = ModeDryRun
		}
		_, _, err := mcpExec(t, m, mode, tc.code, tc.env, 5*time.Second)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if c := s.Calls(); len(c) != 0 {
		t.Fatalf("tools called: %+v", c)
	}
}

func TestMCPExpectations(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	c := mcpConfig(s.URL)
	c.Calls["echo-json"] = config.MCPCall{Tool: "echo", ReadOnly: true, Arguments: map[string]any{"text": "${text}"},
		Expect: config.MCPExpect{JSON: []config.HTTPJSONCheck{{Path: "a.b", Equals: 1}}}}
	c.Calls["text"] = config.MCPCall{Tool: "echo", ReadOnly: true, Arguments: map[string]any{"text": "${text}"},
		Expect: config.MCPExpect{TextContains: "done"}}
	m := newMCPExec(t, c)
	for name, tc := range map[string]struct {
		code string
		env  map[string]string
		exit int
		log  string
	}{
		"tool error":       {"call fail", nil, 1, "failed: tool fail reported an error"},
		"stops at failure": {"call fail\ncall resume", nil, 1, "result: boom"},
		"json from text":   {"call echo-json", params("text", `{"a":{"b":1}}`), 0, "ok: a.b == 1"},
		"json mismatch":    {"call echo-json", params("text", `{"a":{"b":2}}`), 1, "failed: a.b is 2; expected 1"},
		"json missing":     {"call echo-json", params("text", `{"a":{}}`), 1, "failed: a.b does not exist; expected 1"},
		"no json":          {"call echo-json", params("text", "plain"), 1, "its text is not a JSON document"},
		"text ok":          {"call text", params("text", "all done"), 0, `ok: text contains "done"`},
		"text missing":     {"call text", params("text", "nothing"), 1, `failed: text does not contain "done"`},
		"equals param":     {"call paused", params("reason", "x"), 1, "failed: paused is false; expected true"},
	} {
		res, log, err := mcpExec(t, m, ModeRun, tc.code, tc.env, 5*time.Second)
		if err != nil || res.ExitCode != tc.exit || !strings.Contains(log, tc.log) {
			t.Errorf("%s: %+v %v\n%s", name, res, err, log)
		}
	}
	for _, call := range s.Calls() {
		if call.Tool == "resume_backups" {
			t.Fatal("a call ran after a failed one")
		}
	}
}

func TestMCPResponseSizeLimit(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	c := mcpConfig(s.URL)
	c.MaxResponseBytes = 8 << 10
	m := newMCPExec(t, c)
	s.SetBigText(1 << 10)
	if res, log, err := mcpExec(t, m, ModeRun, "call big", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("small: %+v %v %s", res, err, log)
	}
	s.SetBigText(64 << 10)
	if _, _, err := mcpExec(t, m, ModeRun, "call big", nil, 5*time.Second); err == nil {
		t.Fatal("a result over max_response_bytes was accepted")
	}
	// The limit applies to the tool list as well.
	c.MaxResponseBytes = 256
	m = newMCPExec(t, c)
	if _, _, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err == nil {
		t.Fatal("a tool list over max_response_bytes was accepted")
	}
}

func TestLimitedBody(t *testing.T) {
	read := func(body string, limit int64) (string, error) {
		b, err := io.ReadAll(&limitedBody{rc: io.NopCloser(strings.NewReader(body)), left: limit})
		return string(b), err
	}
	if got, err := read("12345", 5); err != nil || got != "12345" {
		t.Fatalf("exactly the limit: %q %v", got, err)
	}
	if _, err := read("123456", 5); !errors.Is(err, errTooLarge) {
		t.Fatalf("over the limit: %v", err)
	}
}

func TestMCPRefusesRedirectsAndOtherOrigins(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	var other atomic.Int32
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		other.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(away.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, s.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	m := newMCPExec(t, mcpConfig(redirect.URL))
	if _, _, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err == nil || !strings.Contains(err.Error(), "redirect refused") {
		t.Fatalf("redirect: %v", err)
	}
	if n := len(s.Requests()); n != 0 {
		t.Fatalf("the redirect target got %d requests", n)
	}
	// The transport itself only talks to the configured endpoint.
	m = newMCPExec(t, mcpConfig(s.URL))
	for _, u := range []string{away.URL + "/mcp", s.URL + "/other", strings.Replace(s.URL, "http://", "https://", 1) + "/mcp"} {
		req, _ := http.NewRequest(http.MethodPost, u, nil)
		if _, err := m.client.Do(req); err == nil || !strings.Contains(err.Error(), "not the configured endpoint") {
			t.Errorf("%s: %v", u, err)
		}
	}
	if other.Load() != 0 || len(s.Requests()) != 0 {
		t.Fatalf("requests reached another target: %d %+v", other.Load(), s.Requests())
	}
}

func TestMCPWrongTokenFails(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	m := newMCPExec(t, mcpConfig(s.URL))
	s.Token = "another"
	_, _, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second)
	if err == nil || strings.Contains(err.Error(), mcpToken) {
		t.Fatalf("unauthorized: %v", err)
	}
}

func TestMCPDryRunCallsOnlyReadOnlyTools(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	m := newMCPExec(t, mcpConfig(s.URL))
	res, log, err := mcpExec(t, m, ModeDryRun, "call pause\ncall status", params("reason", "r", "hours", "3"), 5*time.Second)
	if err != nil || !res.OK() {
		t.Fatalf("%+v %v %s", res, err, log)
	}
	if got := toolCalls(s); !reflect.DeepEqual(got, []string{"backup_status"}) {
		t.Fatalf("dry run called %q", got)
	}
	if !strings.Contains(log, "would call tool pause_backups (call pause); the arguments match its input schema; nothing called in a dry run") {
		t.Fatalf("log %s", log)
	}
	// The schema check also runs in a dry run.
	if _, _, err := mcpExec(t, m, ModeDryRun, "call pause", params("reason", "", "hours", "3"), 5*time.Second); err == nil {
		t.Fatal("dry run accepted arguments that do not match the schema")
	}
}

// `read_only` is enforced as far as the protocol allows. A call
// configured read_only is refused, before anything is called, when the
// server does not mark its tool read-only (annotation absent or false).
func TestMCPRefusesReadOnlyCallsOnToolsThatAreNotMarkedReadOnly(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	c := mcpConfig(s.URL)
	c.Calls["resume-ro"] = config.MCPCall{Tool: "resume_backups", ReadOnly: true}
	m := newMCPExec(t, c)
	want := "call resume-ro is configured read_only, but the server does not mark tool resume_backups as read-only (readOnlyHint); nothing called"
	for _, mode := range []Mode{ModeRun, ModeDryRun, ModeTest} {
		res, _, err := mcpExec(t, m, mode, "call status\ncall resume-ro", nil, 5*time.Second)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("mode %v: %+v %v", mode, res, err)
		}
	}
	if got := toolCalls(s); len(got) != 0 {
		t.Fatalf("a refused script called %q (the check comes before the first call)", got)
	}
	// A call that is not configured read_only may use any tool, and a tool that is marked works.
	if _, _, err := mcpExec(t, m, ModeRun, "call status\ncall resume", nil, 5*time.Second); err != nil {
		t.Fatalf("allowed calls refused: %v", err)
	}
	// The request-time check says the same, with the server reachable.
	_, err := m.CheckCalls(context.Background(), "call resume-ro", nil)
	if err == nil || !strings.Contains(err.Error(), "executor ops: call resume-ro is configured read_only, but the server does not mark tool resume_backups as read-only") {
		t.Fatalf("CheckCalls: %v", err)
	}
}

// A tool whose annotations say readOnlyHint false is refused like one
// without annotations.
func TestMCPReadOnlyHintFalseIsRefused(t *testing.T) {
	m := newMCPExec(t, mcpConfig("https://ops.internal"))
	m.calls["resume-ro"] = config.MCPCall{Tool: "resume_backups", ReadOnly: true}
	for name, tool := range map[string]*mcpsdk.Tool{
		"no annotations": {Name: "resume_backups"},
		"hint false":     {Name: "resume_backups", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: false}},
	} {
		if err := m.checkReadOnly("resume-ro", tool); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := m.checkReadOnly("resume-ro", &mcpsdk.Tool{Name: "resume_backups", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}}); err != nil {
		t.Errorf("marked tool refused: %v", err)
	}
	if err := m.checkReadOnly("resume", &mcpsdk.Tool{Name: "resume_backups"}); err != nil {
		t.Errorf("a call that is not read_only needs no hint: %v", err)
	}
}

func TestMCPTimeoutAndCancel(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	m := newMCPExec(t, mcpConfig(s.URL))
	res, log, err := mcpExec(t, m, ModeRun, "call slow", nil, 300*time.Millisecond)
	if err != nil || !res.TimedOut || res.ExitCode != -1 || !strings.Contains(log, "approk stopped waiting for tool call slow") {
		t.Fatalf("timeout: %+v %v %s", res, err, log)
	}
	sess, _ := m.Prepare(context.Background(), "run1")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	res, err = sess.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: MCPLanguage, Code: "call slow"}, io.Discard)
	if err != nil || !res.Canceled {
		t.Fatalf("cancel: %+v %v", res, err)
	}
	// A server that never answers times out while connecting, and a stopped
	// part does not wait for the session to end.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	m = newMCPExec(t, mcpConfig("http://"+ln.Addr().String()))
	start := time.Now()
	res, log, err = mcpExec(t, m, ModeRun, "call status", nil, 300*time.Millisecond)
	if err != nil || !res.TimedOut || !strings.Contains(log, "approk stopped waiting for the MCP server") {
		t.Fatalf("no answer: %+v %v %s", res, err, log)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("stopping took %s", d)
	}
}

// A server that echoes the token does not get it into the run log.
func TestMCPLogMasksSecrets(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	m := newMCPExec(t, mcpConfig(s.URL))
	_, log, err := mcpExec(t, m, ModeRun, "call whoami", nil, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log, mcpToken) || !strings.Contains(log, "you are [secret]") {
		t.Fatalf("log %s", log)
	}
}

func TestMCPIgnoresProxyEnvironment(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	m := newMCPExec(t, mcpConfig(s.URL))
	if res, log, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("%+v %v %s", res, err, log)
	}
}

func TestMCPVerifiesTLS(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{TLS: true})
	m := newMCPExec(t, mcpConfig(s.URL))
	if _, _, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("unknown CA accepted: %v", err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600)
	c := mcpConfig(s.URL)
	c.TLS.CAFile = ca
	m = newMCPExec(t, c)
	if res, log, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("with ca_file: %+v %v %s", res, err, log)
	}
}

func TestMCPIsolationCoversTheConfig(t *testing.T) {
	base := mcpConfig("https://ops.internal")
	iso := newMCPExec(t, base).Isolation()
	if !strings.HasPrefix(iso, "MCP server at https://ops.internal/mcp, allowlist ") {
		t.Fatalf("isolation %q", iso)
	}
	changes := map[string]func(c *config.Executor){
		"url":  func(c *config.Executor) { c.URL = "https://ops.internal/mcp2" },
		"tool": func(c *config.Executor) { c.Calls["resume"] = config.MCPCall{Tool: "pause_backups"} },
		"arguments": func(c *config.Executor) {
			c.Calls["resume"] = config.MCPCall{Tool: "resume_backups", Arguments: map[string]any{"a": 1}}
		},
		"read_only": func(c *config.Executor) { c.Calls["resume"] = config.MCPCall{Tool: "resume_backups", ReadOnly: true} },
		"expect": func(c *config.Executor) {
			c.Calls["resume"] = config.MCPCall{Tool: "resume_backups", Expect: config.MCPExpect{TextContains: "x"}}
		},
		"new call":   func(c *config.Executor) { c.Calls["extra"] = config.MCPCall{Tool: "x"} },
		"header":     func(c *config.Executor) { c.Headers["X-Client"] = config.HTTPHeader{Value: "other"} },
		"secret ref": func(c *config.Executor) { c.Headers["Authorization"] = config.HTTPHeader{Env: "APPROK_TEST_MCP_TOKEN"} },
		"size":       func(c *config.Executor) { c.MaxResponseBytes = 1000 },
		"tls":        func(c *config.Executor) { c.TLS.CAFile = writeTestCA(t) },
	}
	for name, edit := range changes {
		c := mcpConfig("https://ops.internal")
		edit(&c)
		if got := newMCPExec(t, c).Isolation(); got == iso {
			t.Errorf("%s: isolation unchanged", name)
		}
	}
	// Rotating the secret value is not a change.
	t.Setenv("APPROK_TEST_MCP_TOKEN", "rotated-token")
	ex, err := New("ops", base, Options{})
	if err != nil || ex.(*MCP).Isolation() != iso {
		t.Fatalf("rotated secret changed the isolation: %v", err)
	}
	if strings.Contains(iso, mcpToken) {
		t.Fatal("isolation shows the secret")
	}
}

func writeTestCA(t *testing.T) string {
	t.Helper()
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600)
	return ca
}

func TestMCPSessionHasNoValues(t *testing.T) {
	m := newMCPExec(t, mcpConfig("https://ops.internal"))
	s, err := m.Prepare(context.Background(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(context.Background(), "files/a.txt", []byte("x")); err != nil {
		t.Errorf("files: %v", err)
	}
	if err := s.Put(context.Background(), "in/x", []byte("x")); err == nil {
		t.Error("inputs accepted")
	}
	if _, err := s.Get(context.Background(), "out/x", 10); err == nil {
		t.Error("outputs offered")
	}
	if s.Workdir() != "" || s.Close(context.Background(), true) != nil {
		t.Error("workdir or close")
	}
	if _, err := m.Prepare(context.Background(), "../x"); err == nil {
		t.Error("bad run id accepted")
	}
	if _, err := s.Exec(context.Background(), ExecRequest{Mode: ModeRun, Language: "bash", Code: "call status"}, io.Discard); err == nil {
		t.Error("language bash accepted")
	}
	if running, _, err := m.Status(context.Background(), "run1"); running || err != nil {
		t.Error("status")
	}
}

func TestMCPProbeChecks(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	c := mcpConfig(s.URL)
	c.Probes = map[string]config.Probe{"backups": {Code: "call status"}}
	m := newMCPExec(t, c)
	if err := m.CheckReadOnly("call status\ncall big"); err != nil {
		t.Fatal(err)
	}
	for code, want := range map[string]string{
		"call pause-fixed": `call "pause-fixed" is not read_only`,
		"call paused":      `call "paused" uses parameters`,
		"call nope":        "not configured",
	} {
		if err := m.CheckReadOnly(code); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", code, err, want)
		}
	}
	if res, log, err := mcpExec(t, m, ModeTest, "call status", nil, 5*time.Second); err != nil || !res.OK() {
		t.Fatalf("probe run: %+v %v %s", res, err, log)
	}
}

func TestMCPParams(t *testing.T) {
	m := newMCPExec(t, mcpConfig("https://ops.internal"))
	if got := m.Params("call pause\ncall paused\ncall status"); !reflect.DeepEqual(got, []string{"hours", "reason"}) {
		t.Fatalf("params %q", got)
	}
	if got := m.Params("call nope"); got != nil {
		t.Fatalf("params of bad code %q", got)
	}
}

func TestMCPCheckCalls(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	m := newMCPExec(t, mcpConfig(s.URL))
	ctx := context.Background()
	if w, err := m.CheckCalls(ctx, "call pause\ncall status", params("reason", "r", "hours", "4")); w != "" || err != nil {
		t.Fatalf("good: %q %v", w, err)
	}
	for name, tc := range map[string]struct {
		code string
		env  map[string]string
		want string
	}{
		"schema":  {"call pause", params("reason", "r", "hours", "0"), "do not match the input schema of tool pause_backups"},
		"missing": {"call missing", nil, "the server does not offer tool no_such_tool"},
		"code":    {"call nope", nil, "not configured"},
	} {
		if w, err := m.CheckCalls(ctx, tc.code, tc.env); w != "" || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %q %v, want %q", name, w, err, tc.want)
		}
	}
	if c := s.Calls(); len(c) != 0 {
		t.Fatalf("CheckCalls called tools: %+v", c)
	}
	// An unreachable server is a warning, not a refusal.
	down := mcpConfig("http://127.0.0.1:1")
	md := newMCPExec(t, down)
	w, err := md.CheckCalls(ctx, "call status", nil)
	if err != nil || !strings.Contains(w, "executor ops: tool schemas not checked") {
		t.Fatalf("unreachable: %q %v", w, err)
	}
}

// Schemas that approk cannot check refuse the call.
func TestMCPUncheckableSchemas(t *testing.T) {
	m := newMCPExec(t, mcpConfig("https://ops.internal"))
	env := params("reason", "r", "hours", "2")
	if _, err := m.arguments("pause", env, &mcpsdk.Tool{Name: "pause_backups"}); err == nil || !strings.Contains(err.Error(), "has no input schema") {
		t.Errorf("no schema: %v", err)
	}
	remote := map[string]any{"type": "object", "properties": map[string]any{"reason": map[string]any{"$ref": "https://schemas.example/reason.json"}}}
	if _, err := m.arguments("pause", env, &mcpsdk.Tool{Name: "pause_backups", InputSchema: remote}); err == nil || !strings.Contains(err.Error(), "cannot use the schema") {
		t.Errorf("remote ref: %v", err)
	}
	ok := map[string]any{"type": "object", "properties": map[string]any{"hours": map[string]any{"type": "integer"}}}
	args, err := m.arguments("pause", env, &mcpsdk.Tool{Name: "pause_backups", InputSchema: ok})
	if err != nil || args["hours"] != float64(2) || args["reason"] != "r" {
		t.Errorf("plain schema: %#v %v", args, err)
	}
}

// hangingServer accepts connections and never answers them. accepted
// returns how many checks started before the call, counted as their
// server/discover requests: it dials a marker connection and waits until the
// accept loop reaches it (the loop accepts in order) and until the requests
// of all earlier connections are read. Other requests do not count: after a
// timeout the client still sends notifications/cancelled on a connection of
// its own, after the call returned.
func hangingServer(t *testing.T) (url string, accepted func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	var conns []net.Conn
	var reading []chan struct{} // closed once a connection's request is read
	var mu sync.Mutex
	markers := map[string]chan struct{}{} // by the address of the dialing side
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if seen, ok := markers[c.RemoteAddr().String()]; ok {
				delete(markers, c.RemoteAddr().String())
				c.Close()
				close(seen)
			} else {
				conns = append(conns, c)
				read := make(chan struct{})
				reading = append(reading, read)
				go func() {
					defer close(read)
					r, err := http.ReadRequest(bufio.NewReader(c))
					if err != nil {
						return
					}
					var msg struct {
						Method string `json:"method"`
					}
					if json.NewDecoder(r.Body).Decode(&msg) == nil && msg.Method == "server/discover" {
						n.Add(1)
					}
				}()
			}
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	return "http://" + ln.Addr().String(), func() int {
		t.Helper()
		seen := make(chan struct{})
		// The loop must not look up the marker before it is registered.
		mu.Lock()
		c, err := net.DialTimeout("tcp", ln.Addr().String(), 5*time.Second)
		if err == nil {
			markers[c.LocalAddr().String()] = seen
		}
		mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		timeout := time.After(5 * time.Second)
		select {
		case <-seen:
		case <-timeout:
			t.Fatal("the server did not accept the marker connection")
		}
		mu.Lock()
		pending := slices.Clone(reading)
		mu.Unlock()
		for _, read := range pending {
			select {
			case <-read:
			case <-timeout:
				t.Fatal("a connection to the server sent no request")
			}
		}
		return int(n.Load())
	}
}

// A server that is down or hangs must not hold up a request for
// the whole check budget. The check stops after its own short timeout, and
// the next requests skip it for a while. The check before each call stays.
func TestMCPRequestCheckIsShortAndSkippedWhileTheServerIsDown(t *testing.T) {
	base, accepted := hangingServer(t)
	m := newMCPExec(t, mcpConfig(base))
	if m.checkTimeout > 5*time.Second || m.checkTimeout <= 0 {
		t.Fatalf("the default check timeout is %v, want a few seconds at most", m.checkTimeout)
	}
	m.checkTimeout, m.downFor = 300*time.Millisecond, time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	start := time.Now()
	w, err := m.CheckCalls(ctx, "call status", nil)
	if err != nil || !strings.Contains(w, "executor ops: tool schemas not checked") {
		t.Fatalf("hanging server: %q %v", w, err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the check took %v although its timeout is 300ms", d)
	}
	first := accepted()
	if first == 0 {
		t.Fatal("the first check did not try the server")
	}

	// While the server counts as down, the next requests do not connect at all.
	start = time.Now()
	w, err = m.CheckCalls(ctx, "call status", nil)
	if err != nil || !strings.Contains(w, "tool schemas not checked") || !strings.Contains(w, "checked before each call") {
		t.Fatalf("skipped check: %q %v", w, err)
	}
	if d := time.Since(start); d > 100*time.Millisecond || accepted() != first {
		t.Fatalf("the skipped check took %v and made %d new connections", d, accepted()-first)
	}
	// The warning never carries a secret.
	if strings.Contains(w, mcpToken) {
		t.Fatalf("warning: %q", w)
	}
	// Code that does not parse is still refused while the server is down.
	if _, err := m.CheckCalls(ctx, "call nope", nil); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("bad code while down: %v", err)
	}

	// When the pause is over and the server answers again, the check works at once.
	s := newMCPFake(t, mcpfake.Options{})
	m2 := newMCPExec(t, mcpConfig(s.URL))
	m2.downUntil = time.Now().Add(-time.Second)
	if w, err := m2.CheckCalls(ctx, "call status", nil); err != nil || w != "" {
		t.Fatalf("after the pause: %q %v", w, err)
	}
	m2.mu.Lock()
	cleared := m2.downUntil.IsZero()
	m2.mu.Unlock()
	if !cleared {
		t.Fatal("a successful check must end the pause")
	}
}

// The token file of an MCP alias is read again when it changes.
func TestMCPSecretFileIsReadAgainWhenItChanges(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	f := filepath.Join(t.TempDir(), "token")
	os.WriteFile(f, []byte(mcpToken+"\n"), 0o600)
	c := mcpConfig(s.URL)
	c.Headers["Authorization"] = config.HTTPHeader{File: f, Prefix: "Bearer "}
	m := newMCPExec(t, c)
	if _, log, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err != nil {
		t.Fatalf("first: %v %s", err, log)
	}

	// The server now wants another token. Before the file changes, the old one is refused.
	s.SetToken("rotated-mcp-token-9")
	if _, _, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err == nil {
		t.Fatal("the server accepted the old token")
	}
	os.WriteFile(f, []byte("rotated-mcp-token-9\n"), 0o600)
	future := time.Now().Add(2 * time.Second)
	os.Chtimes(f, future, future)
	if _, log, err := mcpExec(t, m, ModeRun, "call status\ncall whoami", nil, 5*time.Second); err != nil || strings.Contains(log, "rotated-mcp-token-9") || !strings.Contains(log, "[secret]") {
		t.Fatalf("after rotation: %v %s", err, log)
	}
	// The request-time check uses the new token as well.
	if w, err := m.CheckCalls(context.Background(), "call status", nil); err != nil || w != "" {
		t.Fatalf("CheckCalls: %q %v", w, err)
	}
	// The earlier token stays masked.
	os.WriteFile(f, []byte("rotated-again-mcp-token-10\n"), 0o600)
	later := future.Add(2 * time.Second)
	os.Chtimes(f, later, later)
	s.SetToken("rotated-again-mcp-token-10")
	if _, log, err := mcpExec(t, m, ModeRun, "call whoami", nil, 5*time.Second); err != nil || strings.Contains(log, "rotated-again-mcp-token-10") || strings.Contains(log, mcpToken) {
		t.Fatalf("second rotation: %v %s", err, log)
	}
	// An unreadable file fails the call without the old token being used.
	os.Remove(f)
	if _, _, err := mcpExec(t, m, ModeRun, "call status", nil, 5*time.Second); err == nil || !strings.Contains(err.Error(), "cannot read file") {
		t.Fatalf("removed file: %v", err)
	}
}

// The pause after a failed request check only skips that advisory check. The check before every
// call does not know about it: a run that starts while the pause is on still refuses what the
// request check would have refused, before anything is called.
func TestMCPRunStillChecksEverythingWhileTheRequestCheckIsPaused(t *testing.T) {
	s := newMCPFake(t, mcpfake.Options{})
	c := mcpConfig(s.URL)
	c.Calls["resume-ro"] = config.MCPCall{Tool: "resume_backups", ReadOnly: true}
	m := newMCPExec(t, c)
	m.mu.Lock()
	m.downUntil = time.Now().Add(time.Hour)
	m.mu.Unlock()

	w, err := m.CheckCalls(context.Background(), "call resume-ro", nil)
	if err != nil || !strings.Contains(w, "tool schemas not checked") {
		t.Fatalf("the paused request check should only warn: %q %v", w, err)
	}
	for _, mode := range []Mode{ModeRun, ModeDryRun, ModeTest} {
		if _, _, err := mcpExec(t, m, mode, "call status\ncall resume-ro", nil, 5*time.Second); err == nil || !strings.Contains(err.Error(), "nothing called") {
			t.Fatalf("mode %v: a read_only call on an unmarked tool was not refused: %v", mode, err)
		}
	}
	if got := toolCalls(s); len(got) != 0 {
		t.Fatalf("a refused script called %q", got)
	}
}
