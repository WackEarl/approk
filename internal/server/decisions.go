package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ticket"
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
	m.HandleFunc("POST /api/v1/decisions/{id}/undo", s.api(approverReq, s.apiUndoDecision))
	m.HandleFunc("POST /api/v1/decisions/{id}/cancel", s.api(anyCaller, s.apiCancelDecision))
}

// decisionURL is the page of a decision (it comes with the web interface).
func (s *Server) decisionURL(id string) string {
	return strings.TrimRight(s.cfg.Server.BaseURL, "/") + "/decisions/" + id
}

// decisionView is a decision as the API shows it. The user who answered, and
// until when the answer can be taken back, are only shown to a user (forUser).
// Whether a provisional answer is in d at all is decided by the engine.
// ticket is the ticket as it is stored, ticket_url its link, if it has one.
func (s *Server) decisionView(d *store.Decision, forUser bool) obj {
	out := obj{
		"id": d.ID, "state": d.State, "question": d.Question, "options": d.Options,
		"context_document_id": d.DocumentID, "ticket": d.TicketURL, "ticket_url": ticket.Link(s.cfg.Tickets.BaseURL, d.TicketURL), "allow_comment": d.AllowComment,
		"multiple": d.Multiple, "min_choices": d.MinChoices, "max_choices": d.MaxChoices, "allow_other": d.AllowOther,
		"created_at": d.CreatedAt, "expires_at": d.ExpiresAt,
	}
	if d.State == store.DecisionAnswered {
		// key and label are text also for several options; the lists are the
		// exact form, because a label can hold a comma.
		labels := d.AnswerLabels()
		ans := obj{"key": d.AnswerKey, "label": strings.Join(labels, ", "), "keys": d.AnswerKeys(), "labels": labels, "comment": d.AnswerNote, "answered_at": d.AnsweredAt}
		if d.AnsweredOther() {
			ans["other"] = true // none of the options: the comment is the answer
		}
		if forUser {
			ans["answered_by"] = d.AnsweredBy
		}
		out["answer"] = ans
		if forUser && !d.AnswerFinalAt.IsZero() {
			out["undo_until"] = d.AnswerFinalAt
		}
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

// cancelDecision is the one path of REST and MCP for withdrawing a decision:
// only the client that asked can do it.
func (s *Server) cancelDecision(ctx context.Context, p *principal, id string) (obj, error) {
	if p.client == nil {
		return nil, errf(http.StatusForbidden, "forbidden", "a decision is withdrawn by the API client that asked it")
	}
	d, err := s.e.CancelDecision(ctx, p.client, id)
	if err != nil {
		return nil, err
	}
	return s.decisionFor(p, d, s.clientNames(ctx)), nil
}

// decisionFor is a decision as the caller p sees it in a list or on its own:
// decisionView with the client that asked, the page, and for a client whether
// the decision is its own.
func (s *Server) decisionFor(p *principal, d *store.Decision, names map[string]string) obj {
	out := s.decisionView(d, p.user != nil)
	out["client"], out["view_url"] = names[d.ClientID], s.decisionURL(d.ID)
	if p.client != nil {
		out["own"] = d.ClientID == p.client.ID
	}
	return out
}

// decisionList is the answer of REST and MCP with a list of decisions.
func (s *Server) decisionList(ctx context.Context, p *principal, ds []*store.Decision, more bool) obj {
	names := s.clientNames(ctx)
	out := make([]obj, len(ds))
	for i, d := range ds {
		out[i] = s.decisionFor(p, d, names)
	}
	return obj{"decisions": out, "more": more}
}

// listDecisions is the one path of REST and MCP for a list with filters. It
// sets the client of the search; mine leaves out the decisions of others that
// the caller may see.
func (s *Server) listDecisions(ctx context.Context, p *principal, in engine.DecisionSearch, mine bool) (obj, error) {
	clientID, err := s.decisionReader(p)
	if err != nil {
		return nil, err
	}
	if mine {
		if p.client == nil {
			return nil, errf(http.StatusBadRequest, "validation_failed", "mine is for API clients: a user has no decisions of its own")
		}
		clientID = p.client.ID
	}
	in.ClientID, in.User = clientID, p.client == nil
	ds, more, err := s.e.ListDecisions(ctx, in)
	if err != nil {
		return nil, err
	}
	return s.decisionList(ctx, p, ds, more), nil
}

// readDecision is the one path of REST and MCP for reading one decision: a
// client needs a right (see decisionReader), a user sees all.
func (s *Server) readDecision(ctx context.Context, p *principal, id string) (obj, error) {
	clientID, err := s.decisionReader(p)
	if err != nil {
		return nil, err
	}
	var d *store.Decision
	if p.client == nil {
		d, err = s.e.UserDecision(ctx, id)
	} else {
		d, err = s.e.Decision(ctx, id, clientID)
	}
	if err != nil {
		return nil, err
	}
	return s.decisionFor(p, d, s.clientNames(ctx)), nil
}

// decisionReader decides for REST and MCP which decisions the caller reads.
// It returns the client ID to filter by; empty means the decisions of all
// clients, for a user and for a client with read_all_decisions. The empty ID
// does not say which of the two reads: only a user (p.client == nil) may see a
// provisional answer. A client with
// ask_decision reads its own, one without either right is refused. A refusal
// never comes with the empty ID, so that a lost error cannot open the list.
func (s *Server) decisionReader(p *principal) (string, error) {
	switch {
	case p.client == nil && p.user != nil:
		return "", nil
	case p.client == nil:
		return "-", errf(http.StatusForbidden, "forbidden", "decisions are read by API clients and users")
	case p.client.Permissions.ReadAllDecisions:
		return "", nil
	case p.client.Permissions.AskDecision:
		return p.client.ID, nil
	}
	return p.client.ID, errf(http.StatusForbidden, "forbidden", "client lacks the ask_decision right (or read_all_decisions)")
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

// apiDecisions lists decisions. Without one of the newer parameters it is the
// list of the web pages (of more than 200 open ones the oldest); with one it
// is listDecisions, which can be paged. An empty value counts as not given.
func (s *Server) apiDecisions(w http.ResponseWriter, r *http.Request, p *principal) error {
	clientID, err := s.decisionReader(p)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	in := engine.DecisionSearch{State: q.Get("state"), Query: q.Get("q"), Ticket: q.Get("ticket"), Before: q.Get("before"), Limit: engine.MaxDecisionList}
	mine, limit := q.Get("mine"), q.Get("limit")
	if in.Query == "" && in.Ticket == "" && in.Before == "" && mine == "" && limit == "" {
		var ds []*store.Decision
		var more bool
		if p.client == nil {
			ds, more, err = s.e.UserDecisionsMore(r.Context(), in.State)
		} else {
			ds, more, err = s.e.DecisionsMore(r.Context(), clientID, in.State)
		}
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, s.decisionList(r.Context(), p, ds, more))
		return nil
	}
	if mine != "" && mine != "true" && mine != "false" {
		return errf(http.StatusBadRequest, "validation_failed", "mine must be true or false")
	}
	if limit != "" {
		if in.Limit, err = strconv.Atoi(limit); err != nil {
			return engine.ErrDecisionLimit
		}
	}
	out, err := s.listDecisions(r.Context(), p, in, mine == "true")
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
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

func (s *Server) apiCancelDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	out, err := s.cancelDecision(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// apiUndoDecision takes back an answer and shows the decision, open again.
func (s *Server) apiUndoDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	id := r.PathValue("id")
	if _, err := s.e.UndoDecision(r.Context(), id, p.user.Username); err != nil {
		return err
	}
	out, err := s.readDecision(r.Context(), p, id)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) apiAnswerDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Key     *string   `json:"key"`
		Keys    *[]string `json:"keys"`
		Other   bool      `json:"other"`
		Comment string    `json:"comment"`
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	ans := engine.DecisionAnswer{Other: in.Other, Comment: in.Comment}
	switch {
	case in.Other && (in.Key != nil || in.Keys != nil): // also an empty one
		return errf(http.StatusBadRequest, "validation_failed", "send other or a key, not both")
	case in.Key != nil && in.Keys != nil:
		return errf(http.StatusBadRequest, "validation_failed", "send key or keys, not both")
	case in.Key != nil:
		ans.Keys = []string{*in.Key}
	case in.Keys != nil:
		ans.Keys = *in.Keys
	}
	d, err := s.e.AnswerDecision(r.Context(), r.PathValue("id"), ans, p.user.Username)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, s.decisionView(d, true))
	return nil
}
