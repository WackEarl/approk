package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// maxWait caps wait_seconds; it stays below the HTTP write timeout.
const maxWait = 90

// mcpHandler serves MCP over Streamable HTTP. Only API clients (bearer
// tokens) may use it; every request builds a server whose tool list matches
// the client's rights. Approvals are never offered over MCP.
func (s *Server) mcpHandler() http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, _ := r.Context().Value(principalKey{}).(*principal)
		if p == nil {
			return nil
		}
		return s.newMCPServer(p)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := s.identify(r)
		if p == nil || p.client == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="approk"`)
			writeError(w, errf(http.StatusUnauthorized, "unauthorized", "MCP needs a client token (Authorization: Bearer)"))
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

type principalKey struct{}

type obj = map[string]any

func schema(props obj, required ...string) obj {
	s := obj{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func str(desc string) obj { return obj{"type": "string", "description": desc} }

var waitProp = obj{"type": "integer", "minimum": 0, "maximum": maxWait,
	"description": fmt.Sprintf("wait up to this many seconds (max %d) for the run to finish; 0 answers at once", maxWait)}

var docProp = str("optional ID of a shared document (see approk documents) that the approver reads with the approval, for example a design or a spec; it must exist")

var dryRunProp = obj{"type": "boolean", "description": "run the parts with dry_run: true as a dry run first and add their plan to the request; the request then goes on as usual (with approval: none the action runs for real)"}

var ttlProp = str("optional shorter time to live of the approval, a duration such as 15m or 2h (at least 1m; longer than approvals.ttl is capped to it)")

// partLanguages are the values of language: scripts, then one language for each
// of the executors that take no scripts.
var partLanguages = []string{"bash", "sh", "python", "docker", "http", "mcp"}

// scriptSchema describes the submission of approk_submit_script. It only helps
// to fill it in; the checks are those of the server. So it takes whatever the
// server takes: other properties, and null for what is optional. No property is
// in "required", so that a missing one still gets the message of the server.
func scriptSchema(ticket obj) obj {
	opt := func(typ, desc string) obj { return obj{"type": []string{typ, "null"}, "description": desc} }
	open := func(desc string, props obj) obj {
		return obj{"type": []string{"object", "null"}, "description": desc, "properties": props, "additionalProperties": true}
	}
	list := func(desc string, items obj) obj {
		return obj{"type": []string{"array", "null"}, "description": desc, "items": items}
	}
	text := obj{"type": "string"}
	test := func(desc string) obj {
		return open(desc, obj{
			"run": str("script, exit 0 = passed"), "retries": opt("integer", "number of tries"),
			"interval": opt("string", "time between two tries, a duration such as 5s"), "timeout": opt("string", "limit of one try, a duration such as 30s"),
		})
	}
	step := func(desc string) obj {
		return open(desc, obj{
			"run": str("script"), "timeout": opt("string", "a duration such as 2m"), "test": test("test of this script"),
		})
	}
	part := obj{"type": "object", "additionalProperties": true, "properties": obj{
		"id":              str("required, unique in the submission"),
		"title":           str("required, heading of the part"),
		"purpose":         str("required, what the part is for, one sentence"),
		"category":        obj{"type": "string", "enum": []string{string(action.Safe), string(action.Reversible), string(action.Irreversible)}, "description": "required; safe changes nothing, reversible needs test and revert, irreversible needs test"},
		"executor":        str("required, alias of an executor in the configuration that takes ad-hoc scripts"),
		"language":        obj{"type": "string", "enum": partLanguages, "description": "required; bash, sh or python on script and ssh executors, otherwise the name of the executor type"},
		"targets":         list("locks, for example container:web", text),
		"inputs":          list("names of outputs of earlier parts", text),
		"outputs":         list("names of values for later parts", text),
		"timeout":         opt("string", "a duration such as 2m"),
		"code":            str("required, the script; the approver reads it in full"),
		"precheck":        opt("string", "script, exit 0 = nothing to do, the part is skipped"),
		"test":            test("test after the code; required for reversible and irreversible"),
		"revert":          step("undoes the part; required for reversible, only there"),
		"backup":          step("runs before the code; only for irreversible"),
		"dry_run":         opt("boolean", "true: the part also runs in a dry run, before the approval, with APPROK_DRY_RUN=1"),
		"restarts_approk": opt("boolean", "true: the code restarts approk itself"),
	}}
	file := obj{"type": "object", "additionalProperties": true, "properties": obj{
		"name": str("required"), "content": opt("string", "UTF-8 text"), "content_base64": opt("string", "binary content"),
	}}
	return obj{"type": "object", "additionalProperties": true, "properties": obj{
		"title":        str("required, short title"),
		"reason":       str("required, why this is needed, one sentence"),
		"params":       obj{"type": []string{"object", "null"}, "description": "parameters by name, each a text; a script reads APPROK_PARAM_<NAME>", "additionalProperties": obj{"type": []string{"string", "null"}}},
		"parts":        obj{"type": "array", "description": "required, the steps in their order", "items": part},
		"files":        list("files for the scripts, in $APPROK_WORKDIR/files/", file),
		"dry_run":      opt("boolean", dryRunProp["description"].(string)),
		"wait_seconds": waitProp, "approval_ttl": ttlProp, "document_id": docProp, "ticket": ticket,
	}}
}

// toolResult turns a value or an error into an MCP result. Errors are tool
// errors so the model can read and correct them.
func (s *Server) toolResult(v any, err error) (*mcp.CallToolResult, error) {
	if err != nil {
		ae := s.toAPIError(err)
		msg := ae.code + ": " + ae.msg
		if list, ok := ae.details.([]string); ok {
			msg += ": " + strings.Join(list, "; ")
		} else if ae.details != nil {
			msg += fmt.Sprintf(": %v", ae.details)
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, nil
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}, StructuredContent: json.RawMessage(b)}, nil
}

func args(req *mcp.CallToolRequest, v any) error {
	raw := req.Params.Arguments
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber() // a float64 would round large integers in parameter values
	if err := dec.Decode(v); err != nil {
		return errf(http.StatusBadRequest, "bad_request", "invalid arguments: "+err.Error())
	}
	return nil
}

// limit returns n capped at 1000, or d when n is not positive.
func limit(n, d int) int {
	if n <= 0 {
		return d
	}
	return min(n, 1000)
}

type tool func(ctx context.Context, req *mcp.CallToolRequest) (any, error)

// attachmentsSchema describes the images of a markdown document, for
// approk_share_document and approk_ask_decision. The path form is only
// offered where documents.import_dir is set.
func (s *Server) attachmentsSchema() obj {
	props := obj{
		"name": str("file name used in the markdown; default: the file name of path"),
		"mime": obj{"type": "string", "enum": []string{"image/png", "image/jpeg", "image/gif", "image/webp"}, "description": "image type; default: found in the bytes, must match them if given"},
		"data": str("base64 data (or path, not both)"),
		"alt":  obj{"type": "string", "maxLength": docs.MaxAltRunes, "description": "alt text when the markdown has none"},
	}
	desc := fmt.Sprintf("images shown by the markdown as ![alt](name); every image that is shown needs alt text; at most %d, %d bytes each", s.cfg.Documents.MaxImages, s.cfg.Documents.MaxImageBytes)
	if s.cfg.Documents.ImportDir != "" {
		props["path"] = str("a file below your own import directory, relative (for example shot/before.png); no image data goes through the tool call (or data, not both)")
	}
	return obj{"type": "array", "maxItems": s.cfg.Documents.MaxImages, "description": desc, "items": schema(props)}
}

func (s *Server) add(srv *mcp.Server, t *mcp.Tool, f tool) {
	srv.AddTool(t, func(ctx context.Context, req *mcp.CallToolRequest) (res *mcp.CallToolResult, err error) {
		// The SDK runs tools in goroutines of its own, out of reach of the
		// recover of net/http: without this one a panic would end approk.
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("MCP tool panicked", "tool", t.Name, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
				res, err = s.toolResult(nil, errf(http.StatusInternalServerError, "internal", "internal error"))
			}
		}()
		return s.toolResult(f(ctx, req))
	})
}

// paramSchema builds a typed JSON schema for an action's parameters.
func (s *Server) paramSchema(a *action.Action) obj {
	props, req := obj{}, []string{}
	for _, p := range a.Params {
		ps := obj{}
		if p.Description != "" {
			ps["description"] = p.Description
		}
		switch p.Type {
		case "int":
			ps["type"] = "integer"
		case "number":
			ps["type"] = "number"
		case "bool":
			ps["type"] = "boolean"
		case "choice":
			ps["type"], ps["enum"] = "string", p.Values
		default:
			ps["type"] = "string"
			if p.Pattern != "" {
				ps["pattern"] = p.Pattern
			}
			if p.MinLen != nil {
				ps["minLength"] = *p.MinLen
			}
			if p.MaxLen != nil {
				ps["maxLength"] = *p.MaxLen
			}
		}
		if p.Type == "int" || p.Type == "number" {
			if p.Min != nil {
				ps["minimum"] = *p.Min
			}
			if p.Max != nil {
				ps["maximum"] = *p.Max
			}
		}
		if p.Default != nil && !p.Secret {
			ps["default"] = p.Default
		}
		props[p.Name] = ps
		if p.Required && p.Default == nil {
			req = append(req, p.Name)
		}
	}
	return schema(obj{
		"params":       schema(props, req...),
		"reason":       str("why the action is needed (shown to the approver)"),
		"ticket":       s.ticketProp(),
		"dry_run":      dryRunProp,
		"approval_ttl": ttlProp,
		"document_id":  docProp,
		"wait_seconds": waitProp,
	})
}

type runInput struct {
	Action      string         `json:"action"`
	Params      map[string]any `json:"params"`
	Reason      string         `json:"reason"`
	Ticket      string         `json:"ticket"`
	DryRun      bool           `json:"dry_run"`
	ApprovalTTL string         `json:"approval_ttl"`
	DocumentID  string         `json:"document_id"`
	WaitSeconds int            `json:"wait_seconds"`
}

// created reports a new run, optionally waiting for it to finish.
func (s *Server) created(ctx context.Context, c *engine.Created, wait int) (any, error) {
	if wait > maxWait {
		wait = maxWait
	}
	if wait > 0 {
		deadline := time.Now().Add(time.Duration(wait) * time.Second)
		t := time.NewTicker(s.MCPWaitPoll)
		defer t.Stop()
	poll:
		for time.Now().Before(deadline) {
			if r, err := s.st.GetRun(ctx, c.Run.ID); err == nil && store.Final(r.State) {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-s.closing:
				break poll // shutting down: answer with the state as it is
			case <-t.C:
			}
		}
	}
	resp := runResponse{RunID: c.Run.ID, State: c.Run.State, Warnings: nonNil(c.Warnings), Deduped: c.Deduped}
	out := obj{}
	if r, err := s.st.GetRun(ctx, c.Run.ID); err == nil {
		resp.State = r.State
		if store.Final(r.State) {
			out["run"] = r
		}
	}
	if ap, err := s.st.ApprovalByRun(ctx, c.Run.ID); err == nil {
		resp.ApprovalURL = strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/approvals/" + ap.ID
		resp.ReviewHoldUntil = holdUntil(ap)
	}
	out["run_id"], out["state"], out["warnings"] = resp.RunID, resp.State, resp.Warnings
	if resp.ApprovalURL != "" {
		out["approval_url"] = resp.ApprovalURL
	}
	if resp.ReviewHoldUntil != nil {
		out["review_hold_until"] = resp.ReviewHoldUntil
	}
	if resp.Deduped {
		out["deduped"] = true
	}
	out["run_url"] = strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/runs/" + resp.RunID
	return out, nil
}

func (s *Server) newMCPServer(p *principal) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "approk", Version: s.version}, &mcp.ServerOptions{
		Instructions: "approk runs actions after human approval. Requests return at once with run_id, state and " +
			"approval_url; a person approves in the approk web UI. Approvals are never possible over MCP.",
	})
	perms := p.client.Permissions
	cat := s.e.Catalog()

	s.add(srv, &mcp.Tool{Name: "approk_list_actions", Description: "List the fixed actions this client may request, with parameters, categories and approval mode.",
		InputSchema: schema(obj{}), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(_ context.Context, _ *mcp.CallToolRequest) (any, error) {
			c := s.e.Catalog()
			var out []actionSummary
			for _, a := range visibleActions(p, c) {
				out = append(out, summarize(a, c).forCaller(p))
			}
			return obj{"actions": nonNil(out)}, nil
		})

	request := func(ctx context.Context, in runInput) (any, error) {
		if _, _, err := s.lookupAction(p, in.Action); err != nil {
			return nil, err
		}
		rq := p.requester()
		rq.DocumentID = in.DocumentID
		var err error
		if rq.ApprovalTTL, err = engine.ParseApprovalTTL(in.ApprovalTTL); err != nil {
			return nil, err
		}
		c, err := s.e.RequestFixed(ctx, rq, in.Action, in.Params, in.Reason, in.Ticket, in.DryRun)
		if err != nil {
			return nil, err
		}
		return s.created(ctx, c, in.WaitSeconds)
	}

	if len(perms.Actions) > 0 {
		for _, a := range visibleActions(p, cat) {
			if a.MCP != nil && a.MCP.Expose != nil && !*a.MCP.Expose {
				continue
			}
			if summarize(a, cat).State != store.SavedActive {
				continue
			}
			id := a.ID
			desc := a.Title
			if a.Description != "" {
				desc += ": " + a.Description
			}
			sum := summarize(a, cat)
			desc += fmt.Sprintf(" (categories: %s; approval: %s)", strings.Join(sum.Categories, ", "), approvalLabel(sum))
			s.add(srv, &mcp.Tool{Name: "action_" + id, Title: a.Title, Description: desc, InputSchema: s.paramSchema(a)},
				func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
					var in runInput
					if err := args(req, &in); err != nil {
						return nil, err
					}
					in.Action = id
					return request(ctx, in)
				})
		}
		s.add(srv, &mcp.Tool{Name: "approk_run_action", Description: "Request a fixed action by ID (generic form of the action_<id> tools).",
			InputSchema: schema(obj{
				"action": str("action ID"), "params": obj{"type": "object", "description": "parameter values"},
				"reason": str("why the action is needed"), "ticket": s.ticketProp(),
				"dry_run": dryRunProp, "approval_ttl": ttlProp, "document_id": docProp, "wait_seconds": waitProp,
			}, "action")},
			func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				var in runInput
				if err := args(req, &in); err != nil {
					return nil, err
				}
				return request(ctx, in)
			})
	}

	if perms.SubmitAdhoc {
		s.add(srv, &mcp.Tool{Name: "approk_submit_script",
			Description: "Submit an ad-hoc action (title, reason, parts with code, category, test and revert) for one-time approval. " +
				"Same JSON format as POST /api/v1/runs. Optional wait_seconds and approval_ttl. " +
				"One open request per title and client: a second one with the same title is refused with the run id of the first.",
			InputSchema: scriptSchema(s.ticketProp())},
			func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				var raw map[string]json.RawMessage
				if err := args(req, &raw); err != nil {
					return nil, err
				}
				wait := 0
				if w, ok := raw["wait_seconds"]; ok {
					_ = json.Unmarshal(w, &wait) // an invalid value means: do not wait
					delete(raw, "wait_seconds")
				}
				b, _ := json.Marshal(raw)
				var sub action.Submission
				dec := json.NewDecoder(bytes.NewReader(b))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&sub); err != nil {
					return nil, errf(http.StatusBadRequest, "bad_request", "invalid submission: "+err.Error())
				}
				c, err := s.e.SubmitAdhoc(ctx, p.requester(), &sub)
				if err != nil {
					return nil, err
				}
				return s.created(ctx, c, wait)
			})
	}

	if perms.SubmitAction {
		s.add(srv, &mcp.Tool{Name: "approk_submit_action",
			Description: "Submit an action definition to be saved as a fixed action after human review. " +
				"definition is the action in the same format as YAML actions (as a JSON object or a YAML string). " +
				"The language of a part is one of " + strings.Join(partLanguages, ", ") + ".",
			InputSchema: schema(obj{"definition": obj{"type": []string{"object", "string"}, "description": "action definition"}}, "definition")},
			func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				var in struct {
					Definition json.RawMessage `json:"definition"`
				}
				if err := args(req, &in); err != nil {
					return nil, err
				}
				body := []byte(in.Definition)
				var asString string
				if json.Unmarshal(in.Definition, &asString) == nil {
					body = []byte(asString)
				}
				v, dedup, err := s.e.SubmitAction(ctx, p.requester(), body)
				if err != nil {
					return nil, err
				}
				return obj{"submission_id": v.ID, "action_id": v.ActionID, "state": v.State, "version_no": v.VersionNo,
					"warnings": nonNil(v.Warnings), "deduped": dedup,
					"approval_url": strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/submissions/" + v.ID}, nil
			})
		s.add(srv, &mcp.Tool{Name: "approk_get_action_submission", Description: "State of a submitted action version (pending, active, superseded, denied, expired).",
			InputSchema: schema(obj{"submission_id": str("submission ID")}, "submission_id"), Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				var in struct {
					ID string `json:"submission_id"`
				}
				if err := args(req, &in); err != nil {
					return nil, err
				}
				v, err := s.st.SavedVersionByID(ctx, in.ID)
				if err != nil {
					return nil, err
				}
				if v.ClientID != p.client.ID {
					return nil, engine.ErrNotFound
				}
				return obj{"submission": v}, nil
			})
	}

	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	s.add(srv, &mcp.Tool{Name: "approk_get_run", Description: "State of a run: parts, exit codes, test results, revert, run_url.",
		InputSchema: schema(obj{"run_id": str("run ID")}, "run_id"), Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				ID string `json:"run_id"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			run, err := s.visibleRun(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			out := obj{"run": run, "run_url": strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/runs/" + run.ID}
			if ap, err := s.st.ApprovalByRun(ctx, run.ID); err == nil {
				out["approval_state"] = ap.State
			}
			return out, nil
		})
	s.add(srv, &mcp.Tool{Name: "approk_get_logs", Description: "Log of a run or of one part (last lines).",
		InputSchema: schema(obj{"run_id": str("run ID"), "part": str("part ID (empty: whole run)"),
			"max_lines": obj{"type": "integer", "minimum": 1, "maximum": 1000}, "dry_run": obj{"type": "boolean", "description": "log of the dry run"}}, "run_id"),
		Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				ID       string `json:"run_id"`
				Part     string `json:"part"`
				MaxLines int    `json:"max_lines"`
				DryRun   bool   `json:"dry_run"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			run, err := s.visibleRun(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			a, _ := engine.LoadArchivedAction(run)
			text, truncated, err := readLog(run, a, in.Part, limit(in.MaxLines, 500), in.DryRun)
			if err != nil {
				return nil, err
			}
			return obj{"run_id": run.ID, "part": in.Part, "log": text, "truncated": truncated}, nil
		})
	s.add(srv, &mcp.Tool{Name: "approk_list_runs", Description: "List own runs (all runs with read_all_runs), newest first.",
		InputSchema: schema(obj{"state": str("comma-separated states"), "action": str("action ID"),
			"limit": obj{"type": "integer", "minimum": 1, "maximum": 1000}}), Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				State  string `json:"state"`
				Action string `json:"action"`
				Limit  int    `json:"limit"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			f := store.RunFilter{ActionID: in.Action, Limit: limit(in.Limit, 50)}
			if in.State != "" {
				f.States = strings.Split(in.State, ",")
			}
			if !perms.ReadAllRuns {
				f.ClientID = p.client.ID
			}
			runs, err := s.st.ListRuns(ctx, f)
			return obj{"runs": nonNil(runs)}, err
		})
	s.add(srv, &mcp.Tool{Name: "approk_get_approval", Description: "State of the approval of a run (read only; approving is only possible in the web UI).",
		InputSchema: schema(obj{"run_id": str("run ID")}, "run_id"), Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				ID string `json:"run_id"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			run, err := s.visibleRun(ctx, p, in.ID)
			if err != nil {
				return nil, err
			}
			ap, err := s.st.ApprovalByRun(ctx, run.ID)
			if errors.Is(err, store.ErrNotFound) {
				return obj{"run_id": run.ID, "approval": nil, "note": "this run needs no approval"}, nil
			}
			if err != nil {
				return nil, err
			}
			out := obj{"id": ap.ID, "state": ap.State, "expires_at": ap.ExpiresAt,
				"decided_by": ap.DecidedBy, "decided_at": ap.DecidedAt, "comment": ap.Comment, "deny_reason": ap.DenyReason,
				"approvals_given": ap.Given, "approvals_required": s.e.RequiredApprovals()}
			if t := holdUntil(ap); t != nil {
				out["review_hold_until"] = t
			} else if !ap.ReleasedAt.IsZero() {
				out["review_released_at"] = ap.ReleasedAt // the approvers were told then
			}
			return obj{"run_id": run.ID, "approval": out,
				"approval_url": strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/approvals/" + ap.ID}, nil
		})

	if perms.Cancel {
		s.add(srv, &mcp.Tool{Name: "approk_cancel_run", Description: "Cancel an own run that has not finished. A run that still waits for approval ends as cancelled and leaves the approvers' inbox (nobody denied it); a running run is stopped and reverted. Needs the permission cancel; only your own runs.",
			InputSchema: schema(obj{"run_id": str("run ID")}, "run_id"), Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)}},
			func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				var in struct {
					ID string `json:"run_id"`
				}
				if err := args(req, &in); err != nil {
					return nil, err
				}
				run, err := s.visibleRun(ctx, p, in.ID)
				if err != nil {
					return nil, err
				}
				if run.ClientID != p.client.ID {
					return nil, errf(http.StatusForbidden, "forbidden", "client may only cancel its own runs")
				}
				if err := s.e.Cancel(ctx, run.ID, p.actor()); err != nil {
					return nil, err
				}
				return obj{"status": "cancel requested", "run_id": run.ID}, nil
			})
	}

	if perms.ReadAudit {
		s.add(srv, &mcp.Tool{Name: "approk_search_audit", Description: "Search the audit log.",
			InputSchema: schema(obj{"q": str("full-text query"), "actor": str("actor, e.g. client:<name>"), "event": str("event name"),
				"run_id": str("run ID"), "action": str("action ID"), "from": str("RFC 3339 start time"), "to": str("RFC 3339 end time"),
				"limit": obj{"type": "integer", "minimum": 1, "maximum": 1000}}), Annotations: ro},
			func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				var in struct {
					Q, Actor, Event, Action, From, To string
					RunID                             string `json:"run_id"`
					Limit                             int
				}
				if err := args(req, &in); err != nil {
					return nil, err
				}
				f := store.AuditFilter{Query: in.Q, Actor: in.Actor, Event: in.Event, RunID: in.RunID, ActionID: in.Action, Limit: limit(in.Limit, 200)}
				for _, b := range []struct {
					src string
					dst *time.Time
				}{{in.From, &f.From}, {in.To, &f.To}} {
					if b.src == "" {
						continue
					}
					t, err := time.Parse(time.RFC3339, b.src)
					if err != nil {
						return nil, errf(http.StatusBadRequest, "bad_request", "from/to must be RFC 3339 times")
					}
					*b.dst = t
				}
				es, err := s.st.SearchAudit(ctx, f)
				return obj{"entries": nonNil(es)}, err
			})
	}

	if perms.Review {
		s.addReviewTools(srv, p)
	}

	if perms.AskDecision {
		s.addDecisionAskTool(srv, p)
	}
	if perms.AskDecision || perms.ReadAllDecisions {
		s.addDecisionReadTools(srv, p)
	}

	if perms.ShareDocument {
		s.add(srv, &mcp.Tool{Name: "approk_share_document",
			Description: fmt.Sprintf("Share a read-only document (markdown, text or image) for people to view in the approk UI. "+
				"Nothing is executed. Images and attachments are base64 or, where the server allows it, a file path. "+
				"Limit %d bytes of text and %d bytes per image.", s.cfg.Documents.MaxBytes, s.cfg.Documents.MaxImageBytes),
			InputSchema: schema(obj{
				"title":       str("one-line title"),
				"format":      obj{"type": "string", "enum": []string{docs.FormatMarkdown, docs.FormatText, docs.FormatImage}},
				"content":     str("text, or base64 data for format image"),
				"mime":        obj{"type": "string", "enum": []string{"image/png", "image/jpeg", "image/gif", "image/webp"}, "description": "image type (format image only)"},
				"attachments": s.attachmentsSchema(),
			}, "title", "format", "content")},
			func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
				var in docs.Input
				if err := args(req, &in); err != nil {
					return nil, err
				}
				d, err := s.shareDocument(ctx, p.client, in)
				if err != nil {
					return nil, err
				}
				return obj{"document_id": d.ID, "view_url": s.docURL(d.ID)}, nil
			})
	}
	return srv
}
