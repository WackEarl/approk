package executor

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/config"
)

func init() { Register("mcp", newMCP) }

// MCPLanguage is the code language of the mcp executor: one
// "call <name>" per line, naming a configured tool call.
const MCPLanguage = "mcp"

const (
	// A tool list with schemas is larger than a typical API answer.
	mcpDefaultMaxResponse = 256 << 10
	// mcpMaxToolPages bounds the pages of tools/list approk reads.
	mcpMaxToolPages = 20
	// mcpCheckTimeout bounds the schema check that runs when a run is
	// requested. The check is only advisory (it runs again before each
	// call), so a server that does not answer must not hold up a request.
	mcpCheckTimeout = 4 * time.Second
	// mcpDownFor is how long after a failed check the next requests skip
	// it and only warn, so a server that is down delays one request, not
	// every one.
	mcpDownFor = 30 * time.Second
)

var (
	// mcpToolNameRE follows the MCP tool name rules.
	mcpToolNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	// The MCP transport sets these headers itself.
	mcpDeniedHeaders = map[string]bool{
		"Accept": true, "Content-Type": true, "Mcp-Session-Id": true, "Mcp-Protocol-Version": true,
		"Last-Event-Id": true,
	}
)

// MCP calls tools that the alias configuration defines on one MCP server
// (Streamable HTTP) and checks the results. Action parameters can only
// fill ${name} placeholders in string values of the arguments; they cannot
// pick another server, tool or argument name. approk is only a client
// here: it offers the server no sampling, roots or elicitation, so nothing
// can be approved or asked over this connection.
type MCP struct {
	alias     string
	endpoint  *url.URL
	client    *http.Client
	headers   map[string]config.HTTPHeader
	calls     map[string]config.MCPCall
	secrets   *secretSet // header name -> value; files are re-read when they change
	maxResp   int
	isolation string
	version   string // approk's version, sent as the client version

	// checkTimeout and downFor are fields so tests can shorten them.
	checkTimeout time.Duration
	downFor      time.Duration
	mu           sync.Mutex
	downUntil    time.Time // the check is skipped until then
}

func newMCP(alias string, c config.Executor, opts Options) (Executor, error) {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	u, err := url.Parse(c.URL)
	switch {
	case c.URL == "" || err != nil:
		bad("url must be http://host[:port]/path or https://host[:port]/path")
	case u.Scheme != "http" && u.Scheme != "https":
		bad("url scheme must be http or https")
	case u.Host == "" || u.Hostname() == "":
		bad("url needs a host")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery:
		bad("url must not contain credentials, a query or a fragment")
	case strings.Contains(c.URL, "${"):
		bad("url must not contain placeholders")
	}
	if u != nil && u.Scheme == "http" && c.TLS.Enabled() {
		bad("tls needs an https url")
	}
	if len(c.Calls) == 0 {
		bad("needs at least one entry in calls")
	}
	if c.MaxResponseBytes < 0 || c.MaxResponseBytes > httpMaxResponse {
		bad("max_response_bytes must be between 0 (default %d) and %d", mcpDefaultMaxResponse, httpMaxResponse)
	}
	checkHeaders("headers", c.Headers, bad)
	for name := range c.Headers {
		if mcpDeniedHeaders[http.CanonicalHeaderKey(name)] {
			bad("headers: header %s is set by the MCP transport", name)
		}
	}
	for name, call := range c.Calls {
		checkMCPCall(name, call, bad)
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, fmt.Errorf("executor %s: %s", alias, strings.Join(problems, "; "))
	}
	m := &MCP{
		alias: alias, endpoint: u, headers: c.Headers, calls: c.Calls,
		maxResp: c.MaxResponseBytes, secrets: newSecretSet(), version: cmp.Or(opts.Version, "dev"),
		checkTimeout: mcpCheckTimeout, downFor: mcpDownFor,
	}
	if m.maxResp == 0 {
		m.maxResp = mcpDefaultMaxResponse
	}
	// Secrets are read at startup (an unreadable source stops the start) and
	// again when a file changes; errors name the source, never a value.
	for k, hd := range c.Headers {
		if err := m.secrets.add(k, hd); err != nil {
			return nil, fmt.Errorf("executor %s: header %s: %w", alias, k, err)
		}
	}
	timeout := c.ConnectTimeout.D()
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	dialer := &net.Dialer{Timeout: timeout}
	tr := &http.Transport{
		Proxy:                  nil, // never route through HTTP_PROXY
		DialContext:            dialer.DialContext,
		TLSHandshakeTimeout:    timeout,
		IdleConnTimeout:        30 * time.Second,
		MaxIdleConnsPerHost:    2,
		MaxResponseHeaderBytes: httpMaxHeaderBytes,
	}
	if u.Scheme == "https" {
		tc, err := dockerTLS(c.TLS)
		if err != nil {
			return nil, fmt.Errorf("executor %s: tls: %w", alias, err)
		}
		tr.TLSClientConfig = tc
	}
	m.client = &http.Client{
		Transport: &mcpTransport{m: m, next: tr},
		// Redirects are never followed: the configured URL is the endpoint.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirect refused (configure the final endpoint as url)")
		},
	}
	m.isolation = m.describeConfig(c)
	var pp []string
	for _, name := range slices.Sorted(maps.Keys(c.Probes)) {
		if err := m.CheckReadOnly(c.Probes[name].Code); err != nil {
			pp = append(pp, fmt.Sprintf("probes.%s: %v", name, err))
		}
	}
	if len(pp) > 0 {
		return nil, fmt.Errorf("executor %s: %s", alias, strings.Join(pp, "; "))
	}
	return m, nil
}

func checkMCPCall(name string, c config.MCPCall, bad func(string, ...any)) {
	label := "calls." + name
	if !commandNameRE.MatchString(name) {
		bad("calls: invalid call name %q", name)
	}
	if !mcpToolNameRE.MatchString(c.Tool) {
		bad("%s: tool must be a tool name (1 to 128 of A-Z, a-z, 0-9, _, - and .)", label)
	}
	if c.Arguments != nil {
		if _, ok := c.Arguments.(map[string]any); !ok {
			bad("%s.arguments: must be a map of argument names to values", label)
		}
	}
	checkArgKeys(label+".arguments", c.Arguments, bad)
	walkJSON(c.Arguments, func(s string) { checkTemplate(label+".arguments", s, bad) })
	if _, err := json.Marshal(c.Arguments); err != nil {
		bad("%s.arguments: not representable as JSON", label)
	}
	if strings.Contains(c.Expect.TextContains, "${") {
		bad("%s.expect.text_contains: cannot contain placeholders", label)
	}
	for i, ck := range c.Expect.JSON {
		if _, err := parseJSONPath(ck.Path); err != nil {
			bad("%s.expect.json[%d]: %v", label, i, err)
		}
		if ck.Exists == (ck.Equals != nil) {
			bad("%s.expect.json[%d]: set exactly one of equals and exists", label, i)
		}
		walkJSON(ck.Equals, func(s string) { checkTemplate(fmt.Sprintf("%s.expect.json[%d]", label, i), s, bad) })
		if _, err := json.Marshal(ck.Equals); err != nil {
			bad("%s.expect.json[%d]: equals not representable as JSON", label, i)
		}
	}
}

// checkArgKeys refuses placeholders in argument names: parameters are data
// and never choose which argument they fill.
func checkArgKeys(label string, v any, bad func(string, ...any)) {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if k == "" || strings.Contains(k, "${") {
				bad("%s: argument names must be fixed and non-empty", label)
			}
			checkArgKeys(label, x, bad)
		}
	case []any:
		for _, x := range t {
			checkArgKeys(label, x, bad)
		}
	}
}

// CheckReadOnly implements ReadOnlyChecker: a probe may only make calls
// that are read_only and do not use parameters, because a probe has none.
func (m *MCP) CheckReadOnly(code string) error {
	names, err := m.parse(code)
	if err != nil {
		return err
	}
	for _, n := range names {
		c := m.calls[n]
		if !c.ReadOnly {
			return fmt.Errorf("call %q is not read_only; a probe only makes read-only calls", n)
		}
		if len(callParams(c)) > 0 {
			return fmt.Errorf("call %q uses parameters; a probe has none", n)
		}
	}
	return nil
}

// Params implements ParamUser: the parameters that the calls in code use
// in their arguments and expectations.
func (m *MCP) Params(code string) []string {
	names, err := m.parse(code)
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, n := range names {
		for _, p := range callParams(m.calls[n]) {
			set[p] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

func callParams(c config.MCPCall) []string {
	set := map[string]bool{}
	add := func(s string) {
		for _, mm := range placeholderRE.FindAllStringSubmatch(s, -1) {
			set[mm[1]] = true
		}
	}
	walkJSON(c.Arguments, add)
	for _, ck := range c.Expect.JSON {
		walkJSON(ck.Equals, add)
	}
	return slices.Sorted(maps.Keys(set))
}

// describeConfig summarizes everything in the alias configuration that
// changes what a call does. It is the executor's Isolation and part of the
// binding hash, so a change closes open approvals as stale. Secret values
// are not part of it; where a secret comes from is.
func (m *MCP) describeConfig(c config.Executor) string {
	b, _ := json.Marshal(struct {
		URL     string                       `json:"url"`
		TLS     bool                         `json:"tls"`
		MaxResp int                          `json:"max_response_bytes"`
		Headers map[string]config.HTTPHeader `json:"headers"`
		Calls   map[string]config.MCPCall    `json:"calls"`
	}{c.URL, c.TLS.Enabled(), m.maxResp, c.Headers, c.Calls})
	sum := sha256.Sum256(b)
	return fmt.Sprintf("MCP server at %s, allowlist %s", m.endpoint.Redacted(), hex.EncodeToString(sum[:6]))
}

// Isolation implements Isolator.
func (m *MCP) Isolation() string { return m.isolation }

// Language implements Declarative.
func (m *MCP) Language() string { return MCPLanguage }

// parse checks mcp code against the configured calls.
func (m *MCP) parse(code string) ([]string, error) {
	var names, problems []string
	for i, line := range strings.Split(code, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		switch {
		case len(f) != 2 || f[0] != "call":
			problems = append(problems, fmt.Sprintf("line %d: expected \"call <name>\"", i+1))
		case m.calls[f[1]].Tool == "":
			problems = append(problems, fmt.Sprintf("line %d: call %q is not configured for executor %s (configured: %s)", i+1, f[1], m.alias, listOrNone(slices.Sorted(maps.Keys(m.calls)))))
		default:
			names = append(names, f[1])
		}
	}
	if len(problems) == 0 && len(names) == 0 {
		problems = append(problems, "no call")
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return names, nil
}

// Plan implements Declarative: it checks code and describes each call with
// server, tool, argument template, headers and expectation.
func (m *MCP) Plan(code string) ([]string, error) {
	names, err := m.parse(code)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = m.describe(n)
	}
	return out, nil
}

func (m *MCP) describe(name string) string {
	c := m.calls[name]
	var b strings.Builder
	fmt.Fprintf(&b, "call tool %s on %s", c.Tool, m.endpoint.Redacted())
	args := c.Arguments
	if args == nil {
		args = map[string]any{}
	}
	j, _ := json.Marshal(args)
	fmt.Fprintf(&b, " with arguments %s", j)
	if hs := describeHeaderMap(m.headers); hs != "" {
		b.WriteString(", headers " + hs)
	}
	b.WriteString("; expect " + describeMCPExpect(c.Expect))
	if c.ReadOnly {
		b.WriteString(" (read-only: also called in a dry run)")
	}
	return b.String()
}

func describeMCPExpect(e config.MCPExpect) string {
	parts := []string{"no tool error"}
	if e.TextContains != "" {
		parts = append(parts, "text contains "+strconv.Quote(e.TextContains))
	}
	parts = append(parts, describeJSONChecks(e.JSON)...)
	return strings.Join(parts, ", ")
}

// Prepare implements Executor. The mcp executor has no work directory.
func (m *MCP) Prepare(_ context.Context, runID string) (Session, error) {
	if !ValidName(runID) {
		return nil, errors.New("invalid run id")
	}
	return &mcpSession{m: m}, nil
}

// Status implements Executor.
func (m *MCP) Status(context.Context, string) (bool, string, error) {
	return false, "the mcp executor keeps no processes of its own on the target", nil
}

// mcpTransport sends every request only to the configured endpoint, adds
// the configured headers and caps the size of each response.
type mcpTransport struct {
	m    *MCP
	next http.RoundTripper
}

func (t *mcpTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	m := t.m
	if req.URL.Scheme != m.endpoint.Scheme || !strings.EqualFold(hostPort(req.URL), hostPort(m.endpoint)) || req.URL.Path != m.endpoint.Path {
		return nil, fmt.Errorf("request to %s refused: not the configured endpoint", req.URL.Redacted())
	}
	req = req.Clone(req.Context())
	req.Header.Set("User-Agent", "approk")
	for k, hd := range m.headers {
		v := hd.Value
		if hd.Secret() {
			var err error
			if v, err = m.secrets.get(k); err != nil {
				return nil, err
			}
		}
		req.Header.Set(k, v)
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{rc: resp.Body, left: int64(m.maxResp)}
	return resp, nil
}

// errTooLarge is returned when a response is larger than max_response_bytes.
var errTooLarge = errors.New("response larger than max_response_bytes")

// limitedBody fails a read beyond the size limit instead of cutting the
// response short, so a large answer is an error and not a truncated one.
type limitedBody struct {
	rc   io.ReadCloser
	left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// One more byte tells a body of exactly the limit from a larger one.
		var one [1]byte
		n, err := b.rc.Read(one[:])
		if n > 0 {
			return 0, errTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	return n, err
}

func (b *limitedBody) Close() error { return b.rc.Close() }

// connect opens an MCP session. approk declares no client capabilities.
func (m *MCP) connect(ctx context.Context) (*mcpsdk.ClientSession, error) {
	cl := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "approk", Version: m.version}, &mcpsdk.ClientOptions{
		Capabilities: &mcpsdk.ClientCapabilities{},
	})
	tr := &mcpsdk.StreamableClientTransport{
		Endpoint: m.endpoint.String(), HTTPClient: m.client,
		MaxRetries: -1, DisableStandaloneSSE: true, MaxEventSize: m.maxResp,
	}
	type result struct {
		cs  *mcpsdk.ClientSession
		err error
	}
	done := make(chan result, 1)
	go func() {
		cs, err := cl.Connect(ctx, tr, nil)
		done <- result{cs, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, fmt.Errorf("connecting to the MCP server at %s: %w", m.endpoint.Redacted(), r.err)
		}
		return r.cs, nil
	case <-ctx.Done():
		// The SDK can take a while to give up a connection attempt; a
		// stopped part does not wait for it.
		go func() {
			if r := <-done; r.cs != nil {
				r.cs.Close()
			}
		}()
		return nil, fmt.Errorf("connecting to the MCP server at %s: %w", m.endpoint.Redacted(), ctx.Err())
	}
}

// tools lists the tools of the server by name.
func listMCPTools(ctx context.Context, cs *mcpsdk.ClientSession) (map[string]*mcpsdk.Tool, error) {
	out := map[string]*mcpsdk.Tool{}
	cursor := ""
	for range mcpMaxToolPages {
		res, err := cs.ListTools(ctx, &mcpsdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("listing the tools: %w", err)
		}
		for _, t := range res.Tools {
			if t != nil {
				out[t.Name] = t
			}
		}
		if res.NextCursor == "" {
			return out, nil
		}
		cursor = res.NextCursor
	}
	return nil, fmt.Errorf("listing the tools: more than %d pages", mcpMaxToolPages)
}

// arguments builds the arguments of a call for tool and checks them
// against the tool's input schema. Placeholders are filled with parameter
// values as JSON strings; a value that fills a whole string and whose
// schema type is integer, number or boolean is converted when it is
// exactly such a literal. Nothing else of a value is interpreted.
func (m *MCP) arguments(name string, env map[string]string, tool *mcpsdk.Tool) (map[string]any, error) {
	c := m.calls[name]
	v, err := expandArgs(c.Arguments, env)
	if err != nil {
		return nil, fmt.Errorf("call %s: %w", name, err)
	}
	var schema map[string]any
	if tool.InputSchema != nil {
		b, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("call %s: tool %s: input schema: %w", name, c.Tool, err)
		}
		if err := json.Unmarshal(b, &schema); err != nil {
			return nil, fmt.Errorf("call %s: tool %s: input schema is not a JSON object", name, c.Tool)
		}
	}
	v = coerceArgs(c.Arguments, v, schema)
	args, _ := normalizeJSON(v).(map[string]any)
	if args == nil {
		args = map[string]any{}
	}
	if schema == nil {
		return nil, fmt.Errorf("call %s: tool %s has no input schema", name, c.Tool)
	}
	if err := validateSchema(schema, args); err != nil {
		return nil, fmt.Errorf("call %s: the arguments do not match the input schema of tool %s: %w", name, c.Tool, err)
	}
	return args, nil
}

func validateSchema(schema map[string]any, v any) error {
	b, _ := json.Marshal(schema)
	var s jsonschema.Schema
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("cannot read the schema: %w", err)
	}
	rs, err := s.Resolve(nil) // no loader: remote references are refused
	if err != nil {
		return fmt.Errorf("cannot use the schema: %w", err)
	}
	return rs.Validate(v)
}

// expandArgs fills placeholders in the string values of an argument
// template; argument names stay as configured.
func expandArgs(v any, env map[string]string) (any, error) {
	switch t := v.(type) {
	case string:
		return expand(t, env, plain)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			ev, err := expandArgs(x, env)
			if err != nil {
				return nil, err
			}
			out[k] = ev
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			ev, err := expandArgs(x, env)
			if err != nil {
				return nil, err
			}
			out[i] = ev
		}
		return out, nil
	}
	return v, nil
}

// coerceArgs converts values that fill a whole "${name}" string to the
// integer, number or boolean that the schema asks for there, when the value
// is exactly such a JSON literal. Everything else stays as it is.
func coerceArgs(tmpl, v any, schema map[string]any) any {
	switch t := tmpl.(type) {
	case string:
		s, ok := v.(string)
		if !ok || !isWholePlaceholder(t) {
			return v
		}
		return coerceScalar(s, schemaTypes(schema))
	case map[string]any:
		out, ok := v.(map[string]any)
		if !ok {
			return v
		}
		props, _ := schema["properties"].(map[string]any)
		for k, x := range t {
			ps, _ := props[k].(map[string]any)
			out[k] = coerceArgs(x, out[k], ps)
		}
		return out
	case []any:
		out, ok := v.([]any)
		if !ok || len(out) != len(t) {
			return v
		}
		items, _ := schema["items"].(map[string]any)
		for i, x := range t {
			out[i] = coerceArgs(x, out[i], items)
		}
		return out
	}
	return v
}

func isWholePlaceholder(s string) bool {
	loc := placeholderRE.FindStringIndex(s)
	return loc != nil && loc[0] == 0 && loc[1] == len(s)
}

func schemaTypes(schema map[string]any) []string {
	switch t := schema["type"].(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// coerceScalar converts s when the schema types allow no string but an
// integer, number or boolean that s spells exactly.
func coerceScalar(s string, types []string) any {
	if len(types) == 0 || slices.Contains(types, "string") {
		return s
	}
	for _, ty := range types {
		switch ty {
		case "integer":
			if i, err := strconv.ParseInt(s, 10, 64); err == nil && strconv.FormatInt(i, 10) == s {
				return i
			}
		case "number":
			if n, ok := exactNumber(s); ok {
				return n
			}
		case "boolean":
			if s == "true" || s == "false" {
				return s == "true"
			}
		}
	}
	return s
}

// exactNumber returns the JSON number that s spells: a json.Number for an
// integer from 2^53 on, else a float64. It refuses a literal that a float64
// would change, because the approver read s and the server would get another
// number.
func exactNumber(s string) (any, bool) {
	if !json.Valid([]byte(s)) {
		return nil, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil, false
	}
	if isLargeInteger(s) {
		return json.Number(s), true
	}
	return f, splitDecimal(s) == splitDecimal(strconv.FormatFloat(f, 'e', -1, 64))
}

// decimal is the number 0.digits * 10^exp without zeros at either end of the
// digits, so equal numbers are equal values however they were written.
type decimal struct {
	negative bool
	digits   string
	exp      int
}

// splitDecimal takes the JSON number s apart. It works on the text, because
// computing a number with a very large exponent could take all memory.
func splitDecimal(s string) decimal {
	mantissa, e, _ := strings.Cut(strings.ToLower(s), "e")
	exp, _ := strconv.Atoi(e) // out of range: the largest int, equal to no float64
	mantissa, negative := strings.CutPrefix(mantissa, "-")
	whole, frac, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return decimal{}
	}
	exp += len(whole) - (len(whole+frac) - len(digits))
	return decimal{negative, strings.TrimRight(digits, "0"), exp}
}

// CheckCalls implements CallChecker: when a run is requested it checks
// that the server offers each tool that code calls, that the tool is marked
// read-only where a call is configured read_only, and that the arguments,
// filled with the request's parameters, match the tool's input schema.
//
// The check is advisory, because the same check runs again before every
// call, so it is kept short. It stops after mcpCheckTimeout, and after a
// failed attempt the following requests skip it for mcpDownFor and only
// warn. An unreachable server is a warning, never a refusal.
func (m *MCP) CheckCalls(ctx context.Context, code string, env map[string]string) (string, error) {
	names, err := m.parse(code)
	if err != nil {
		return "", err
	}
	if m.checkSkipped() {
		return m.secrets.Replace(fmt.Sprintf("executor %s: tool schemas not checked: the server did not answer a moment ago; they are checked before each call", m.alias)), nil
	}
	cctx, cancel := context.WithTimeout(ctx, m.checkTimeout)
	defer cancel()
	cs, err := m.connect(cctx)
	if err != nil {
		return m.checkFailed(err), nil
	}
	defer cs.Close()
	tools, err := listMCPTools(cctx, cs)
	if err != nil {
		return m.checkFailed(err), nil
	}
	m.markUp()
	for _, n := range names {
		c := m.calls[n]
		tool, ok := tools[c.Tool]
		if !ok {
			return "", fmt.Errorf("executor %s: call %s: the server does not offer tool %s", m.alias, n, c.Tool)
		}
		if err := m.checkReadOnly(n, tool); err != nil {
			return "", fmt.Errorf("executor %s: %w", m.alias, err)
		}
		if _, err := m.arguments(n, env, tool); err != nil {
			return "", errors.New(m.secrets.Replace(fmt.Sprintf("executor %s: %v", m.alias, err)))
		}
	}
	return "", nil
}

func (m *MCP) checkSkipped() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Now().Before(m.downUntil)
}

func (m *MCP) checkFailed(err error) string {
	m.mu.Lock()
	m.downUntil = time.Now().Add(m.downFor)
	m.mu.Unlock()
	return m.secrets.Replace(fmt.Sprintf("executor %s: tool schemas not checked: %v", m.alias, err))
}

func (m *MCP) markUp() {
	m.mu.Lock()
	m.downUntil = time.Time{}
	m.mu.Unlock()
}

// checkReadOnly enforces read_only as far as the protocol allows: a call
// that is configured read_only (so it is made in a dry run and may be a
// probe) is only allowed when the server itself marks the tool read-only
// with the readOnlyHint annotation. A tool without the annotation, or with
// it set to false, is refused before anything is called. The hint is the
// server's own statement; approk cannot prove it is true.
func (m *MCP) checkReadOnly(name string, tool *mcpsdk.Tool) error {
	c := m.calls[name]
	if c.ReadOnly && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
		return fmt.Errorf("call %s is configured read_only, but the server does not mark tool %s as read-only (readOnlyHint)", name, c.Tool)
	}
	return nil
}

type mcpSession struct{ m *MCP }

func (*mcpSession) Workdir() string { return "" }

// Put accepts the action's files (they belong to other executors) and
// drops them; mcp parts cannot have inputs.
func (*mcpSession) Put(_ context.Context, name string, _ []byte) error {
	if _, _, err := SplitPath(name, "files"); err != nil {
		return errors.New("the mcp executor does not take inputs")
	}
	return nil
}

func (*mcpSession) Get(context.Context, string, int) ([]byte, error) {
	return nil, errors.New("the mcp executor has no outputs")
}

func (*mcpSession) Close(context.Context, bool) error { return nil }

// Exec opens an MCP session, checks the tools and arguments of every call
// in code against the server's tool list, and then makes the calls one
// after another, stopping at the first result that does not match its
// expectation. Only the parameters (APPROK_PARAM_*) of the request
// environment are used, to fill placeholders.
func (s *mcpSession) Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error) {
	m := s.m
	res := ExecResult{Sandbox: m.isolation}
	if err := checkRequest(req); err != nil {
		return res, err
	}
	if req.Language != MCPLanguage {
		return res, fmt.Errorf("executor %s runs language %s, not %q", m.alias, MCPLanguage, req.Language)
	}
	names, err := m.parse(req.Code)
	if err != nil {
		return res, err
	}
	log = &maskWriter{w: log, m: m.secrets}
	tctx, cancel := ctx, context.CancelFunc(func() {})
	if req.Timeout > 0 {
		tctx, cancel = context.WithTimeout(ctx, req.Timeout)
	}
	defer cancel()
	var cs *mcpsdk.ClientSession
	stopped := func(what string) (ExecResult, error) {
		if cs != nil {
			// Ending the session waits for the server (the SDK bounds the
			// wait); a stopped part does not wait with it.
			go cs.Close()
			cs = nil
		}
		if ctx.Err() != nil {
			res.Canceled = true
		} else {
			res.TimedOut = true
		}
		res.ExitCode = -1
		fmt.Fprintf(log, "approk stopped waiting for %s; the server may still process it\n", what)
		return res, nil
	}
	fmt.Fprintf(log, "connecting to MCP server %s\n", m.endpoint.Redacted())
	cs, err = m.connect(tctx)
	if err != nil {
		if tctx.Err() != nil {
			return stopped("the MCP server")
		}
		return res, errors.New(m.secrets.Replace(err.Error()))
	}
	defer func() {
		if cs != nil {
			cs.Close()
		}
	}()
	tools, err := listMCPTools(tctx, cs)
	if err != nil {
		if tctx.Err() != nil {
			return stopped("the tool list")
		}
		return res, errors.New(m.secrets.Replace(err.Error()))
	}
	// Every call is checked before the first one is made.
	args := make([]map[string]any, len(names))
	for i, n := range names {
		c := m.calls[n]
		tool, ok := tools[c.Tool]
		if !ok {
			return res, fmt.Errorf("call %s: the server does not offer tool %s; nothing called", n, c.Tool)
		}
		if args[i], err = m.arguments(n, req.Env, tool); err != nil {
			return res, errors.New(m.secrets.Replace(err.Error() + "; nothing called"))
		}
		if err := m.checkReadOnly(n, tool); err != nil {
			return res, errors.New(m.secrets.Replace(err.Error() + "; nothing called"))
		}
	}
	for i, n := range names {
		code, err := s.call(tctx, cs, n, args[i], req.Env, req.Mode == ModeDryRun, m.secrets.with(req.Mask), log)
		if tctx.Err() != nil {
			return stopped("tool call " + n)
		}
		if err != nil {
			return res, errors.New(m.secrets.Replace(err.Error()))
		}
		res.ExitCode = code
		if code != 0 {
			return res, nil
		}
	}
	return res, nil
}

// call makes one tool call and checks the result. It returns 0 when the
// result matches the expectation and 1 when it does not; transport and
// protocol failures are errors.
func (s *mcpSession) call(ctx context.Context, cs *mcpsdk.ClientSession, name string, args map[string]any, env map[string]string, dry bool, mask func(string) string, log io.Writer) (int, error) {
	c := s.m.calls[name]
	if dry && !c.ReadOnly {
		fmt.Fprintf(log, "would call tool %s (call %s); the arguments match its input schema; nothing called in a dry run\n", c.Tool, name)
		return 0, nil
	}
	fmt.Fprintf(log, "calling tool %s (call %s)\n", c.Tool, name)
	r, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: c.Tool, Arguments: args})
	if err != nil {
		return -1, fmt.Errorf("call %s: %w", name, err)
	}
	var text strings.Builder
	for _, ct := range r.Content {
		switch t := ct.(type) {
		case *mcpsdk.TextContent:
			fmt.Fprintf(log, "result: %s\n", t.Text)
			text.WriteString(t.Text)
		default:
			fmt.Fprintf(log, "result: %T content (not shown)\n", ct)
		}
	}
	if r.StructuredContent != nil {
		j, _ := json.Marshal(r.StructuredContent)
		fmt.Fprintf(log, "structured result: %s\n", j)
	}
	if r.IsError {
		fmt.Fprintf(log, "failed: tool %s reported an error\n", c.Tool)
		return 1, nil
	}
	failed := false
	if c.Expect.TextContains != "" {
		if strings.Contains(text.String(), c.Expect.TextContains) {
			fmt.Fprintf(log, "ok: text contains %q\n", c.Expect.TextContains)
		} else {
			fmt.Fprintf(log, "failed: text does not contain %q\n", c.Expect.TextContains)
			failed = true
		}
	}
	if len(c.Expect.JSON) > 0 {
		doc, ok := resultJSON(r, text.String())
		if !ok {
			fmt.Fprintln(log, "failed: the result has no structured content and its text is not a JSON document")
			return 1, nil
		}
		f, err := checkJSON(doc, c.Expect.JSON, env, mask, log)
		if err != nil {
			return -1, err
		}
		failed = failed || f
	}
	if failed {
		return 1, nil
	}
	return 0, nil
}

// resultJSON is the document the JSON checks look at: the structured
// content, or else the text content parsed as one JSON document.
func resultJSON(r *mcpsdk.CallToolResult, text string) (any, bool) {
	if r.StructuredContent != nil {
		return normalizeJSON(r.StructuredContent), true
	}
	doc, err := decodeJSON([]byte(text))
	return doc, err == nil
}

// checkJSON runs the JSON checks on doc and logs each result. It reports
// whether any check failed. mask hides the secrets in a value before it is cut.
func checkJSON(doc any, checks []config.HTTPJSONCheck, env map[string]string, mask func(string) string, log io.Writer) (bool, error) {
	failed := false
	for _, ck := range checks {
		segs, _ := parseJSONPath(ck.Path)
		got, found := lookupJSON(doc, segs)
		switch {
		case ck.Exists && found:
			fmt.Fprintf(log, "ok: %s exists\n", ck.Path)
		case ck.Exists:
			fmt.Fprintf(log, "failed: %s does not exist\n", ck.Path)
			failed = true
		default:
			want, err := expandJSON(ck.Equals, env)
			if err != nil {
				return false, err
			}
			want = normalizeJSON(want)
			wj, _ := json.Marshal(want)
			if found && jsonschema.Equal(got, want) {
				fmt.Fprintf(log, "ok: %s == %s\n", ck.Path, wj)
				continue
			}
			failed = true
			if !found {
				fmt.Fprintf(log, "failed: %s does not exist; expected %s\n", ck.Path, wj)
				continue
			}
			gj, _ := json.Marshal(got)
			fmt.Fprintf(log, "failed: %s is %s; expected %s\n", ck.Path, shorten(mask(string(gj))), wj)
		}
	}
	return failed, nil
}
