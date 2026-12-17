package server

import (
	"context"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// addReviewTools adds the MCP tools of a reviewer: list, read and answer the
// reviews that are asked of the calling client (SPEC 9.5). They are only
// added for a client with the right "review". They use the functions of the
// REST handlers (reviewList, reviewDetail, reviewAnswer), so the data, the
// masking, the binding to the hashes, the 409 rules and the audit entry
// review_submitted are the same on both paths.
//
// A review is a hint: nothing here approves, denies or blocks a run, and the
// answer needs no right of an approver.
func (s *Server) addReviewTools(srv *mcp.Server, p *principal) {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}

	s.add(srv, &mcp.Tool{Name: "approk_list_reviews",
		Description: "List the reviews that are asked of this client: by default the open ones (no answer yet, the run still waits for a decision), " +
			"newest first, at most 100. Each has id, run_id, action, kind, title, state, requested_at and run_state. " +
			"Read one with approk_get_review and answer it with approk_answer_review. A review is a hint for the approver; it never approves.",
		InputSchema: schema(obj{
			"state": obj{"type": "string", "enum": []string{store.ReviewRequested, store.ReviewOK, store.ReviewFailed},
				"description": "only reviews in this state (newest first, at most 100 of them); ok and failed look at every answered review, also of runs that are decided"},
			"all": obj{"type": "boolean", "description": "every review of this client, also answered ones and those of runs that are decided"},
		}), Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				State string `json:"state"`
				All   bool   `json:"all"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			switch in.State {
			case "", store.ReviewRequested:
			case store.ReviewOK, store.ReviewFailed:
				in.All = true // an answered review is not open
			default:
				return nil, errf(http.StatusBadRequest, "bad_request", `state must be "requested", "ok" or "failed"`)
			}
			out, err := s.reviewList(ctx, p, in.All, in.State)
			if err != nil {
				return nil, err
			}
			return obj{"reviews": out}, nil
		})

	s.add(srv, &mcp.Tool{Name: "approk_get_review",
		Description: "One review of this client with what it is about, exactly as GET /api/v1/reviews/{id}: the review (with code_hash and params_hash to repeat in the answer), " +
			"valid (false when the run no longer has this code and these parameters), the run with masked parameters (a secret one is ***; the real values are never shown), " +
			"the archived action with its complete code, approval (state and expires_at: until when the run waits; after that an answer is refused with conflict), " +
			"and dry_run_log (the last 300 lines of the plan of the dry run, secret values masked) with dry_run_log_truncated (true when older lines were left out). " +
			"Review the code, not only the title.",
		InputSchema: schema(obj{"review_id": str("review ID (id of approk_list_reviews)")}, "review_id"), Annotations: ro},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				ID string `json:"review_id"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			return s.reviewDetail(ctx, p, in.ID)
		})

	s.add(srv, &mcp.Tool{Name: "approk_answer_review",
		Description: fmt.Sprintf("Answer a review asked of this client: result ok or failed, a comment (required for failed, at most %d characters), ", engine.MaxReviewComment) +
			"and the code_hash and params_hash of the review you looked at (from approk_get_review). " +
			"The error conflict is the signal that the review is decided or expired (the run no longer waits) or that the hashes are not those of the review and the run: " +
			"it is not a fault of the call. Read the review again with approk_get_review (run.state and approval show which case it is) and answer again only if the run still waits. " +
			"You can change your answer while the run waits. This is a hint for the approver and never approves or blocks a run.",
		InputSchema: schema(obj{
			"review_id":   str("review ID"),
			"result":      obj{"type": "string", "enum": []string{store.ReviewOK, store.ReviewFailed}},
			"comment":     obj{"type": "string", "maxLength": engine.MaxReviewComment, "description": "what is wrong (required for failed)"},
			"code_hash":   str("code_hash of the review"),
			"params_hash": str("params_hash of the review"),
		}, "review_id", "result", "code_hash", "params_hash"), Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)}},
		func(ctx context.Context, req *mcp.CallToolRequest) (any, error) {
			var in struct {
				ID         string `json:"review_id"`
				Result     string `json:"result"`
				Comment    string `json:"comment"`
				CodeHash   string `json:"code_hash"`
				ParamsHash string `json:"params_hash"`
			}
			if err := args(req, &in); err != nil {
				return nil, err
			}
			v, err := s.reviewAnswer(ctx, p, in.ID, engine.ReviewInput{Result: in.Result, Comment: in.Comment, CodeHash: in.CodeHash, ParamsHash: in.ParamsHash})
			if err != nil {
				return nil, err
			}
			return obj{"review": v}, nil
		})
}
