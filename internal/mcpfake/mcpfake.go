// Package mcpfake is a fake MCP server (Streamable HTTP, built with the
// official MCP Go SDK) for tests of the mcp executor. It offers a small
// backup service: backup_status, pause_backups and resume_backups, plus a
// few tools that misbehave on purpose.
package mcpfake

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Call is a tool call the server received.
type Call struct {
	Tool string
	Args map[string]any
}

// Request is an HTTP request the server received.
type Request struct {
	Method, Path string
	Header       http.Header
	// Body is the raw body: Call.Args holds numbers as float64, so only the
	// body shows whether a large number arrived exactly.
	Body string
}

// Server is the fake MCP server.
type Server struct {
	*httptest.Server
	// Token, when set, is required as "Authorization: Bearer <Token>".
	Token string

	mu       sync.Mutex
	calls    []Call
	requests []Request
	clients  []mcp.Implementation
	paused   bool
	reason   string
	// IgnorePause makes pause_backups answer without changing state.
	ignorePause bool
	// BigText is the size of the text that the tool "big" returns.
	bigText      int
	release      chan struct{}
	setReasonMax func(n int)
}

// Options configure the fake.
type Options struct {
	// JSONResponse answers with application/json instead of an SSE stream.
	JSONResponse bool
	// TLS serves https with a test certificate.
	TLS bool
	// Path is the endpoint path (default /mcp).
	Path string
}

// New starts the fake. The tools list has these schemas:
//
//   - backup_status: no arguments; structured result {paused, reason};
//     marked read-only.
//   - pause_backups: reason (string, 1 to 120 characters by default, see
//     SetReasonMax, required) and
//     hours (integer 1 to 24); structured result {paused: true}.
//   - resume_backups: no arguments.
//   - echo: text (string, required); returns the text as is.
//   - fail: returns a tool error.
//   - slow: waits until the call is canceled or Release is called.
//   - big: returns a text of SetBigText bytes.
//   - whoami: returns the Authorization header it got (a careless server).
//   - record: id (integer), amount (number), each up to 10^18, and data (any
//     object).
//   - structured: json (string, required); returns it as the structured
//     content, byte for byte.
func New(token string, o Options) *Server {
	s := &Server{Token: token, bigText: 10, release: make(chan struct{})}
	srv := mcp.NewServer(&mcp.Implementation{Name: "mcpfake", Version: "1"}, nil)
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if p, ok := req.GetParams().(*mcp.InitializeParams); ok && method == "initialize" && p != nil && p.ClientInfo != nil {
				s.mu.Lock()
				s.clients = append(s.clients, *p.ClientInfo)
				s.mu.Unlock()
			}
			return next(ctx, method, req)
		}
	})
	obj := func(props map[string]any, required ...string) map[string]any {
		m := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			m["required"] = required
		}
		return m
	}
	add := func(name string, schema map[string]any, readOnly bool, h func(args map[string]any, hd http.Header) *mcp.CallToolResult) {
		t := &mcp.Tool{Name: name, InputSchema: schema}
		if readOnly {
			t.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true}
		}
		srv.AddTool(t, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &args)
			s.mu.Lock()
			s.calls = append(s.calls, Call{Tool: name, Args: args})
			s.mu.Unlock()
			if name == "slow" {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-s.release:
				}
			}
			var hd http.Header
			if req.Extra != nil {
				hd = req.Extra.Header
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			return h(args, hd), nil
		})
	}
	text := func(t string) []mcp.Content { return []mcp.Content{&mcp.TextContent{Text: t}} }
	add("backup_status", obj(map[string]any{}), true, func(map[string]any, http.Header) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: text("status"), StructuredContent: map[string]any{"paused": s.paused, "reason": s.reason}}
	})
	s.setReasonMax = func(n int) {
		add("pause_backups", obj(map[string]any{
			"reason": map[string]any{"type": "string", "minLength": 1, "maxLength": n},
			"hours":  map[string]any{"type": "integer", "minimum": 1, "maximum": 24},
		}, "reason"), false, func(args map[string]any, _ http.Header) *mcp.CallToolResult {
			if !s.ignorePause {
				s.paused = true
				s.reason, _ = args["reason"].(string)
			}
			return &mcp.CallToolResult{Content: text("backups paused"), StructuredContent: map[string]any{"paused": true}}
		})
	}
	s.setReasonMax(120)
	add("resume_backups", obj(map[string]any{}), false, func(map[string]any, http.Header) *mcp.CallToolResult {
		s.paused, s.reason = false, ""
		return &mcp.CallToolResult{Content: text("backups resumed"), StructuredContent: map[string]any{"paused": false}}
	})
	add("echo", obj(map[string]any{"text": map[string]any{"type": "string"}}, "text"), true, func(args map[string]any, _ http.Header) *mcp.CallToolResult {
		t, _ := args["text"].(string)
		return &mcp.CallToolResult{Content: text(t)}
	})
	add("fail", obj(map[string]any{}), false, func(map[string]any, http.Header) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: text("boom"), IsError: true}
	})
	add("slow", obj(map[string]any{}), true, func(map[string]any, http.Header) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: text("done")}
	})
	add("big", obj(map[string]any{}), true, func(map[string]any, http.Header) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: text(strings.Repeat("x", s.bigText))}
	})
	add("whoami", obj(map[string]any{}), true, func(_ map[string]any, hd http.Header) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: text("you are " + hd.Get("Authorization"))}
	})
	add("record", obj(map[string]any{
		"id":     map[string]any{"type": "integer", "maximum": 1e18},
		"amount": map[string]any{"type": "number", "maximum": 1e18},
		"data":   map[string]any{"type": "object"},
	}), false, func(map[string]any, http.Header) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: text("recorded")}
	})
	add("structured", obj(map[string]any{"json": map[string]any{"type": "string"}}, "json"), true, func(args map[string]any, _ http.Header) *mcp.CallToolResult {
		doc, _ := args["json"].(string)
		return &mcp.CallToolResult{Content: text("structured"), StructuredContent: json.RawMessage(doc)}
	})
	path := o.Path
	if path == "" {
		path = "/mcp"
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: o.JSONResponse})
	mux := http.NewServeMux()
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.mu.Lock()
		s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: string(body)})
		s.mu.Unlock()
		if tok := s.token(); tok != "" && r.Header.Get("Authorization") != "Bearer "+tok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone()})
		s.mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		http.NotFound(w, r)
	})
	if o.TLS {
		s.Server = httptest.NewTLSServer(mux)
	} else {
		s.Server = httptest.NewServer(mux)
	}
	return s
}

// SetToken changes the bearer token that the server requires.
func (s *Server) SetToken(tok string) {
	s.mu.Lock()
	s.Token = tok
	s.mu.Unlock()
}

func (s *Server) token() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Token
}

// Close releases blocked calls and stops the server.
func (s *Server) Close() {
	s.Release()
	s.Server.Close()
}

// Release lets calls of the tool "slow" finish.
func (s *Server) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.release:
	default:
		close(s.release)
	}
}

// Calls returns the tool calls so far.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// ClientInfos returns the client info of every initialize request so far.
func (s *Server) ClientInfos() []mcp.Implementation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.clients)
}

// Requests returns the HTTP requests so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// CallBodies returns the raw bodies of the tools/call requests so far.
func (s *Server) CallBodies() []string {
	var out []string
	for _, r := range s.Requests() {
		if strings.Contains(r.Body, `"method":"tools/call"`) {
			out = append(out, r.Body)
		}
	}
	return out
}

// State returns whether backups are paused and the reason.
func (s *Server) State() (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused, s.reason
}

// SetIgnorePause makes pause_backups answer without pausing.
func (s *Server) SetIgnorePause(v bool) {
	s.mu.Lock()
	s.ignorePause = v
	s.mu.Unlock()
}

// SetReasonMax changes the input schema of pause_backups: reason may then
// have at most n characters.
func (s *Server) SetReasonMax(n int) { s.setReasonMax(n) }

// SetBigText sets the size of the text that the tool "big" returns.
func (s *Server) SetBigText(n int) {
	s.mu.Lock()
	s.bigText = n
	s.mu.Unlock()
}
