package engine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// Limits of a decision (docs/api.md, Decisions).
const (
	MaxDecisionQuestion = 300
	MaxDecisionLabel    = 80
	MinDecisionOptions  = 2
	MaxDecisionOptions  = 6
	MaxTicketURL        = 500
	// MaxDecisionList is the most decisions that one list has.
	MaxDecisionList = 200
	// MaxDecisionSearch is the longest text to search questions for.
	MaxDecisionSearch = 100
	// decisionTitleRunes is the longest title of a document: the question,
	// cut, is the title of the document that holds the context.
	decisionTitleRunes = 200
)

var decisionKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// DecisionRequest is the input of AskDecision (approk_ask_decision and
// POST /api/v1/decisions).
type DecisionRequest struct {
	Question string                 `json:"question"`
	Options  []store.DecisionOption `json:"options"`
	// Context is Markdown that approk keeps as a document of the client;
	// DocumentID names a document the client shared before. Not both.
	Context    string `json:"context"`
	DocumentID string `json:"document_id"`
	// Attachments are images the Markdown of Context shows (same form as in
	// a shared document). They need Context and the right share_document.
	Attachments []docs.Attachment `json:"attachments,omitempty"`
	TicketURL   string            `json:"ticket_url"`
	// TTL is a Go duration such as 2h; empty means decisions.default_ttl.
	TTL string `json:"ttl"`
	// AllowComment says whether the answer may carry a comment (default
	// true).
	AllowComment *bool `json:"allow_comment"`
}

// ErrDecisionLimit refuses a limit of ListDecisions that is out of range or
// no number.
var ErrDecisionLimit = decisionInvalid("limit must be a whole number from 1 to %d", MaxDecisionList)

func decisionInvalid(format string, args ...any) error {
	return &action.ValidationError{Problems: []string{fmt.Sprintf(format, args...)}}
}

// plainLine reports whether s is text of one line without control or invisible
// format characters: it is shown on a lock screen and must read as written.
func plainLine(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || invisibleFormat(r)
	})
}

// documentTitle is the question as the title of its context document. A
// document title takes no hidden character, a question may hold the zero-width
// joiners (plainLine), so they are left out of the title only.
func documentTitle(question string) string {
	title := strings.TrimSpace(strings.Map(func(r rune) rune {
		if action.IsHiddenControl(r) {
			return -1
		}
		return r
	}, question))
	if title == "" {
		// A question of joiners only is still accepted.
		return "Decision"
	}
	return title
}

func (e *Engine) decisionTTL(s string) (time.Duration, error) {
	if s == "" {
		return e.cfg.Decisions.DefaultTTL.D(), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, decisionInvalid("ttl %q is not a duration such as 15m or 2h", s)
	}
	if d < MinApprovalTTL {
		return 0, decisionInvalid("ttl must be at least %s", MinApprovalTTL)
	}
	if limit := e.cfg.Decisions.MaxTTL.D(); d > limit {
		return 0, decisionInvalid("ttl must be at most %s (decisions.max_ttl)", limit)
	}
	return d, nil
}

// checkTicketURL accepts an absolute https URL without user info and without
// a fragment.
func checkTicketURL(raw string) error {
	if raw == "" {
		return nil
	}
	bad := decisionInvalid("ticket_url must be an absolute https:// URL (at most %d characters, no user info, no fragment)", MaxTicketURL)
	if len(raw) > MaxTicketURL || !plainLine(raw) || strings.ContainsAny(raw, " #") {
		return bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return bad
	}
	return nil
}

// validateDecision checks the input and returns the cleaned options.
func validateDecision(in *DecisionRequest) ([]store.DecisionOption, error) {
	q := strings.TrimSpace(in.Question)
	if n := utf8.RuneCountInString(q); n < 1 || n > MaxDecisionQuestion || !plainLine(q) {
		return nil, decisionInvalid("question is required (one line, at most %d characters)", MaxDecisionQuestion)
	}
	in.Question = q
	if n := len(in.Options); n < MinDecisionOptions || n > MaxDecisionOptions {
		return nil, decisionInvalid("options must have %d to %d entries", MinDecisionOptions, MaxDecisionOptions)
	}
	seen := map[string]bool{}
	out := make([]store.DecisionOption, 0, len(in.Options))
	recommended := 0
	for i, o := range in.Options {
		if !decisionKeyRE.MatchString(o.Key) {
			return nil, decisionInvalid("options[%d].key must match %s", i, decisionKeyRE)
		}
		if seen[o.Key] {
			return nil, decisionInvalid("options[%d].key %q is used twice", i, o.Key)
		}
		seen[o.Key] = true
		o.Label = strings.TrimSpace(o.Label)
		if n := utf8.RuneCountInString(o.Label); n < 1 || n > MaxDecisionLabel || !plainLine(o.Label) {
			return nil, decisionInvalid("options[%d].label is required (one line, at most %d characters)", i, MaxDecisionLabel)
		}
		if o.Recommended {
			recommended++
		}
		out = append(out, o)
	}
	if recommended > 1 {
		return nil, decisionInvalid("at most one option can be recommended")
	}
	if in.Context != "" && in.DocumentID != "" {
		return nil, decisionInvalid("send context or document_id, not both")
	}
	if len(in.Attachments) > 0 && in.Context == "" {
		return nil, decisionInvalid("attachments need a context (the Markdown that shows them), not document_id")
	}
	return out, checkTicketURL(in.TicketURL)
}

// AskDecision records a question of a client with options and tells the
// approvers (EventDecisionRequested). The context becomes a document of the
// client; a document_id must be one of its own documents.
func (e *Engine) AskDecision(ctx context.Context, c *store.Client, in DecisionRequest) (*store.Decision, error) {
	if !c.Permissions.AskDecision {
		return nil, fmt.Errorf("%w: client lacks the ask_decision right", ErrForbidden)
	}
	// Images are a document the client shares, so the same right is needed;
	// a decision with text only stays possible with ask_decision alone.
	if len(in.Attachments) > 0 && !c.Permissions.ShareDocument {
		return nil, fmt.Errorf("%w: attachments need the right share_document", ErrForbidden)
	}
	opts, err := validateDecision(&in)
	if err != nil {
		return nil, err
	}
	ttl, err := e.decisionTTL(in.TTL)
	if err != nil {
		return nil, err
	}
	docID := in.DocumentID
	if docID != "" {
		// The message is the same for a document that does not exist and one
		// of another client (see create).
		doc, err := e.store.DocumentByID(ctx, docID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && doc.ClientID != c.ID) {
			return nil, &action.ValidationError{Problems: []string{fmt.Sprintf("document_id %q: there is no such document of yours (share it first)", docID)}}
		} else if err != nil {
			return nil, err
		}
	}
	var made *store.Document
	if in.Context != "" {
		title := documentTitle(in.Question)
		if r := []rune(title); len(r) > decisionTitleRunes {
			title = string(r[:decisionTitleRunes])
		}
		din := docs.Input{Title: title, Format: docs.FormatMarkdown, Content: in.Context, Attachments: in.Attachments}
		made, err = e.docs.CreateAs(ctx, c.ID, c.Name, din)
		switch {
		case errors.Is(err, docs.ErrInvalid), errors.Is(err, docs.ErrTooLarge):
			return nil, &action.ValidationError{Problems: []string{"context: " + err.Error()}}
		case err != nil:
			return nil, err
		}
		docID = made.ID
		if len(made.Files) > 0 {
			e.audit(ctx, "client:"+c.Name, "document_shared", "", "", docs.AuditDetails(made, din))
		}
	}
	allow := in.AllowComment == nil || *in.AllowComment
	d := &store.Decision{
		ID: ulid.New(), ClientID: c.ID, Question: in.Question, Options: opts, DocumentID: docID,
		TicketURL: in.TicketURL, AllowComment: allow, ExpiresAt: time.Now().UTC().Add(ttl),
	}
	if err := e.store.CreateDecision(ctx, d, e.cfg.Decisions.MaxOpenPerClient); err != nil {
		if made != nil {
			// The decision was not recorded: do not leave its document.
			_ = e.docs.Remove(context.WithoutCancel(ctx), made)
		}
		if le, ok := errors.AsType[*store.LimitError](err); ok {
			e.audit(ctx, "client:"+c.Name, "rate_limited", "", "", "too many open decisions")
			return nil, fmt.Errorf("%w: too many open decisions (%d)", ErrRateLimited, le.Count)
		}
		return nil, err
	}
	doc := "-"
	if docID != "" {
		doc = docID
	}
	e.audit(ctx, "client:"+c.Name, "decision_asked", "", "", fmt.Sprintf("decision=%s options=%d document=%s", d.ID, len(opts), doc))
	e.emit(Event{Name: EventDecisionRequested, DecisionID: d.ID})
	return d, nil
}

// AnswerDecision records the answer of a person: key is one of the options,
// comment an optional note (cut like the comment of an approval). The
// decision can be answered once and only before it expires, else the error
// is ErrConflict.
func (e *Engine) AnswerDecision(ctx context.Context, id, key, comment, user string) (*store.Decision, error) {
	d, err := e.store.DecisionByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	found := false
	for _, o := range d.Options {
		if o.Key == key {
			found = true
		}
	}
	if !found {
		return nil, decisionInvalid("key %q is not one of the options", key)
	}
	comment = clipComment(comment)
	if comment != "" && !d.AllowComment {
		return nil, decisionInvalid("this decision takes no comment (allow_comment is false)")
	}
	ok, err := e.store.AnswerDecision(ctx, id, key, comment, user)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: the decision is answered or expired", ErrConflict)
	}
	e.audit(ctx, "user:"+user, "decision_answered", "", "", fmt.Sprintf("decision=%s key=%s comment_chars=%d", id, key, utf8.RuneCountInString(comment)))
	d, err = e.store.DecisionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	e.emit(Event{Name: EventDecisionAnswered, DecisionID: id})
	return d, nil
}

// Decision returns a decision. A client (clientID not empty) sees only its
// own, another one is ErrNotFound. An open decision past its time reads as
// expired before the sweep has recorded it.
func (e *Engine) Decision(ctx context.Context, id, clientID string) (*store.Decision, error) {
	d, err := e.store.DecisionByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && clientID != "" && d.ClientID != clientID) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	showExpired(d)
	return d, nil
}

// checkDecisionState refuses a filter that is no state; empty is no filter.
func checkDecisionState(state string) error {
	switch state {
	case "", store.DecisionOpen, store.DecisionAnswered, store.DecisionExpired:
		return nil
	}
	return decisionInvalid("state must be open, answered or expired")
}

// Decisions lists decisions, the newest first, at most 200; clientID and
// state (open, answered, expired) filter when not empty. Of more than 200
// open ones it lists the 200 oldest: they expire first, and newer questions
// must not push them out. An open decision past its time reads as expired.
func (e *Engine) Decisions(ctx context.Context, clientID, state string) ([]*store.Decision, error) {
	ds, _, err := e.DecisionsMore(ctx, clientID, state)
	return ds, err
}

// DecisionsMore is Decisions and whether there are more than it lists.
func (e *Engine) DecisionsMore(ctx context.Context, clientID, state string) (ds []*store.Decision, more bool, err error) {
	if err := checkDecisionState(state); err != nil {
		return nil, false, err
	}
	ds, err = e.store.Decisions(ctx, clientID, state, MaxDecisionList+1)
	if err != nil {
		return nil, false, err
	}
	if more = len(ds) > MaxDecisionList; more {
		if state == store.DecisionOpen {
			ds = ds[1:] // the oldest stay
		} else {
			ds = ds[:MaxDecisionList]
		}
	}
	if state != store.DecisionOpen {
		showExpired(ds...)
	}
	return ds, more, nil
}

// DecisionSearch selects decisions for ListDecisions; an empty field does
// not filter.
type DecisionSearch struct {
	// ClientID limits the list to the decisions of one client. Empty means
	// the decisions of all clients: only for a caller that may see them.
	ClientID string
	State    string
	Query    string // a part of the question
	Ticket   string // the exact ticket_url
	Before   string // the ID of the last decision of the page before
	Limit    int    // 1 to MaxDecisionList
}

// ListDecisions lists the decisions of a search strictly newest first, and
// whether there are more. Before has to be a decision that the caller can
// see; it need not match the other filters, because a decision can be
// answered between two pages. One that does not exist and one of another
// client get the same error.
func (e *Engine) ListDecisions(ctx context.Context, in DecisionSearch) ([]*store.Decision, bool, error) {
	if err := checkDecisionState(in.State); err != nil {
		return nil, false, err
	}
	if in.Limit < 1 || in.Limit > MaxDecisionList {
		return nil, false, ErrDecisionLimit
	}
	if utf8.RuneCountInString(in.Query) > MaxDecisionSearch {
		return nil, false, decisionInvalid("q must have 1 to %d characters", MaxDecisionSearch)
	}
	f := store.DecisionFilter{ClientID: in.ClientID, State: in.State, Query: in.Query, TicketURL: in.Ticket, Limit: in.Limit + 1}
	if in.Before != "" {
		d, err := e.Decision(ctx, in.Before, in.ClientID)
		if errors.Is(err, ErrNotFound) {
			return nil, false, decisionInvalid("before: there is no such decision that you can see")
		} else if err != nil {
			return nil, false, err
		}
		f.Before = d
	}
	ds, err := e.store.ListDecisions(ctx, f)
	if err != nil {
		return nil, false, err
	}
	more := len(ds) > in.Limit
	if more {
		ds = ds[:in.Limit]
	}
	if in.State != store.DecisionOpen {
		showExpired(ds...)
	}
	return ds, more, nil
}

func showExpired(ds ...*store.Decision) {
	for _, d := range ds {
		if d.State == store.DecisionOpen && time.Now().After(d.ExpiresAt) {
			d.State = store.DecisionExpired
		}
	}
}

// ExpireDecisions ends the open decisions whose time has passed. The sweep
// calls it.
func (e *Engine) ExpireDecisions(ctx context.Context) {
	list, err := e.store.ExpireDecisionsBefore(ctx, time.Now())
	if err != nil {
		e.log.Error("expire decisions", "error", err)
	}
	bk := context.WithoutCancel(ctx)
	for _, d := range list {
		e.audit(bk, "system", "decision_expired", "", "", "decision="+d.ID)
		e.emit(Event{Name: EventDecisionExpired, DecisionID: d.ID})
	}
}
