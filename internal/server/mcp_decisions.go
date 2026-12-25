package server

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/engine"
)

// addDecisionTools adds the MCP tools of a client with the right
// ask_decision: ask a person a question with a few options and read the
// answer. They use the functions of the REST handlers (askDecision,
// readDecision), so the validation, the limits, the scoping to the client and
// the audit entry are the same on both paths. Nothing here can answer a
// decision: only a person does that, in a user session.
func (s *Server) addDecisionTools(srv *mcp.Server, p *principal) {
	s.add(srv, &mcp.Tool{Name: "approk_ask_decision",
		Description: "Ask a person (an approver) a question with 2 to 6 options, for example A or B, yes or no, or which variant. " +
			"Answers with decision_id, state, expires_at and view_url. The question is shown in a push notification on the lock screen: " +
			"put no secrets in it. Give the background as context (Markdown, kept as a document; images go in attachments and need the right share_document) or as document_id of a document you shared before, " +
			"and a ticket_url if there is one. Read the answer with approk_get_decision, or wait for the callback decision_answered. " +
			"A decision is answered once; it expires after ttl.",
		InputSchema: schema(obj{
			"question": obj{"type": "string", "minLength": 1, "maxLength": engine.MaxDecisionQuestion, "description": "one line, shown in the push notification"},
			"options": obj{"type": "array", "minItems": engine.MinDecisionOptions, "maxItems": engine.MaxDecisionOptions, "description": "the answers to pick from; at most one is recommended",
				"items": schema(obj{
					"key":         obj{"type": "string", "pattern": "^[a-z0-9][a-z0-9_-]{0,31}$", "description": "the answer you get back"},
					"label":       obj{"type": "string", "minLength": 1, "maxLength": engine.MaxDecisionLabel, "description": "the text on the button"},
					"recommended": obj{"type": "boolean"},
				}, "key", "label")},
			"context":       str(fmt.Sprintf("Markdown with the background, at most %d bytes; not together with document_id", s.cfg.Documents.MaxBytes)),
			"document_id":   str("a document you shared before (approk_share_document); not together with context"),
			"attachments":   s.attachmentsSchema(),
			"ticket_url":    obj{"type": "string", "maxLength": engine.MaxTicketURL, "description": "absolute https:// URL without user info and fragment"},
			"ttl":           str(fmt.Sprintf("how long the decision stays open, a duration such as 2h; at least 1m, at most %s, default %s", s.cfg.Decisions.MaxTTL.D(), s.cfg.Decisions.DefaultTTL.D())),
			"allow_comment": obj{"type": "boolean", "description": "whether the answer may carry a comment (default true)"},
		}, "question", "options")},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in engine.DecisionRequest
			if err := args(req, &in); err != nil {
				return nil, err
			}
			return s.askDecision(ctx, p.client, in)
		})

	s.add(srv, &mcp.Tool{Name: "approk_get_decision",
		Description: "Read a decision of this client: state (open, answered, expired), the options and, once answered, the answer (key, label, comment, answered_at).",
		InputSchema: schema(obj{"decision_id": str("the decision_id of approk_ask_decision")}, "decision_id"),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				DecisionID string `json:"decision_id"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			return s.readDecision(ctx, p, in.DecisionID)
		})
}
