package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// A decision is a question of an API client to a person with a few options
// (docs/api.md, "Decisions"). It is answered once, by a user session of an
// approver or admin; no token can answer.

func (s *Server) routesDecisions() {
	m := s.mux
	m.HandleFunc("POST /api/v1/decisions", s.api(anyCaller, s.apiAskDecision))
	m.HandleFunc("GET /api/v1/decisions", s.api(anyCaller, s.apiDecisions))
	m.HandleFunc("GET /api/v1/decisions/{id}", s.api(anyCaller, s.apiDecision))
	m.HandleFunc("POST /api/v1/decisions/{id}/answer", s.api(approverReq, s.apiAnswerDecision))
}

// decisionURL is the page of a decision (it comes with the web interface).
func (s *Server) decisionURL(id string) string {
	return strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/decisions/" + id
}

// decisionView is a decision as the API shows it. The user who answered is
// only shown to a user (forUser).
func decisionView(d *store.Decision, forUser bool) obj {
	out := obj{
		"id": d.ID, "state": d.State, "question": d.Question, "options": d.Options,
		"context_document_id": d.DocumentID, "ticket_url": d.TicketURL, "allow_comment": d.AllowComment,
		"created_at": d.CreatedAt, "expires_at": d.ExpiresAt,
	}
	if d.State == store.DecisionAnswered {
		label := ""
		for _, o := range d.Options {
			if o.Key == d.AnswerKey {
				label = o.Label
			}
		}
		ans := obj{"key": d.AnswerKey, "label": label, "comment": d.AnswerNote, "answered_at": d.AnsweredAt}
		if forUser {
			ans["answered_by"] = d.AnsweredBy
		}
		out["answer"] = ans
	}
	return out
}

// askDecision is the one path of REST and MCP for a new decision.
func (s *Server) askDecision(ctx context.Context, c *store.Client, in engine.DecisionRequest) (obj, error) {
	d, err := s.e.AskDecision(ctx, c, in)
	if err != nil {
		return nil, err
	}
	return obj{"decision_id": d.ID, "state": d.State, "expires_at": d.ExpiresAt, "view_url": s.decisionURL(d.ID)}, nil
}

// readDecision is the one path of REST and MCP for reading one decision: a
// client needs the right and sees its own, a user sees all.
func (s *Server) readDecision(ctx context.Context, p *principal, id string) (obj, error) {
	clientID, err := s.decisionReader(p)
	if err != nil {
		return nil, err
	}
	d, err := s.e.Decision(ctx, id, clientID)
	if err != nil {
		return nil, err
	}
	return decisionView(d, p.user != nil), nil
}

// decisionReader returns the client ID to filter by (empty for a user), or
// the refusal of a client without the right.
func (s *Server) decisionReader(p *principal) (string, error) {
	if p.client == nil {
		return "", nil
	}
	if !p.client.Permissions.AskDecision {
		return "", errf(http.StatusForbidden, "forbidden", "client lacks the ask_decision right")
	}
	return p.client.ID, nil
}

func (s *Server) apiAskDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	if p.client == nil {
		return errf(http.StatusForbidden, "forbidden", "decisions are asked by API clients")
	}
	var in engine.DecisionRequest
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	out, err := s.askDecision(r.Context(), p.client, in)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, out)
	return nil
}

func (s *Server) apiDecisions(w http.ResponseWriter, r *http.Request, p *principal) error {
	clientID, err := s.decisionReader(p)
	if err != nil {
		return err
	}
	ds, err := s.e.Decisions(r.Context(), clientID, r.URL.Query().Get("state"))
	if err != nil {
		return err
	}
	out := make([]obj, len(ds))
	for i, d := range ds {
		out[i] = decisionView(d, p.user != nil)
	}
	writeJSON(w, http.StatusOK, obj{"decisions": out})
	return nil
}

func (s *Server) apiDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	out, err := s.readDecision(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) apiAnswerDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Key     string `json:"key"`
		Comment string `json:"comment"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	d, err := s.e.AnswerDecision(r.Context(), r.PathValue("id"), in.Key, in.Comment, p.user.Username)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, decisionView(d, true))
	return nil
}
