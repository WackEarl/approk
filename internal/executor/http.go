package executor

import (
	"bytes"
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
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
)

func init() { Register("http", newHTTP) }

// HTTPLanguage is the language of parts that run on an http executor. Its
// code is a list of "call <request>" lines naming requests of the alias
// configuration; nothing in it is a script.
const HTTPLanguage = "http"

// Limits of the http executor.
const (
	httpDefaultMaxResponse = 64 << 10
	httpMaxResponse        = 1 << 20
	httpMaxRedirects       = 5
	httpMaxHeaderBytes     = 64 << 10
	// httpShowLimit caps values from a response that the log repeats.
	httpShowLimit = 200
)

var (
	httpMethods       = []string{"DELETE", "GET", "HEAD", "PATCH", "POST", "PUT"}
	headerNameRE      = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~-]{1,64}$`)
	envVarRE          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholderRE     = regexp.MustCompile(`\$\{([^}]*)\}`)
	placeholderNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// deniedHeaders are set by approk itself or would change how the
	// request is framed or where it goes.
	deniedHeaders = map[string]bool{
		"Host": true, "Content-Length": true, "Transfer-Encoding": true, "Connection": true,
		"Upgrade": true, "Te": true, "Trailer": true, "Proxy-Authorization": true, "Proxy-Connection": true,
		"Keep-Alive": true, "Expect": true,
	}
)

// HTTP sends requests that the alias configuration defines, to the origin
// of its base_url, and checks the responses. Action parameters can only
// fill ${name} placeholders in the path, query values, form values and
// string values of a JSON body; they cannot pick another host, method or
// header.
type HTTP struct {
	alias     string
	base      *url.URL
	client    *http.Client
	headers   map[string]config.HTTPHeader
	requests  map[string]config.HTTPRequest
	secrets   *secretSet // header key ("name" or "request/name") -> value; files are re-read when they change
	maxResp   int
	redirects []string
	follow    bool
	isolation string
}

func newHTTP(alias string, c config.Executor, _ Options) (Executor, error) {
	var problems []string
	bad := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	base, err := url.Parse(c.BaseURL)
	switch {
	case c.BaseURL == "" || err != nil:
		bad("base_url must be http://host[:port][/prefix] or https://host[:port][/prefix]")
	case base.Scheme != "http" && base.Scheme != "https":
		bad("base_url scheme must be http or https")
	case base.Host == "" || base.Hostname() == "":
		bad("base_url needs a host")
	case base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.ForceQuery:
		bad("base_url must not contain credentials, a query or a fragment")
	case strings.Contains(base.Path, "${"):
		bad("base_url must not contain placeholders")
	}
	if base != nil && base.Scheme == "http" && c.TLS.Enabled() {
		bad("tls needs an https base_url")
	}
	if len(c.Requests) == 0 {
		bad("needs at least one entry in requests")
	}
	if c.MaxResponseBytes < 0 || c.MaxResponseBytes > httpMaxResponse {
		bad("max_response_bytes must be between 0 (default %d) and %d", httpDefaultMaxResponse, httpMaxResponse)
	}
	if len(c.RedirectHosts) > 0 && !c.FollowRedirects {
		bad("redirect_hosts needs follow_redirects: true")
	}
	for _, h := range c.RedirectHosts {
		if hh, _, err := net.SplitHostPort(h); err != nil || hh == "" || strings.ContainsAny(h, "/@?#") {
			bad("redirect_hosts: %q must be host:port", h)
		}
	}
	checkHeaders("headers", c.Headers, bad)
	for name, r := range c.Requests {
		checkHTTPRequest(name, r, bad)
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, fmt.Errorf("executor %s: %s", alias, strings.Join(problems, "; "))
	}
	h := &HTTP{
		alias: alias, base: base, headers: c.Headers, requests: c.Requests,
		maxResp: c.MaxResponseBytes, follow: c.FollowRedirects, redirects: c.RedirectHosts,
		secrets: newSecretSet(),
	}
	if h.maxResp == 0 {
		h.maxResp = httpDefaultMaxResponse
	}
	// Secrets are read at startup (an unreadable source stops the start) and
	// again when a file changes; errors name the source, never a value.
	load := func(key string, hd config.HTTPHeader) error {
		if err := h.secrets.add(key, hd); err != nil {
			return fmt.Errorf("executor %s: header %s: %w", alias, key, err)
		}
		return nil
	}
	for k, hd := range c.Headers {
		if err := load(k, hd); err != nil {
			return nil, err
		}
	}
	for name, r := range c.Requests {
		for k, hd := range r.Headers {
			if err := load(name+"/"+k, hd); err != nil {
				return nil, err
			}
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
	var rt http.RoundTripper = tr
	if base.Scheme == "https" {
		tc, err := dockerTLS(c.TLS)
		if err != nil {
			return nil, fmt.Errorf("executor %s: tls: %w", alias, err)
		}
		tr.TLSClientConfig = tc
		if len(tc.Certificates) > 0 {
			// The client certificate identifies approk to the base_url host.
			// A redirect_hosts target is another service: it gets its own
			// transport, which verifies with the same CA but has no client
			// certificate.
			plain := tr.Clone()
			pc := tc.Clone()
			pc.Certificates = nil
			plain.TLSClientConfig = pc
			rt = &hostTransport{base: hostPort(base), withCert: tr, plain: plain}
		}
	}
	h.client = &http.Client{Transport: rt, CheckRedirect: h.checkRedirect}
	h.isolation = h.describeConfig(c)
	var pp []string
	for _, name := range slices.Sorted(maps.Keys(c.Probes)) {
		if err := h.CheckReadOnly(c.Probes[name].Code); err != nil {
			pp = append(pp, fmt.Sprintf("probes.%s: %v", name, err))
		}
	}
	if len(pp) > 0 {
		return nil, fmt.Errorf("executor %s: %s", alias, strings.Join(pp, "; "))
	}
	return h, nil
}

// CheckReadOnly implements ReadOnlyChecker: a probe may only call requests
// that are read_only (GET or HEAD) and do not use parameters, because a
// probe has none.
func (h *HTTP) CheckReadOnly(code string) error {
	names, err := h.parse(code)
	if err != nil {
		return err
	}
	for _, n := range names {
		r := h.requests[n]
		if !r.ReadOnly {
			return fmt.Errorf("request %q is not read_only; a probe only calls read-only GET or HEAD requests", n)
		}
		if len(requestParams(r)) > 0 {
			return fmt.Errorf("request %q uses parameters; a probe has none", n)
		}
	}
	return nil
}

// Params implements ParamUser: the parameters that the requests called in
// code use in their path, query, form, JSON body and expectations.
func (h *HTTP) Params(code string) []string {
	names, err := h.parse(code)
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, n := range names {
		for _, p := range requestParams(h.requests[n]) {
			set[p] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// requestParams lists the placeholder names of a request.
func requestParams(r config.HTTPRequest) []string {
	set := map[string]bool{}
	add := func(s string) {
		for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
			set[m[1]] = true
		}
	}
	add(r.Path)
	for _, v := range r.Query {
		add(v)
	}
	for _, v := range r.Form {
		add(v)
	}
	walkJSON(r.JSON, add)
	for _, ck := range r.Expect.JSON {
		walkJSON(ck.Equals, add)
	}
	return slices.Sorted(maps.Keys(set))
}

func checkHeaders(label string, hs map[string]config.HTTPHeader, bad func(string, ...any)) {
	for name, hd := range hs {
		if !headerNameRE.MatchString(name) {
			bad("%s: invalid header name %q", label, name)
			continue
		}
		if deniedHeaders[http.CanonicalHeaderKey(name)] {
			bad("%s: header %s is set by approk", label, name)
		}
		n := 0
		for _, s := range []string{hd.Value, hd.Env, hd.File} {
			if s != "" {
				n++
			}
		}
		if n != 1 {
			bad("%s.%s: set exactly one of value, env and file", label, name)
		}
		if hd.Prefix != "" && !hd.Secret() {
			bad("%s.%s: prefix only applies to env and file", label, name)
		}
		if hd.Env != "" && !envVarRE.MatchString(hd.Env) {
			bad("%s.%s: invalid env name %q", label, name, hd.Env)
		}
		if strings.ContainsAny(hd.Value+hd.Prefix, "\r\n\x00") {
			bad("%s.%s: value must not contain line breaks", label, name)
		}
		if strings.Contains(hd.Value, "${") {
			bad("%s.%s: header values cannot contain placeholders", label, name)
		}
	}
}

func checkHTTPRequest(name string, r config.HTTPRequest, bad func(string, ...any)) {
	label := "requests." + name
	if !commandNameRE.MatchString(name) {
		bad("requests: invalid request name %q", name)
	}
	if !slices.Contains(httpMethods, r.Method) {
		bad("%s: method must be one of %s", label, strings.Join(httpMethods, ", "))
	}
	if !strings.HasPrefix(r.Path, "/") || strings.ContainsAny(r.Path, "?#\\ \t\r\n") {
		bad("%s: path must start with / and must not contain a query, fragment, backslash or spaces", label)
	} else {
		for seg := range strings.SplitSeq(r.Path, "/") {
			if seg == "." || seg == ".." {
				bad("%s: path must not contain . or .. segments", label)
			}
		}
	}
	checkTemplate(label+".path", r.Path, bad)
	if lit := placeholderRE.ReplaceAllString(r.Path, "x"); strings.Contains(lit, "//") {
		bad("%s: path must not contain empty segments", label)
	} else if _, err := url.PathUnescape(lit); err != nil {
		bad("%s: path has an invalid escape", label)
	}
	for k, v := range r.Query {
		if k == "" || strings.Contains(k, "${") {
			bad("%s.query: keys must be fixed and non-empty", label)
		}
		checkTemplate(label+".query."+k, v, bad)
	}
	for k, v := range r.Form {
		if k == "" || strings.Contains(k, "${") {
			bad("%s.form: keys must be fixed and non-empty", label)
		}
		checkTemplate(label+".form."+k, v, bad)
	}
	walkJSON(r.JSON, func(s string) { checkTemplate(label+".json", s, bad) })
	if r.JSON != nil && r.Form != nil {
		bad("%s: set json or form, not both", label)
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.JSON != nil || r.Form != nil) {
		bad("%s: %s cannot have a body", label, r.Method)
	}
	if r.ReadOnly && r.Method != http.MethodGet && r.Method != http.MethodHead {
		bad("%s: read_only only applies to GET and HEAD", label)
	}
	if _, err := json.Marshal(r.JSON); err != nil {
		bad("%s.json: not representable as JSON", label)
	}
	checkHeaders(label+".headers", r.Headers, bad)
	for _, s := range r.Expect.Status {
		if s < 100 || s > 599 {
			bad("%s.expect.status: %d is not an HTTP status", label, s)
		}
	}
	if len(r.Expect.JSON) > 0 && r.Method == http.MethodHead {
		bad("%s.expect.json: a HEAD response has no body", label)
	}
	for i, ck := range r.Expect.JSON {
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

// checkTemplate checks the ${name} placeholders of s.
func checkTemplate(label, s string, bad func(string, ...any)) {
	for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
		if !placeholderNameRE.MatchString(m[1]) {
			bad("%s: invalid placeholder ${%s} (a parameter name: a-z, 0-9, _)", label, m[1])
		}
	}
	if rest := placeholderRE.ReplaceAllString(s, ""); strings.Contains(rest, "${") {
		bad("%s: unterminated placeholder", label)
	}
}

// walkJSON calls f for every string (keys and values) in v.
func walkJSON(v any, f func(string)) {
	switch t := v.(type) {
	case string:
		f(t)
	case map[string]any:
		for k, x := range t {
			f(k)
			walkJSON(x, f)
		}
	case []any:
		for _, x := range t {
			walkJSON(x, f)
		}
	}
}

// readSecret reads the value of one secret source. For a file it also
// returns the file's information as it was before the content was read, taken
// from the same open file: a change after that point shows up as a different
// modification time or size at the next use.
func readSecret(hd config.HTTPHeader) (string, os.FileInfo, error) {
	var v string
	var fi os.FileInfo
	if hd.Env != "" {
		v = os.Getenv(hd.Env)
		if v == "" {
			return "", nil, fmt.Errorf("environment variable %s is empty or not set", hd.Env)
		}
	} else {
		f, err := os.Open(hd.File)
		if err != nil {
			return "", nil, fmt.Errorf("cannot read file %s", hd.File)
		}
		defer f.Close()
		if fi, err = f.Stat(); err != nil {
			return "", nil, fmt.Errorf("cannot read file %s", hd.File)
		}
		b, err := io.ReadAll(f)
		if err != nil {
			return "", nil, fmt.Errorf("cannot read file %s", hd.File)
		}
		v = strings.TrimRight(string(b), "\r\n")
		if v == "" {
			return "", nil, fmt.Errorf("file %s is empty", hd.File)
		}
	}
	if strings.ContainsAny(v, "\r\n\x00") {
		return "", nil, errors.New("the secret contains a line break")
	}
	return hd.Prefix + v, fi, nil
}

// describeConfig summarizes everything in the alias configuration that
// changes what a request does. It is the executor's Isolation and part of
// the binding hash, so a change closes open approvals as stale. Secret
// values are not part of it (rotating a token does not change a request);
// where a secret comes from is.
func (h *HTTP) describeConfig(c config.Executor) string {
	redirects := slices.Clone(c.RedirectHosts)
	slices.Sort(redirects)
	// Reordering accepted status codes is not a change.
	reqs := make(map[string]config.HTTPRequest, len(c.Requests))
	for n, r := range c.Requests {
		r.Expect.Status = slices.Sorted(slices.Values(r.Expect.Status))
		reqs[n] = r
	}
	b, _ := json.Marshal(struct {
		BaseURL   string                        `json:"base_url"`
		TLS       bool                          `json:"tls"`
		Follow    bool                          `json:"follow_redirects"`
		Redirects []string                      `json:"redirect_hosts"`
		MaxResp   int                           `json:"max_response_bytes"`
		Headers   map[string]config.HTTPHeader  `json:"headers"`
		Requests  map[string]config.HTTPRequest `json:"requests"`
	}{c.BaseURL, c.TLS.Enabled(), c.FollowRedirects, redirects, h.maxResp, c.Headers, reqs})
	sum := sha256.Sum256(b)
	return fmt.Sprintf("http API at %s, allowlist %s", h.base.Redacted(), hex.EncodeToString(sum[:6]))
}

// Isolation implements Isolator.
func (h *HTTP) Isolation() string { return h.isolation }

// Language implements Declarative.
func (h *HTTP) Language() string { return HTTPLanguage }

// parse checks http code against the configured requests.
func (h *HTTP) parse(code string) ([]string, error) {
	var names, problems []string
	for i, line := range strings.Split(code, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		switch {
		case len(f) != 2 || f[0] != "call":
			problems = append(problems, fmt.Sprintf("line %d: expected \"call <request>\"", i+1))
		case h.requests[f[1]].Method == "":
			problems = append(problems, fmt.Sprintf("line %d: request %q is not configured for executor %s (configured: %s)", i+1, f[1], h.alias, listOrNone(slices.Sorted(maps.Keys(h.requests)))))
		default:
			names = append(names, f[1])
		}
	}
	if len(problems) == 0 && len(names) == 0 {
		problems = append(problems, "no request")
	}
	if len(problems) > 0 {
		return nil, errors.New(strings.Join(problems, "; "))
	}
	return names, nil
}

// Plan implements Declarative: it checks code and describes each request
// with method, URL template, headers, body and expectation.
func (h *HTTP) Plan(code string) ([]string, error) {
	names, err := h.parse(code)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = h.describe(n)
	}
	return out, nil
}

func (h *HTTP) describe(name string) string {
	r := h.requests[name]
	var b strings.Builder
	fmt.Fprintf(&b, "send %s %s", r.Method, h.urlTemplate(r))
	if r.JSON != nil {
		j, _ := json.Marshal(r.JSON)
		fmt.Fprintf(&b, " with JSON body %s", j)
	}
	if r.Form != nil {
		fmt.Fprintf(&b, " with form %s", sortedPairs(r.Form, "="))
	}
	if hs := h.describeHeaders(name); hs != "" {
		b.WriteString(", headers " + hs)
	}
	b.WriteString("; expect " + describeExpect(r.Expect))
	if r.ReadOnly {
		b.WriteString(" (read-only: also sent in a dry run)")
	}
	return b.String()
}

func (h *HTTP) urlTemplate(r config.HTTPRequest) string {
	s := strings.TrimRight(h.base.Redacted(), "/") + r.Path
	if len(r.Query) > 0 {
		s += "?" + sortedPairs(r.Query, "=")
	}
	return s
}

func sortedPairs(m map[string]string, sep string) string {
	keys := slices.Sorted(maps.Keys(m))
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + sep + m[k]
	}
	return strings.Join(out, "&")
}

// describeHeaders lists the headers of a request; secrets only by source.
func (h *HTTP) describeHeaders(name string) string {
	all := maps.Clone(h.headers)
	if all == nil {
		all = map[string]config.HTTPHeader{}
	}
	for k, v := range h.requests[name].Headers {
		for ak := range all {
			if http.CanonicalHeaderKey(ak) == http.CanonicalHeaderKey(k) {
				delete(all, ak)
			}
		}
		all[k] = v
	}
	return describeHeaderMap(all)
}

// describeHeaderMap lists headers; secrets only by their source.
func describeHeaderMap(all map[string]config.HTTPHeader) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(all)) {
		hd := all[k]
		switch {
		case hd.Env != "":
			out = append(out, fmt.Sprintf("%s: <secret from env %s>", k, hd.Env))
		case hd.File != "":
			out = append(out, fmt.Sprintf("%s: <secret from file %s>", k, hd.File))
		default:
			out = append(out, fmt.Sprintf("%s: %s", k, strconv.Quote(hd.Value)))
		}
	}
	return strings.Join(out, ", ")
}

func describeExpect(e config.HTTPExpect) string {
	var parts []string
	if len(e.Status) == 0 {
		parts = append(parts, "status 2xx")
	} else {
		s := make([]string, len(e.Status))
		for i, c := range e.Status {
			s[i] = strconv.Itoa(c)
		}
		parts = append(parts, "status "+strings.Join(s, " or "))
	}
	parts = append(parts, describeJSONChecks(e.JSON)...)
	return strings.Join(parts, ", ")
}

// describeJSONChecks describes checks on a JSON document, one per check.
func describeJSONChecks(checks []config.HTTPJSONCheck) []string {
	var parts []string
	for _, ck := range checks {
		if ck.Exists {
			parts = append(parts, ck.Path+" exists")
			continue
		}
		j, _ := json.Marshal(ck.Equals)
		parts = append(parts, fmt.Sprintf("%s == %s", ck.Path, j))
	}
	return parts
}

// Prepare implements Executor. The http executor has no work directory.
func (h *HTTP) Prepare(_ context.Context, runID string) (Session, error) {
	if !ValidName(runID) {
		return nil, errors.New("invalid run id")
	}
	return &httpSession{h: h}, nil
}

// Status implements Executor.
func (h *HTTP) Status(context.Context, string) (bool, string, error) {
	return false, "the http executor keeps no processes of its own on the target", nil
}

// sameOrigin reports whether u has the scheme and host of the base URL.
func (h *HTTP) sameOrigin(u *url.URL) bool {
	return u.Scheme == h.base.Scheme && strings.EqualFold(hostPort(u), hostPort(h.base))
}

func hostPort(u *url.URL) string {
	if u.Port() != "" {
		return u.Host
	}
	if u.Scheme == "https" {
		return u.Hostname() + ":443"
	}
	return u.Hostname() + ":80"
}

// checkRedirect follows redirects only when configured, only to the base
// origin or a redirect host, never from https to http, and never sends the
// configured headers to another origin.
func (h *HTTP) checkRedirect(req *http.Request, via []*http.Request) error {
	if !h.follow {
		return http.ErrUseLastResponse
	}
	if len(via) >= httpMaxRedirects {
		return fmt.Errorf("more than %d redirects", httpMaxRedirects)
	}
	if h.base.Scheme == "https" && req.URL.Scheme != "https" {
		return errors.New("redirect from https to http refused")
	}
	if h.sameOrigin(req.URL) {
		return nil
	}
	hp := hostPort(req.URL)
	for _, a := range h.redirects {
		if strings.EqualFold(a, hp) {
			for k := range h.headers {
				req.Header.Del(k)
			}
			for _, r := range h.requests {
				for k := range r.Headers {
					req.Header.Del(k)
				}
			}
			return nil
		}
	}
	return fmt.Errorf("redirect to %s refused (not the base origin and not in redirect_hosts)", hp)
}

// hostTransport sends requests to the base_url host through the transport
// that holds the client certificate and everything else through one that
// does not.
type hostTransport struct {
	base            string // host:port of base_url
	withCert, plain *http.Transport
}

func (t *hostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.EqualFold(hostPort(req.URL), t.base) {
		return t.withCert.RoundTrip(req)
	}
	return t.plain.RoundTrip(req)
}

type httpSession struct{ h *HTTP }

func (*httpSession) Workdir() string { return "" }

// Put accepts the action's files (they belong to other executors) and
// drops them; http parts cannot have inputs.
func (*httpSession) Put(_ context.Context, name string, _ []byte) error {
	if _, _, err := SplitPath(name, "files"); err != nil {
		return errors.New("the http executor does not take inputs")
	}
	return nil
}

func (*httpSession) Get(context.Context, string, int) ([]byte, error) {
	return nil, errors.New("the http executor has no outputs")
}

func (*httpSession) Close(context.Context, bool) error { return nil }

// Exec sends the requests of code one after another and stops at the first
// one whose response does not match its expectation. Only the parameters
// (APPROK_PARAM_*) of the request environment are used, to fill
// placeholders.
func (s *httpSession) Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error) {
	h := s.h
	res := ExecResult{Sandbox: h.isolation}
	if err := checkRequest(req); err != nil {
		return res, err
	}
	if req.Language != HTTPLanguage {
		return res, fmt.Errorf("executor %s runs language %s, not %q", h.alias, HTTPLanguage, req.Language)
	}
	names, err := h.parse(req.Code)
	if err != nil {
		return res, err
	}
	log = &maskWriter{w: log, m: h.secrets}
	tctx, cancel := ctx, context.CancelFunc(func() {})
	if req.Timeout > 0 {
		tctx, cancel = context.WithTimeout(ctx, req.Timeout)
	}
	defer cancel()
	for _, n := range names {
		code, err := s.call(tctx, n, req.Env, req.Mode == ModeDryRun, h.secrets.with(req.Mask), log)
		switch {
		case ctx.Err() != nil:
			res.Canceled, res.ExitCode = true, -1
		case tctx.Err() != nil:
			res.TimedOut, res.ExitCode = true, -1
		case err != nil:
			// The error can quote the request or what the server sent.
			return res, errors.New(h.secrets.Replace(err.Error()))
		default:
			res.ExitCode = code
		}
		if res.Canceled || res.TimedOut {
			fmt.Fprintf(log, "approk stopped waiting for request %s; the server may still process it\n", n)
			return res, nil
		}
		if code != 0 {
			return res, nil
		}
	}
	return res, nil
}

type maskWriter struct {
	w io.Writer
	m interface{ Replace(string) string }
}

func (m *maskWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(m.w, m.m.Replace(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// expand fills the ${name} placeholders of s from the parameters in env.
// esc escapes each value for its place in the request.
func expand(s string, env map[string]string, esc func(string) (string, error)) (string, error) {
	var firstErr error
	out := placeholderRE.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		v, ok := env[action.ParamEnvName(name)]
		if !ok {
			if firstErr == nil {
				firstErr = fmt.Errorf("parameter %s is not set", name)
			}
			return ""
		}
		e, err := esc(v)
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("parameter %s: %w", name, err)
		}
		return e
	})
	return out, firstErr
}

func plain(v string) (string, error) { return v, nil }

// pathSegment escapes a value for one path segment. Values that could
// leave the segment or the configured path are refused, also in escaped
// form, because servers and proxies decode %2F differently.
func pathSegment(v string) (string, error) {
	if v == "" || v == "." || v == ".." || strings.ContainsAny(v, "/\\") || strings.ContainsRune(v, 0) {
		return "", errors.New("not allowed in a path segment (empty, . or .., or contains / or \\)")
	}
	return url.PathEscape(v), nil
}

// expandJSON fills placeholders in the string keys and values of a JSON
// template. Values are inserted as JSON strings, never as raw JSON.
func expandJSON(v any, env map[string]string) (any, error) {
	switch t := v.(type) {
	case string:
		return expand(t, env, plain)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			ek, err := expand(k, env, plain)
			if err != nil {
				return nil, err
			}
			ev, err := expandJSON(x, env)
			if err != nil {
				return nil, err
			}
			out[ek] = ev
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			ev, err := expandJSON(x, env)
			if err != nil {
				return nil, err
			}
			out[i] = ev
		}
		return out, nil
	}
	return v, nil
}

// build creates the HTTP request for a configured request.
func (h *HTTP) build(ctx context.Context, name string, env map[string]string) (*http.Request, error) {
	r := h.requests[name]
	p, err := expand(r.Path, env, pathSegment)
	if err != nil {
		return nil, err
	}
	u := *h.base
	raw := strings.TrimRight(h.base.EscapedPath(), "/") + p
	if u.Path, err = url.PathUnescape(raw); err != nil {
		return nil, fmt.Errorf("request %s: invalid path: %w", name, err)
	}
	u.RawPath = raw
	// The path stays below the configured one: no . or .. segments.
	if c := path.Clean(u.Path); c != u.Path && c+"/" != u.Path {
		return nil, fmt.Errorf("request %s: path %q is not canonical", name, u.Path)
	}
	if len(r.Query) > 0 {
		q := url.Values{}
		for k, v := range r.Query {
			ev, err := expand(v, env, plain)
			if err != nil {
				return nil, err
			}
			q.Set(k, ev)
		}
		u.RawQuery = q.Encode()
	}
	var body io.Reader
	ctype := ""
	switch {
	case r.JSON != nil:
		v, err := expandJSON(r.JSON, env)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		body, ctype = bytes.NewReader(b), "application/json"
	case r.Form != nil:
		f := url.Values{}
		for k, v := range r.Form {
			ev, err := expand(v, env, plain)
			if err != nil {
				return nil, err
			}
			f.Set(k, ev)
		}
		body, ctype = strings.NewReader(f.Encode()), "application/x-www-form-urlencoded"
	}
	hr, err := http.NewRequestWithContext(ctx, r.Method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("request %s: %w", name, err)
	}
	hr.Header.Set("User-Agent", "approk")
	if ctype != "" {
		hr.Header.Set("Content-Type", ctype)
	}
	set := func(key, k string, hd config.HTTPHeader) error {
		v := hd.Value
		if hd.Secret() {
			var err error
			if v, err = h.secrets.get(key); err != nil {
				return fmt.Errorf("request %s: %w", name, err)
			}
		}
		hr.Header.Set(k, v)
		return nil
	}
	for k, hd := range h.headers {
		if err := set(k, k, hd); err != nil {
			return nil, err
		}
	}
	for k, hd := range r.Headers {
		if err := set(name+"/"+k, k, hd); err != nil {
			return nil, err
		}
	}
	return hr, nil
}

// call sends one request and checks the response. It returns 0 when the
// response matches the expectation and 1 when it does not; transport
// failures are errors.
func (s *httpSession) call(ctx context.Context, name string, env map[string]string, dry bool, mask func(string) string, log io.Writer) (int, error) {
	h := s.h
	r := h.requests[name]
	hr, err := h.build(ctx, name, env)
	if err != nil {
		return -1, err
	}
	target := hr.Method + " " + hr.URL.Redacted()
	if dry && !r.ReadOnly {
		fmt.Fprintf(log, "would send %s (request %s); nothing sent in a dry run\n", target, name)
		return 0, nil
	}
	fmt.Fprintf(log, "sending %s (request %s)\n", target, name)
	resp, err := h.client.Do(hr)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // the URL is already in the log
		}
		return -1, fmt.Errorf("request %s: %w", name, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(h.maxResp)+1))
	if err != nil {
		return -1, fmt.Errorf("request %s: reading the response: %w", name, err)
	}
	tooBig := len(body) > h.maxResp
	fmt.Fprintf(log, "response: %s\n", resp.Status)
	if !statusOK(r.Expect.Status, resp.StatusCode) {
		fmt.Fprintf(log, "unexpected status %d; expected %s\n", resp.StatusCode, describeExpect(config.HTTPExpect{Status: r.Expect.Status}))
		return 1, nil
	}
	if len(r.Expect.JSON) == 0 {
		return 0, nil
	}
	if tooBig {
		fmt.Fprintf(log, "response body is larger than %d bytes (max_response_bytes); cannot check it\n", h.maxResp)
		return 1, nil
	}
	doc, err := decodeJSON(body)
	if err != nil {
		fmt.Fprintln(log, "response body is not a JSON document")
		return 1, nil
	}
	failed, err := checkJSON(doc, r.Expect.JSON, env, mask, log)
	if err != nil {
		return -1, err
	}
	if failed {
		return 1, nil
	}
	return 0, nil
}

func statusOK(want []int, got int) bool {
	if len(want) == 0 {
		return got >= 200 && got <= 299
	}
	return slices.Contains(want, got)
}

// shorten cuts s for the log. Secrets in s must be masked before: the first
// part of one is not recognised any more.
func shorten(s string) string {
	if len(s) <= httpShowLimit {
		return s
	}
	return s[:httpShowLimit] + "…"
}

// normalizeJSON turns a value from YAML into what decodeJSON makes of it, so
// both sides of a comparison hold their numbers in the same way.
func normalizeJSON(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	out, _ := decodeJSON(b)
	return out
}

// decodeJSON reads b as one JSON document. Numbers are float64, except
// integers from 2^53 on: a float64 cannot hold each of them, so they stay a
// json.Number.
func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	// Not dec.More, which is false before a closing bracket.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after the JSON document")
	}
	return exactNumbers(doc)
}

// exactNumbers replaces every json.Number in v by a float64, unless it is an
// integer from 2^53 on. A number that is too large for a float64 becomes nil
// and is reported, as encoding/json does.
func exactNumbers(v any) (any, error) {
	var firstErr error
	switch t := v.(type) {
	case json.Number:
		if isLargeInteger(t.String()) {
			return t, nil
		}
		f, err := t.Float64()
		if err != nil {
			return nil, err
		}
		return f, nil
	case map[string]any:
		for k, x := range t {
			nx, err := exactNumbers(x)
			firstErr = cmp.Or(firstErr, err)
			t[k] = nx
		}
	case []any:
		for i, x := range t {
			nx, err := exactNumbers(x)
			firstErr = cmp.Or(firstErr, err)
			t[i] = nx
		}
	}
	return v, firstErr
}

// isLargeInteger reports whether the JSON number s is written as plain digits
// and is at least 2^53 in size.
func isLargeInteger(s string) bool {
	if strings.ContainsAny(s, ".eE") {
		return false
	}
	i, err := strconv.ParseInt(s, 10, 64)
	return err != nil || i >= 1<<53 || i <= -1<<53
}

// parseJSONPath splits a simple JSON path: "$" alone is the document,
// otherwise keys separated by dots, with an optional "$." in front;
// a numeric segment indexes an array.
func parseJSONPath(p string) ([]string, error) {
	if p == "$" {
		return nil, nil
	}
	p = strings.TrimPrefix(p, "$.")
	if p == "" {
		return nil, errors.New("path is empty")
	}
	segs := strings.Split(p, ".")
	if slices.Contains(segs, "") {
		return nil, fmt.Errorf("path %q has an empty segment", p)
	}
	return segs, nil
}

func lookupJSON(doc any, segs []string) (any, bool) {
	cur := doc
	for _, s := range segs {
		switch t := cur.(type) {
		case map[string]any:
			v, ok := t[s]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(s)
			if err != nil || i < 0 || i >= len(t) {
				return nil, false
			}
			cur = t[i]
		default:
			return nil, false
		}
	}
	return cur, true
}
