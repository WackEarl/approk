package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"gopkg.in/yaml.v3"

	"github.com/WackEarl/approk/api"
	"github.com/WackEarl/approk/internal/push"
	"github.com/WackEarl/approk/internal/store"
)

// webUIRoutes are the routes of the web interface: HTML pages, forms and
// static files. They are not part of api/openapi.yaml, which describes the
// JSON API, the probes and the MCP endpoint. A route that is in neither the
// description nor this list fails TestOpenAPIMatchesRoutes, so a new route
// is always a decision.
var webUIRoutes = []string{
	"GET /static/",
	"GET /manifest.webmanifest",
	"GET /sw.js",
	"GET /login",
	"POST /login",
	"POST /logout",
	"GET /{$}",
	"POST /inbox/documents/seen",
	"POST /formatted",
	"GET /approvals/{id}",
	"POST /approvals/{id}/approve",
	"POST /approvals/{id}/deny",
	"POST /approvals/{id}/reviews",
	"GET /submissions/{id}",
	"POST /submissions/{id}/approve",
	"POST /submissions/{id}/deny",
	"GET /actions",
	"GET /actions/{id}",
	"POST /actions/{id}/run",
	"POST /actions/{id}/state",
	"POST /actions/{id}/standing",
	"GET /runs",
	"GET /runs/{id}",
	"POST /runs/{id}/cancel",
	"POST /runs/{id}/dry-run",
	"POST /runs/{id}/request-again",
	"POST /runs/{id}/revert",
	"POST /runs/{id}/request-revert",
	"POST /runs/{id}/release-locks",
	"POST /runs/{id}/template",
	"GET /audit",
	"GET /decisions",
	"GET /decisions/{id}",
	"POST /decisions/{id}/answer",
	"POST /decisions/{id}/undo",
	"GET /admin",
	"POST /admin/users",
	"POST /admin/users/{id}/disabled",
	"GET /admin/users/{id}/delete",
	"POST /admin/users/{id}/delete",
	"POST /admin/clients",
	"GET /admin/clients/{id}/edit",
	"POST /admin/clients/{id}/rights",
	"GET /admin/clients/{id}/rotate",
	"POST /admin/clients/{id}/rotate",
	"GET /admin/clients/{id}/revoke",
	"POST /admin/clients/{id}/revoke",
	"GET /admin/clients/{id}/callback",
	"POST /admin/clients/{id}/callback",
	"POST /admin/reload",
	"GET /documents",
	"GET /documents/{id}",
	"GET /documents/{id}/raw",
	"GET /documents/{id}/files/{name}",
	"GET /account",
	"GET /status",
	"POST /account/totp",
	"POST /account/totp/confirm",
	"POST /account/totp/disable",
	"POST /account/push/prefs",
	"POST /account/push/{id}/delete",
}

func loadSpec(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(api.Spec)
	if err != nil {
		t.Fatalf("api/openapi.yaml does not load: %v", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		t.Fatalf("api/openapi.yaml is not a valid OpenAPI document: %v", err)
	}
	return doc
}

// specOperations lists the operations of the description as "METHOD /path".
func specOperations(doc *openapi3.T) map[string]*openapi3.Operation {
	out := map[string]*openapi3.Operation{}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			out[method+" "+path] = op
		}
	}
	return out
}

// routeProblems compares the patterns registered in the router with the
// operations of the description. A pattern without a method (the MCP
// endpoint) is matched by every operation on its path.
func routeProblems(patterns []string, spec map[string]*openapi3.Operation, webUI []string) []string {
	var problems []string
	specPaths := map[string]bool{}
	for key := range spec {
		_, path, _ := strings.Cut(key, " ")
		specPaths[path] = true
	}
	registered := map[string]bool{}
	for _, p := range patterns {
		registered[p] = true
		_, isSpec := spec[p]
		switch {
		case isSpec, slices.Contains(webUI, p):
		case strings.HasPrefix(p, "/") && specPaths[p]: // no method: any operation of the path
		default:
			problems = append(problems, "the router registers "+p+", but api/openapi.yaml does not describe it (add it there, or to webUIRoutes if it is a page of the web interface)")
		}
		if isSpec && slices.Contains(webUI, p) {
			problems = append(problems, p+" is described in api/openapi.yaml and also listed in webUIRoutes")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(spec)) {
		method, path, _ := strings.Cut(key, " ")
		if !registered[key] && !registered[path] {
			problems = append(problems, "api/openapi.yaml describes "+method+" "+path+", but the router does not register it")
		}
	}
	for _, p := range webUI {
		if !registered[p] {
			problems = append(problems, "webUIRoutes lists "+p+", but the router does not register it")
		}
	}
	return problems
}

// Every route is in the description, every operation of the description is a
// route, and the description is a valid OpenAPI 3.1 document.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	t.Parallel()
	doc := loadSpec(t)
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Fatalf("openapi version %q, want 3.1.x", doc.OpenAPI)
	}
	en := newEnv(t)
	for _, p := range routeProblems(en.s.mux.patterns, specOperations(doc), webUIRoutes) {
		t.Error(p)
	}
}

func TestRouteProblemsFindsDrift(t *testing.T) {
	t.Parallel()
	op := &openapi3.Operation{}
	spec := map[string]*openapi3.Operation{"GET /api/v1/me": op, "POST /mcp": op, "GET /gone": op}
	got := routeProblems([]string{"GET /api/v1/me", "GET /api/v1/new", "/mcp", "GET /page"}, spec, []string{"GET /page", "GET /stale"})
	want := []string{
		"the router registers GET /api/v1/new, but api/openapi.yaml does not describe it (add it there, or to webUIRoutes if it is a page of the web interface)",
		"api/openapi.yaml describes GET /gone, but the router does not register it",
		"webUIRoutes lists GET /stale, but the router does not register it",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestOpenAPIOperationsAreDocumented(t *testing.T) {
	t.Parallel()
	ids := map[string]string{}
	for key, op := range specOperations(loadSpec(t)) {
		if op.OperationID == "" || op.Summary == "" || len(op.Tags) == 0 {
			t.Errorf("%s needs an operationId, a summary and a tag", key)
		}
		if other, dup := ids[op.OperationID]; dup {
			t.Errorf("operationId %s is used by %s and %s", op.OperationID, other, key)
		}
		ids[op.OperationID] = key
	}
}

// The security requirements say what the access level of the operation
// needs: a token, a session, and the CSRF token for changes.
func TestOpenAPISecurityIsConsistent(t *testing.T) {
	t.Parallel()
	doc := loadSpec(t)
	for key, op := range specOperations(doc) {
		method, _, _ := strings.Cut(key, " ")
		access, _ := op.Extensions["x-approk-access"].(string)
		reqs := doc.Security
		if op.Security != nil {
			reqs = *op.Security
		}
		var hasBearer, hasCookie, csrf bool
		for _, r := range reqs {
			_, b := r["bearerAuth"]
			_, c := r["cookieAuth"]
			_, x := r["csrfToken"]
			hasBearer, hasCookie = hasBearer || b, hasCookie || c
			if c && (x == (method == http.MethodGet)) {
				t.Errorf("%s: the cookie requirement must name csrfToken for changes and not for GET", key)
			}
			csrf = csrf || x
			if b && c {
				t.Errorf("%s: a token and a cookie are alternatives, not one requirement", key)
			}
		}
		var want string
		switch access {
		case "":
			if len(reqs) != 0 {
				t.Errorf("%s has no x-approk-access, so it must be public (security: [])", key)
			}
			continue
		case "any":
			want = "token and cookie"
		case "client":
			want = "token"
		case "user", "approver", "admin":
			want = "cookie"
		default:
			t.Errorf("%s: unknown x-approk-access %q", key, access)
			continue
		}
		if got := map[bool]map[bool]string{true: {true: "token and cookie", false: "token"}, false: {true: "cookie", false: "nothing"}}[hasBearer][hasCookie]; got != want {
			t.Errorf("%s: access %q needs %s, the security requirements allow %s", key, access, want, got)
		}
		if method != http.MethodGet && hasCookie && !csrf {
			t.Errorf("%s changes state with a cookie but names no csrfToken", key)
		}
	}
}

// reply is an answer of the server, read completely.
type reply struct {
	status int
	header http.Header
	body   []byte
}

// errorCode returns the code of a JSON error body, or "".
func (r reply) errorCode() string {
	var e struct{ Code string }
	_ = json.Unmarshal(r.body, &e)
	return e.Code
}

func (r reply) errorMessage() string {
	var e struct{ Error string }
	_ = json.Unmarshal(r.body, &e)
	return e.Error
}

func (c *caller) send(method, path string, in any) reply {
	c.en.t.Helper()
	var body io.Reader
	if b, ok := in.([]byte); ok {
		body = bytes.NewReader(b)
	} else if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	resp := c.req(method, path, body, "application/json")
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: b}
}

func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// noRedirects is a caller without credentials that does not follow redirects.
func (en *env) noRedirects() *caller {
	return &caller{en: en, hc: &http.Client{CheckRedirect: noRedirects}}
}

// botNoRedirects is a client token caller that does not follow redirects.
func (en *env) botNoRedirects(name string) *caller {
	c := en.bearer(en.client(name, store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, SubmitAction: true,
		ShareDocument: true, ReadAllRuns: true, ReadAudit: true, Cancel: true}))
	c.hc = &http.Client{CheckRedirect: noRedirects}
	return c
}

// excerpt shortens an answer for an error message.
func (r reply) excerpt() string {
	if len(r.body) > 200 {
		return string(r.body[:200]) + "…"
	}
	return string(r.body)
}

// roleRefused is the answer of the guard of an endpoint for a role that is too low.
const roleRefused = "your role does not allow this"

// pathWithIDs fills the path parameters of a template with a name that does
// not exist, so the request reaches the access check and nothing else.
func pathWithIDs(path string) string {
	var out strings.Builder
	for _, part := range strings.SplitAfter(path, "/") {
		if strings.HasPrefix(part, "{") {
			part = "nobody" + part[strings.Index(part, "}")+1:]
		}
		out.WriteString(part)
	}
	return out.String()
}

// The access level of every operation behaves as the description says: who is
// refused with which answer, who gets through to the handler, and when the CSRF
// token is needed. The requests carry no valid IDs, so no handler does anything.
func TestOpenAPIAccessMatchesServer(t *testing.T) {
	t.Parallel()
	doc := loadSpec(t)
	en := newEnv(t)
	anon := en.noRedirects()
	bot := en.botNoRedirects("bot")
	viewer, approver, admin := en.session("victor"), en.session("alice"), en.session("admin")
	withoutCSRF := func(c *caller) *caller { cp := *c; cp.csrf = ""; return &cp }

	// through says the request got past the access checks of the endpoint.
	through := func(r reply) bool {
		switch r.errorCode() {
		case "unauthorized", "csrf", "user_session_required":
			return false
		}
		return r.status != http.StatusSeeOther && r.errorMessage() != roleRefused
	}

	ops := specOperations(doc)
	for _, key := range slices.Sorted(maps.Keys(ops)) {
		op := ops[key]
		method, path, _ := strings.Cut(key, " ")
		url := pathWithIDs(path)
		var in any
		if op.RequestBody != nil {
			in = map[string]any{}
		}
		access, _ := op.Extensions["x-approk-access"].(string)
		check := func(who string, c *caller, ok func(reply) bool) {
			t.Helper()
			if r := c.send(method, url, in); !ok(r) {
				t.Errorf("%s as %s: unexpected answer %d %s", key, who, r.status, r.excerpt())
			}
		}
		switch {
		case access == "":
			check("anyone", anon, func(r reply) bool { return r.errorCode() != "unauthorized" && r.status != http.StatusForbidden })
			continue
		case path == "/mcp":
			check("anyone", anon, func(r reply) bool {
				return r.status == http.StatusUnauthorized && strings.HasPrefix(r.header.Get("WWW-Authenticate"), "Bearer")
			})
			check("a user session", viewer, func(r reply) bool { return r.status == http.StatusUnauthorized })
			check("a client token", bot, func(r reply) bool { return r.status != http.StatusUnauthorized })
			continue
		case strings.HasPrefix(path, "/probes/"):
			check("anyone", anon, func(r reply) bool {
				return r.status == http.StatusSeeOther && strings.HasPrefix(r.header.Get("Location"), "/login")
			})
			check("a client token", bot, func(r reply) bool { return r.status == http.StatusSeeOther })
			check("a user session", viewer, func(r reply) bool { return r.status != http.StatusSeeOther })
			continue
		}

		check("anyone", anon, func(r reply) bool { return r.status == http.StatusUnauthorized && r.errorCode() == "unauthorized" })
		// A token cannot reach what needs a human.
		if access == "user" || access == "approver" || access == "admin" {
			check("a client token", bot, func(r reply) bool {
				return r.status == http.StatusForbidden && r.errorCode() == "user_session_required"
			})
		} else {
			check("a client token", bot, through)
		}
		// The lowest role that is allowed, and the one below it.
		var allowed *caller
		switch access {
		case "any", "user":
			allowed = viewer
		case "approver":
			allowed = approver
			check("a viewer", viewer, func(r reply) bool { return r.status == http.StatusForbidden && r.errorMessage() == roleRefused })
		case "admin":
			allowed = admin
			check("an approver", approver, func(r reply) bool { return r.status == http.StatusForbidden && r.errorMessage() == roleRefused })
		}
		if allowed != nil && path != "/api/v1/auth/logout" { // logging out would end the shared session
			check("the lowest allowed role", allowed, through)
		}
		// The CSRF token is needed exactly where the security requirements name it.
		if _, hasCookie := hasCookieAuth(doc, op); hasCookie && allowed != nil {
			wantCSRF := method != http.MethodGet
			check("a session without CSRF token", withoutCSRF(allowed), func(r reply) bool {
				return (r.errorCode() == "csrf") == wantCSRF
			})
		}
	}
}

// hasCookieAuth reports whether a session cookie is one way to call the operation.
func hasCookieAuth(doc *openapi3.T, op *openapi3.Operation) (openapi3.SecurityRequirements, bool) {
	reqs := doc.Security
	if op.Security != nil {
		reqs = *op.Security
	}
	for _, r := range reqs {
		if _, ok := r["cookieAuth"]; ok {
			return reqs, true
		}
	}
	return reqs, false
}

func init() {
	// Bodies that are not JSON are checked as plain text.
	for _, ct := range []string{"text/event-stream", "application/yaml", "text/html"} {
		openapi3filter.RegisterBodyDecoder(ct, openapi3filter.FileBodyDecoder)
	}
}

// contract sends real requests and checks every answer, status code and body,
// against the description.
type contract struct {
	t   *testing.T
	en  *env
	doc *openapi3.T
	ops map[string]struct {
		method, path string
		item         *openapi3.PathItem
		op           *openapi3.Operation
	}
}

func newContract(t *testing.T, en *env) *contract {
	t.Helper()
	k := &contract{t: t, en: en, doc: loadSpec(t), ops: map[string]struct {
		method, path string
		item         *openapi3.PathItem
		op           *openapi3.Operation
	}{}}
	for path, item := range k.doc.Paths.Map() {
		for method, op := range item.Operations() {
			k.ops[op.OperationID] = struct {
				method, path string
				item         *openapi3.PathItem
				op           *openapi3.Operation
			}{method, path, item, op}
		}
	}
	return k
}

// do calls the operation, checks that the answer has the expected status and
// matches the description, and returns the body. params fill the path parameters.
func (k *contract) do(c *caller, operationID string, params map[string]string, query string, in any, wantStatus int) []byte {
	k.t.Helper()
	o, ok := k.ops[operationID]
	if !ok {
		k.t.Fatalf("no operation %q in api/openapi.yaml", operationID)
	}
	path := o.path
	for name, v := range params {
		path = strings.ReplaceAll(path, "{"+name+"}", v)
	}
	if query != "" {
		path += "?" + query
	}
	r := c.send(o.method, path, in)
	if r.status != wantStatus {
		k.t.Fatalf("%s: status %d, want %d: %s", operationID, r.status, wantStatus, r.body)
	}
	req, _ := http.NewRequestWithContext(context.Background(), o.method, "http://approk.test"+path, http.NoBody)
	err := openapi3filter.ValidateResponse(context.Background(), &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request: req,
			Route:   &routers.Route{Spec: k.doc, Path: o.path, PathItem: o.item, Method: o.method, Operation: o.op},
		},
		Status:  r.status,
		Header:  r.header,
		Body:    io.NopCloser(bytes.NewReader(r.body)),
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	})
	if err != nil {
		k.t.Fatalf("%s: the answer does not match api/openapi.yaml: %v\nanswer: %s", operationID, err, r.body)
	}
	return r.body
}

func asMap(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return m
}

func field(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	s, ok := m[key].(string)
	if !ok || s == "" {
		t.Fatalf("no %q in %v", key, m)
	}
	return s
}

// The answers of the server match the schemas of the description: a run
// through the API, with the success and the error answers of every operation
// that can be called without a push service or a real target.
func TestOpenAPIResponsesMatchServer(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	k := newContract(t, en)
	anon := en.noRedirects()
	bot := en.botNoRedirects("bot")
	viewer, approver, admin := en.session("victor"), en.session("alice"), en.session("admin")
	id := func(v string) map[string]string { return map[string]string{"id": v} }

	// Meta.
	for _, op := range []string{"getLivez", "getHealthz", "getReadyz", "getVersion"} {
		k.do(anon, op, nil, "", nil, 200)
	}
	spec := k.do(bot, "getOpenAPI", nil, "", nil, 200)
	if !bytes.Equal(spec, api.Spec) {
		t.Error("GET /api/v1/openapi.yaml does not serve api/openapi.yaml")
	}
	var served any
	if err := yaml.Unmarshal(spec, &served); err != nil {
		t.Errorf("the served document is not YAML: %v", err)
	}
	k.do(anon, "getOpenAPI", nil, "", nil, 401)

	// Auth.
	k.do(anon, "login", nil, "", map[string]string{"username": "admin", "password": password}, 200)
	k.do(anon, "login", nil, "", map[string]string{"username": "admin", "password": "wrong password!"}, 401)
	k.do(anon, "login", nil, "", map[string]any{"nope": 1}, 400)
	k.do(viewer, "getMe", nil, "", nil, 200)
	k.do(bot, "getMe", nil, "", nil, 200)
	k.do(anon, "getMe", nil, "", nil, 401)
	k.do(en.session("victor"), "logout", nil, "", nil, 200)

	// Fixed actions and runs.
	k.do(bot, "listActions", nil, "", nil, 200)
	k.do(bot, "getAction", id("hello"), "", nil, 200)
	k.do(bot, "getAction", id("nope"), "", nil, 404)
	run := func(who string) map[string]any {
		return asMap(t, k.do(bot, "requestRun", id("hello"), "", map[string]any{"params": map[string]any{"who": who}, "reason": "contract test", "ticket": "T-1"}, 201))
	}
	first := run("moon")
	k.do(bot, "requestRun", id("hello"), "", map[string]any{"params": map[string]any{"who": "moon"}}, 200) // the same request is open
	k.do(bot, "requestRun", id("hello"), "", map[string]any{"params": map[string]any{"who": "mars"}}, 400)
	k.do(bot, "requestRun", id("nope"), "", map[string]any{}, 404)
	k.do(viewer, "requestRun", id("hello"), "", map[string]any{}, 403)
	second := run("world")
	firstApproval := approvalID(t, field(t, first, "approval_url"))
	secondApproval := approvalID(t, field(t, second, "approval_url"))

	// Approvals.
	k.do(approver, "listApprovals", nil, "", nil, 200)
	k.do(approver, "getApproval", id(firstApproval), "", nil, 200)
	k.do(approver, "getApproval", id("nope"), "", nil, 404)
	k.do(bot, "listApprovals", nil, "", nil, 403)
	k.do(viewer, "approveApproval", id(firstApproval), "", map[string]any{}, 403)
	k.do(approver, "approveApproval", id(firstApproval), "", map[string]any{"backup": false}, 200)
	k.do(approver, "denyApproval", id(secondApproval), "", map[string]any{"reason": "not now"}, 200)
	k.do(approver, "denyApproval", id(secondApproval), "", map[string]any{"reason": "again"}, 409)
	en.waitRun(field(t, first, "run_id"))

	// Runs.
	runID := id(field(t, first, "run_id"))
	k.do(bot, "listRuns", nil, "state=succeeded,denied&limit=10", nil, 200)
	got := asMap(t, k.do(bot, "getRun", runID, "", nil, 200))
	if got["approval"] == nil || got["approval_url"] == nil {
		t.Errorf("the run of an approval has no approval: %v", got)
	}
	k.do(bot, "getRun", id("nope"), "", nil, 404)
	k.do(bot, "getRunLogs", runID, "part=greet&max_lines=5", nil, 200)
	k.do(bot, "getRunLogs", runID, "part=nope", nil, 404)
	k.do(bot, "streamRunLog", runID, "", nil, 200)
	k.do(approver, "getRunTargetStatus", runID, "", nil, 200)
	k.do(approver, "startDryRun", runID, "", nil, 409)
	k.do(approver, "requestRunAgain", runID, "", nil, 409)
	k.do(approver, "startRemainingRevert", runID, "", map[string]any{"plan": "x", "confirm": true}, 409)
	k.do(approver, "releaseRunLocks", runID, "", nil, 200)
	adhoc := asMap(t, k.do(bot, "submitAdhocRun", nil, "", map[string]any{"title": "check disk", "reason": "r", "parts": []any{map[string]any{
		"id": "df", "title": "df", "purpose": "show disk usage", "category": "safe", "executor": "local", "language": "bash",
		"code": "# --- df ---\ndf -h /", "test": map[string]any{"run": "true"}}}}, 201))
	k.do(bot, "submitAdhocRun", nil, "", map[string]any{"title": "", "parts": []any{}}, 400)
	k.do(bot, "cancelRun", id(field(t, adhoc, "run_id")), "", nil, 202)
	k.do(bot, "cancelRun", id("nope"), "", nil, 404)

	// Saved actions and their review.
	def := hello()
	def.ID, def.Title = "saved", "Saved action"
	definition := func() []byte { // the fields that the server sets are not part of a submission
		b, _ := json.Marshal(def)
		m := asMap(t, b)
		for _, k := range []string{"kind", "version", "source", "version_no"} {
			delete(m, k)
		}
		b, _ = json.Marshal(m)
		return b
	}
	body := definition()
	sub := asMap(t, k.do(bot, "submitAction", nil, "", body, 201))
	subID := id(field(t, sub, "submission_id"))
	k.do(bot, "submitAction", nil, "", body, 200) // identical, already open
	k.do(bot, "submitAction", nil, "", []byte(`{"id": ""}`), 400)
	k.do(viewer, "submitAction", nil, "", body, 403)
	k.do(bot, "getActionSubmission", subID, "", nil, 200)
	k.do(approver, "getActionSubmission", subID, "", nil, 200)
	k.do(bot, "getActionSubmission", id("nope"), "", nil, 404)
	k.do(approver, "approveActionSubmission", subID, "", nil, 200)
	k.do(approver, "approveActionSubmission", subID, "", nil, 409)
	k.do(approver, "disableAction", id("saved"), "", nil, 200)
	k.do(approver, "enableAction", id("saved"), "", nil, 200)
	def.Description = "second version"
	body = definition()
	second2 := asMap(t, k.do(bot, "submitAction", nil, "", body, 201))
	k.do(approver, "denyActionSubmission", id(field(t, second2, "submission_id")), "", map[string]any{"reason": "no"}, 200)
	k.do(approver, "deleteAction", id("saved"), "", nil, 200)
	k.do(approver, "deleteAction", id("nope"), "", nil, 404)

	// Audit.
	k.do(admin, "searchAudit", nil, "q=hello&actor=client:bot&event=run_requested&action=hello&from=2020-01-01&to=2100-01-01&limit=5", nil, 200)
	k.do(bot, "searchAudit", nil, "", nil, 200)
	k.do(en.bearer(en.client("noaudit", store.Permissions{})), "searchAudit", nil, "", nil, 403)

	// Admin.
	k.do(admin, "listUsers", nil, "", nil, 200)
	user := asMap(t, k.do(admin, "createUser", nil, "", map[string]any{"confirm_password": password, "username": "carol", "password": password, "role": "viewer"}, 201))
	k.do(admin, "createUser", nil, "", map[string]any{"confirm_password": password, "username": "carol", "password": password, "role": "viewer"}, 400)
	k.do(admin, "disableUser", id(field(t, user["user"].(map[string]any), "id")), "", nil, 200)
	k.do(admin, "disableUser", id("nope"), "", nil, 404)
	k.do(approver, "listUsers", nil, "", nil, 403)
	created := asMap(t, k.do(admin, "createClient", nil, "", map[string]any{"confirm_password": password, "name": "extra", "permissions": map[string]any{"actions": []string{"hello"}, "cancel": true}}, 201))
	clientID := id(field(t, created["client"].(map[string]any), "id"))
	k.do(admin, "listClients", nil, "", nil, 200)
	confirm := map[string]any{"confirm_password": password}
	k.do(admin, "rotateClientToken", clientID, "", map[string]any{"confirm_password": "wrong password!"}, 403)
	k.do(admin, "rotateClientToken", clientID, "", confirm, 200)
	k.do(admin, "setClientCallback", clientID, "", map[string]any{"confirm_password": password, "url": "https://hooks.example/approk"}, 200)
	k.do(admin, "setClientCallback", clientID, "", map[string]any{"confirm_password": password, "url": "ftp://hooks.example"}, 400)
	k.do(admin, "removeClientCallback", clientID, "", confirm, 200)
	k.do(admin, "revokeClient", clientID, "", confirm, 200)
	k.do(admin, "revokeClient", id("nope"), "", confirm, 404)
	k.do(admin, "reloadConfig", nil, "", nil, 200)
	k.do(admin, "getValidation", nil, "", nil, 200)

	// Documents.
	doc := asMap(t, k.do(bot, "shareDocument", nil, "", map[string]any{"title": "Report", "format": "markdown", "content": "# Hi\n\nSome *text*."}, 201))
	k.do(bot, "shareDocument", nil, "", map[string]any{"title": "Bad", "format": "pdf", "content": "x"}, 400)
	k.do(en.bearer(en.client("nodocs", store.Permissions{})), "shareDocument", nil, "", map[string]any{"title": "x", "format": "text", "content": "x"}, 403)
	k.do(viewer, "listDocuments", nil, "", nil, 200)
	k.do(viewer, "getDocument", id(field(t, doc, "document_id")), "", nil, 200)
	k.do(viewer, "getDocument", id("nope"), "", nil, 404)

	// TOTP.
	setup := asMap(t, k.do(approver, "startTOTP", nil, "", map[string]string{"password": password}, 200))
	k.do(approver, "confirmTOTP", nil, "", map[string]string{"code": "000000"}, 400)
	confirmed := asMap(t, k.do(approver, "confirmTOTP", nil, "", map[string]string{"code": code(t, field(t, setup, "secret"), time.Now())}, 200))
	recovery := confirmed["recovery_codes"].([]any)
	k.do(approver, "startTOTP", nil, "", map[string]string{"password": password}, 409)
	k.do(approver, "disableTOTP", nil, "", map[string]string{"password": password, "code": recovery[0].(string)}, 200)
	k.do(approver, "disableTOTP", nil, "", map[string]string{"password": password, "code": "x"}, 409)

	// Web Push is off in this environment: the state says so, and the others refuse.
	state := asMap(t, k.do(approver, "getPushState", nil, "", nil, 200))
	if state["enabled"] != false {
		t.Errorf("push state %v", state)
	}
	sub1 := map[string]any{"endpoint": "https://push.example/x", "keys": map[string]string{"p256dh": "a", "auth": "b"}}
	k.do(approver, "addPushSubscription", nil, "", sub1, 503)
	k.do(approver, "getPushRegistration", nil, "", map[string]string{"endpoint": "https://push.example/x"}, 503)
	k.do(approver, "resubscribePushDevice", nil, "", map[string]any{"endpoint": "https://push.example/y", "keys": sub1["keys"], "old_endpoint": "https://push.example/x"}, 503)
	k.do(approver, "sendPushTest", nil, "", nil, 503)
	k.do(approver, "setPushPrefs", nil, "", map[string]bool{"on_halted": true, "on_failed": false}, 503)
	k.do(approver, "unsubscribePush", nil, "", map[string]string{"endpoint": "https://push.example/x"}, 200)
	k.do(approver, "removePushDevice", id("nope"), "", nil, 404)

	// Probes need a user session; the answers are redirects and pages, not JSON errors.
	k.do(anon, "getProbes", map[string]string{"alias": "nope"}, "", nil, 303)
	k.do(viewer, "getProbes", map[string]string{"alias": "nope"}, "refresh=1", nil, 404)
	k.do(viewer, "getProbe", map[string]string{"alias": "nope", "name": "nope"}, "", nil, 404)

	// MCP: without a token the answer is a JSON error.
	k.do(anon, "postMCP", nil, "", map[string]any{}, 401)
}

// The answers of the push endpoints with Web Push on, and of the probe
// endpoints with probes configured, match the description.
func TestOpenAPIPushAndProbesMatchServer(t *testing.T) {
	t.Parallel()
	pusher := &fakePusher{key: "public-key"}
	en, _ := statusEnv(t, withPusher(t, pusher))
	k := newContract(t, en)
	alice, viewer := en.session("alice"), en.session("victor")
	id := func(v string) map[string]string { return map[string]string{"id": v} }

	state := asMap(t, k.do(alice, "getPushState", nil, "", nil, 200))
	if state["enabled"] != true {
		t.Fatalf("push state %v", state)
	}
	k.do(viewer, "addPushSubscription", nil, "", subscription(t, "https://push.example/v"), 403)
	k.do(alice, "addPushSubscription", nil, "", map[string]any{"endpoint": "http://insecure.example", "keys": map[string]string{"p256dh": "a", "auth": "b"}}, 400)
	device := subscription(t, "https://push.example/a")
	added := asMap(t, k.do(alice, "addPushSubscription", nil, "", device, 201))
	k.do(alice, "addPushSubscription", nil, "", device, 200)
	k.do(alice, "getPushRegistration", nil, "", map[string]string{"endpoint": "https://push.example/a"}, 200)
	k.do(alice, "getPushRegistration", nil, "", map[string]string{"endpoint": "https://push.example/unknown"}, 200)
	moved := subscription(t, "https://push.example/b")
	moved["old_endpoint"] = "https://push.example/a"
	k.do(alice, "resubscribePushDevice", nil, "", moved, 200)
	moved["old_endpoint"] = "https://push.example/a"
	k.do(alice, "resubscribePushDevice", nil, "", moved, 404)
	k.do(alice, "setPushPrefs", nil, "", map[string]bool{"on_halted": true, "on_failed": true}, 200)
	k.do(alice, "getPushState", nil, "", nil, 200)
	k.do(alice, "sendPushTest", nil, "", nil, 202)
	k.do(alice, "sendPushTest", nil, "", map[string]string{"endpoint": "https://push.example/b"}, 202)
	for err, want := range map[error]int{push.ErrNoDevice: 404, push.ErrRateLimited: 429, push.ErrBusy: 503} {
		pusher.err = err
		k.do(alice, "sendPushTest", nil, "", nil, want)
	}
	k.do(alice, "removePushDevice", id(field(t, added, "id")), "", nil, 200)
	k.do(alice, "unsubscribePush", nil, "", map[string]string{"endpoint": "https://push.example/b"}, 200)

	k.do(alice, "getProbes", map[string]string{"alias": "dock"}, "refresh=1", nil, 200)
	k.do(alice, "getProbe", map[string]string{"alias": "dock", "name": "web-healthy"}, "", nil, 200)
	k.do(alice, "getProbe", map[string]string{"alias": "dock", "name": "hidden"}, "", nil, 404)
}
