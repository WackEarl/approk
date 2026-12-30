package engine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/docs"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ticket"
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
	// Ticket is the ticket as at a run: an ID, an https URL or other text.
	// TicketURL is the older field, which takes a URL only. Not both.
	Ticket    string `json:"ticket"`
	TicketURL string `json:"ticket_url"`
	// TTL is a Go duration such as 2h; empty means decisions.default_ttl.
	TTL string `json:"ttl"`
	// AllowComment says whether the answer may carry a comment (default
	// true).
	AllowComment *bool `json:"allow_comment"`
	// Multiple lets the person pick several options at once, from MinChoices
	// (default 1) to MaxChoices (default: all). The two are refused without
	// it.
	Multiple   bool `json:"multiple"`
	MinChoices *int `json:"min_choices"`
	MaxChoices *int `json:"max_choices"`
	// AllowOther lets the person reject all options and write what should
	// happen instead (default false). It needs the comment field.
	AllowOther bool `json:"allow_other"`
}

// DecisionAnswer is the answer of a person (AnswerDecision).
type DecisionAnswer struct {
	// Keys are the picked options, in any order.
	Keys []string
	// Other says that the answer is none of the options but Comment.
	Other bool
	// Comment is an optional note, cut like the comment of an approval. With
	// Other it is the answer: required, and refused when it is too long.
	Comment string
}

// AnswerProblem says which part of an answer is wrong.
type AnswerProblem int

// Problems of an answer.
const (
	// AnswerChoice: an unknown or repeated key, too few or too many.
	AnswerChoice AnswerProblem = iota + 1
	// AnswerComment: a comment although the decision takes none.
	AnswerComment
	// AnswerOtherPicked: Other together with keys.
	AnswerOtherPicked
	// AnswerTextMissing: Other without a text.
	AnswerTextMissing
	// AnswerTextLong: Other with a text over MaxCommentLength.
	AnswerTextLong
)

// AnswerError is an answer that AnswerDecision refuses because of its input;
// it wraps the validation error with the message for the API. The page shows
// its own text next to the field.
type AnswerError struct {
	Problem AnswerProblem
	Err     error
}

func (e *AnswerError) Error() string { return e.Err.Error() }
func (e *AnswerError) Unwrap() error { return e.Err }

func answerInvalid(p AnswerProblem, format string, args ...any) error {
	return &AnswerError{Problem: p, Err: decisionInvalid(format, args...)}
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

// decisionTicket returns the ticket to store: ticket with the rules of a run,
// or ticket_url.
func decisionTicket(in *DecisionRequest) (string, error) {
	if err := action.CheckVisible("ticket", in.Ticket); err != nil {
		return "", decisionInvalid("%s", err)
	}
	t := ticket.Normalize(in.Ticket)
	if utf8.RuneCountInString(t) > maxRunText {
		return "", decisionInvalid("ticket is limited to %d characters", maxRunText)
	}
	if in.TicketURL == "" {
		return t, nil
	}
	if t != "" {
		return "", decisionInvalid("send ticket or ticket_url, not both")
	}
	return in.TicketURL, checkTicketURL(in.TicketURL)
}

// choiceLimits returns how many options an answer has at least and at most.
// Whether a limit was sent decides, not its value: a 0 is refused.
func choiceLimits(in *DecisionRequest) (lo, hi int, err error) {
	if !in.Multiple {
		if in.MinChoices != nil || in.MaxChoices != nil {
			return 0, 0, decisionInvalid("min_choices and max_choices need multiple: true")
		}
		return 1, 1, nil
	}
	lo, hi = 1, len(in.Options)
	if in.MinChoices != nil {
		lo = *in.MinChoices
	}
	if in.MaxChoices != nil {
		hi = *in.MaxChoices
	}
	if lo < 1 || hi < lo || hi > len(in.Options) {
		return 0, 0, decisionInvalid("min_choices and max_choices must be 1 <= min_choices <= max_choices <= %d (the number of options)", len(in.Options))
	}
	return lo, hi, nil
}

// validateDecision checks the input and returns the cleaned options and the
// limits of choiceLimits.
func validateDecision(in *DecisionRequest) (opts []store.DecisionOption, lo, hi int, err error) {
	q := strings.TrimSpace(in.Question)
	if n := utf8.RuneCountInString(q); n < 1 || n > MaxDecisionQuestion || !plainLine(q) {
		return nil, 0, 0, decisionInvalid("question is required (one line, at most %d characters)", MaxDecisionQuestion)
	}
	in.Question = q
	if n := len(in.Options); n < MinDecisionOptions || n > MaxDecisionOptions {
		return nil, 0, 0, decisionInvalid("options must have %d to %d entries", MinDecisionOptions, MaxDecisionOptions)
	}
	if lo, hi, err = choiceLimits(in); err != nil {
		return nil, 0, 0, err
	}
	seen := map[string]bool{}
	opts = make([]store.DecisionOption, 0, len(in.Options))
	recommended := 0
	for i, o := range in.Options {
		if !decisionKeyRE.MatchString(o.Key) {
			return nil, 0, 0, decisionInvalid("options[%d].key must match %s", i, decisionKeyRE)
		}
		if seen[o.Key] {
			return nil, 0, 0, decisionInvalid("options[%d].key %q is used twice", i, o.Key)
		}
		seen[o.Key] = true
		o.Label = strings.TrimSpace(o.Label)
		if n := utf8.RuneCountInString(o.Label); n < 1 || n > MaxDecisionLabel || !plainLine(o.Label) {
			return nil, 0, 0, decisionInvalid("options[%d].label is required (one line, at most %d characters)", i, MaxDecisionLabel)
		}
		if o.Recommended {
			recommended++
		}
		opts = append(opts, o)
	}
	if recommended > hi {
		if !in.Multiple {
			return nil, 0, 0, decisionInvalid("at most one option can be recommended")
		}
		return nil, 0, 0, decisionInvalid("at most %d options can be recommended (max_choices)", hi)
	}
	if in.Context != "" && in.DocumentID != "" {
		return nil, 0, 0, decisionInvalid("send context or document_id, not both")
	}
	if len(in.Attachments) > 0 && in.Context == "" {
		return nil, 0, 0, decisionInvalid("attachments need a context (the Markdown that shows them), not document_id")
	}
	if in.AllowOther && in.AllowComment != nil && !*in.AllowComment {
		return nil, 0, 0, decisionInvalid("allow_other needs the comment field (allow_comment must not be false)")
	}
	return opts, lo, hi, nil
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
	opts, lo, hi, err := validateDecision(&in)
	if err != nil {
		return nil, err
	}
	stored, err := decisionTicket(&in)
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
		TicketURL: stored, AllowComment: allow, ExpiresAt: time.Now().UTC().Add(ttl),
		Multiple: in.Multiple, MinChoices: lo, MaxChoices: hi, AllowOther: in.AllowOther,
	}
	if err := e.store.CreateDecision(ctx, d, e.cfg.Decisions.MaxOpenPerClient, e.cfg.Decisions.MaxPerClientPerHour); err != nil {
		if made != nil {
			// The decision was not recorded: do not leave its document.
			_ = e.docs.Remove(context.WithoutCancel(ctx), made)
		}
		if le, ok := errors.AsType[*store.LimitError](err); ok {
			what := "too many open decisions"
			if le.Index == store.DecisionLimitHour {
				what = "too many decisions in the last hour"
			}
			e.audit(ctx, "client:"+c.Name, "rate_limited", "", "", what)
			return nil, fmt.Errorf("%w: %s (%d)", ErrRateLimited, what, le.Count)
		}
		return nil, err
	}
	doc := "-"
	if docID != "" {
		doc = docID
	}
	details := fmt.Sprintf("decision=%s options=%d document=%s", d.ID, len(opts), doc)
	if d.Multiple {
		details += " multiple=true"
	}
	if d.AllowOther {
		details += " other=true"
	}
	e.audit(ctx, "client:"+c.Name, "decision_asked", "", "", details)
	e.emit(Event{Name: EventDecisionRequested, DecisionID: d.ID})
	return d, nil
}

// pickedKeys checks the keys of an answer and returns them in the order of the
// options, whatever the order they were picked in.
func pickedKeys(d *store.Decision, keys []string) ([]string, error) {
	picked := make(map[string]bool, len(keys))
	for _, k := range keys {
		if !slices.ContainsFunc(d.Options, func(o store.DecisionOption) bool { return o.Key == k }) {
			return nil, answerInvalid(AnswerChoice, "key %q is not one of the options", k)
		}
		if picked[k] {
			return nil, answerInvalid(AnswerChoice, "key %q is there twice", k)
		}
		picked[k] = true
	}
	if n := len(keys); n < d.MinChoices || n > d.MaxChoices {
		if !d.Multiple {
			return nil, answerInvalid(AnswerChoice, "this decision takes exactly one option, got %d", n)
		}
		return nil, answerInvalid(AnswerChoice, "this decision takes %d to %d options, got %d", d.MinChoices, d.MaxChoices, n)
	}
	out := make([]string, 0, len(keys))
	for _, o := range d.Options {
		if picked[o.Key] {
			out = append(out, o.Key)
		}
	}
	return out, nil
}

// otherText checks an answer that is none of the options and returns its
// cleaned text. Unlike a comment it is never cut: the text is the answer.
func otherText(d *store.Decision, in DecisionAnswer) (string, error) {
	if !d.AllowOther {
		return "", answerInvalid(AnswerChoice, "this decision takes one of the options only (allow_other is false)")
	}
	if len(in.Keys) > 0 {
		return "", answerInvalid(AnswerOtherPicked, "send other or a key, not both")
	}
	text := cleanComment(in.Comment)
	if !strings.ContainsFunc(text, visible) {
		return "", answerInvalid(AnswerTextMissing, "other needs a comment that says what should happen instead")
	}
	if n := utf8.RuneCountInString(text); n > MaxCommentLength {
		return "", answerInvalid(AnswerTextLong, "the comment of other has at most %d characters, got %d", MaxCommentLength, n)
	}
	return text, nil
}

// visible reports whether r shows something: a text of joiners or variation
// selectors, which cleanComment keeps, is empty for the reader.
func visible(r rune) bool {
	return unicode.IsGraphic(r) && !unicode.IsSpace(r) && !action.IsHiddenControl(r) && !unicode.Is(unicode.Variation_Selector, r)
}

// optionAnswer checks an answer with options and returns the value of
// Decision.AnswerKey and the cut comment.
func optionAnswer(d *store.Decision, in DecisionAnswer) (key, comment string, err error) {
	keys, err := pickedKeys(d, in.Keys)
	if err != nil {
		return "", "", err
	}
	comment = clipComment(in.Comment)
	if comment != "" && !d.AllowComment {
		return "", "", answerInvalid(AnswerComment, "this decision takes no comment (allow_comment is false)")
	}
	return strings.Join(keys, ","), comment, nil
}

// AnswerDecision records the answer of a person. An answer with wrong input is
// refused with an *AnswerError. The decision can be answered once and only
// before it expires, else the error is ErrConflict. For
// decisions.undo_window the answer is provisional: UndoDecision takes it back,
// and nobody but the users learns of it before finishAnswers. The decision is
// returned as a user sees it.
func (e *Engine) AnswerDecision(ctx context.Context, id string, in DecisionAnswer, user string) (*store.Decision, error) {
	d, err := e.store.DecisionByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	var key, comment string
	if in.Other {
		comment, err = otherText(d, in)
	} else {
		key, comment, err = optionAnswer(d, in)
	}
	if err != nil {
		return nil, err
	}
	var ok bool
	window := e.cfg.UndoWindow()
	if window > 0 {
		ok, err = e.store.HoldAnswer(ctx, id, key, comment, user, window)
	} else {
		ok, err = e.store.AnswerDecision(ctx, id, key, comment, user)
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: the decision is answered, expired or withdrawn", ErrConflict)
	}
	// The answer is recorded: the rest happens also when the request ends.
	bk := context.WithoutCancel(ctx)
	d, err = e.store.DecisionByID(bk, id)
	if err != nil {
		return nil, err
	}
	if window == 0 {
		e.answered(bk, d)
	} else if d.Provisional() {
		e.finishAnswerAt(d.AnswerFinalAt)
	}
	showDecisions(true, d)
	return d, nil
}

// answered tells about an answer that is final. It is called once, by who
// stored the state answered.
func (e *Engine) answered(ctx context.Context, d *store.Decision) {
	picked := "key=" + d.AnswerKey
	if d.AnsweredOther() {
		picked = "other=true"
	}
	e.audit(ctx, "user:"+d.AnsweredBy, "decision_answered", "", "", fmt.Sprintf("decision=%s %s comment_chars=%d", d.ID, picked, utf8.RuneCountInString(d.AnswerNote)))
	e.emit(Event{Name: EventDecisionAnswered, DecisionID: d.ID})
}

// finishAnswerAt calls finishAnswers at t. A shutdown does not wait for it:
// the next start goes on. An answer that was taken back until then, or given
// anew, is not due when the timer of the first one ends.
func (e *Engine) finishAnswerAt(t time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping() {
		return
	}
	e.bg.Go(func() {
		// Again when the clock was slowed down in between: the store compares
		// with the clock, not with the time that passed.
		for left := time.Until(t); left > 0; left = time.Until(t) {
			select {
			case <-e.ctx.Done():
				return
			case <-time.After(left):
			}
		}
		e.finishAnswers()
	})
}

// finishAnswers makes the answers final that can not be taken back any more
// and tells about them. The timers, the start and the sweep call it; the store
// gives each answer to one of them only. It is not cancelled between storing
// an answer and telling about it.
func (e *Engine) finishAnswers() {
	ctx := e.detached()
	ds, err := e.store.FinishAnswers(ctx)
	if err != nil {
		e.log.Error("finish answers of decisions", "error", err)
	}
	for _, d := range ds {
		e.answered(ctx, d)
	}
}

// resumeAnswers is for the start: answers that became final while approk was
// down are finished, the others get their timer again.
func (e *Engine) resumeAnswers(ctx context.Context) error {
	e.finishAnswers()
	ds, err := e.store.ProvisionalDecisions(ctx, "")
	if err != nil {
		return err
	}
	for _, d := range ds {
		e.finishAnswerAt(d.AnswerFinalAt)
	}
	return nil
}

// The refusals of UndoDecision. The texts are shown to the person.
var (
	ErrUndoLate    = fmt.Errorf("%w: Too late. The answer has been sent.", ErrConflict) //nolint:revive,staticcheck // a sentence for the person, as the page has it
	ErrUndoNothing = fmt.Errorf("%w: There is no answer to undo.", ErrConflict)         //nolint:revive,staticcheck // the same
)

// UndoDecision takes back the answer of a person while it is provisional: the
// decision is open again, and nothing was sent. It returns the decision with
// the answer that it had. The error is ErrForbidden for the answer of another
// person, ErrUndoLate for a final one and ErrUndoNothing when there is none.
func (e *Engine) UndoDecision(ctx context.Context, id, user string) (*store.Decision, error) {
	d, ok, err := e.store.UndoAnswer(ctx, id, user)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, ErrNotFound
	case err != nil:
		return nil, err
	case ok:
		e.audit(context.WithoutCancel(ctx), "user:"+user, "decision_answer_undone", "", "", "decision="+id)
		showDecisions(true, d)
		return d, nil
	case d.State == store.DecisionAnswered:
		return nil, ErrUndoLate
	case !d.Provisional():
		return nil, ErrUndoNothing
	case d.AnsweredBy != user:
		return nil, fmt.Errorf("%w: only the person who answered can undo it", ErrForbidden)
	}
	return nil, ErrUndoLate
}

// UndoableDecisions lists the decisions whose answer the user can take back
// now, the newest answer first, as a user sees them.
func (e *Engine) UndoableDecisions(ctx context.Context, user string) ([]*store.Decision, error) {
	ds, err := e.store.ProvisionalDecisions(ctx, user)
	if err != nil {
		return nil, err
	}
	ds = slices.DeleteFunc(ds, func(d *store.Decision) bool { return !d.AnswerFinalAt.After(time.Now()) })
	showDecisions(true, ds...)
	return ds, nil
}

// CancelDecision withdraws an open decision of the client c. One that does not
// exist and one of another client are the same ErrNotFound, also for a client
// that may read all decisions. A decision that is withdrawn already is
// returned as it is; one that is answered or expired is ErrConflict.
func (e *Engine) CancelDecision(ctx context.Context, c *store.Client, id string) (*store.Decision, error) {
	if !c.Permissions.AskDecision {
		return nil, fmt.Errorf("%w: client lacks the ask_decision right", ErrForbidden)
	}
	if _, err := e.Decision(ctx, id, c.ID); err != nil {
		return nil, err
	}
	ok, err := e.store.CancelDecision(ctx, id, c.ID)
	if err != nil {
		return nil, err
	}
	if ok {
		bk := context.WithoutCancel(ctx)
		e.audit(bk, "client:"+c.Name, "decision_cancelled", "", "", "decision="+id)
		e.emit(Event{Name: EventDecisionCancelled, DecisionID: id})
	}
	d, err := e.store.DecisionByID(ctx, id)
	if err != nil {
		return nil, err
	}
	// The client learns that there is an answer, not which one: it can still be
	// taken back, and then withdrawing works again.
	if d.Provisional() {
		return nil, fmt.Errorf("%w: a person has just answered", ErrConflict)
	}
	showDecisions(false, d)
	switch d.State {
	case store.DecisionCancelled:
		return d, nil
	case store.DecisionOpen: // the answer was taken back a moment ago
		return nil, fmt.Errorf("%w: a person has just answered and taken it back, try again", ErrConflict)
	}
	return nil, fmt.Errorf("%w: the decision is %s and cannot be withdrawn", ErrConflict, d.State)
}

// Decision returns a decision. A client (clientID not empty) sees only its
// own, another one is ErrNotFound. An open decision past its time reads as
// expired before the sweep has recorded it. It is what a client sees: a
// provisional answer is not in it, also with an empty clientID (a client with
// read_all_decisions). For a user there is UserDecision.
func (e *Engine) Decision(ctx context.Context, id, clientID string) (*store.Decision, error) {
	return e.decision(ctx, id, clientID, false)
}

// UserDecision is Decision for a user, who sees a provisional answer as
// answered, with the time until which it can be taken back.
func (e *Engine) UserDecision(ctx context.Context, id string) (*store.Decision, error) {
	return e.decision(ctx, id, "", true)
}

func (e *Engine) decision(ctx context.Context, id, clientID string, user bool) (*store.Decision, error) {
	d, err := e.store.DecisionByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && clientID != "" && d.ClientID != clientID) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	showDecisions(user, d)
	return d, nil
}

// checkDecisionState refuses a filter that is no state; empty is no filter.
func checkDecisionState(state string) error {
	switch state {
	case "", store.DecisionOpen, store.DecisionAnswered, store.DecisionExpired, store.DecisionCancelled:
		return nil
	}
	return decisionInvalid("state must be open, answered, expired or cancelled")
}

// Decisions lists decisions, the newest first, at most 200; clientID and
// state (see checkDecisionState) filter when not empty. Of more than 200
// open ones it lists the 200 oldest: they expire first, and newer questions
// must not push them out. An open decision past its time reads as expired. Like
// Decision it is what a client sees.
func (e *Engine) Decisions(ctx context.Context, clientID, state string) ([]*store.Decision, error) {
	ds, _, err := e.DecisionsMore(ctx, clientID, state)
	return ds, err
}

// DecisionsMore is Decisions and whether there are more than it lists.
func (e *Engine) DecisionsMore(ctx context.Context, clientID, state string) (ds []*store.Decision, more bool, err error) {
	return e.decisionsMore(ctx, clientID, state, false)
}

// UserDecisions is Decisions of all clients for a user (see UserDecision).
func (e *Engine) UserDecisions(ctx context.Context, state string) ([]*store.Decision, error) {
	ds, _, err := e.UserDecisionsMore(ctx, state)
	return ds, err
}

// UserDecisionsMore is UserDecisions and whether there are more than it lists.
func (e *Engine) UserDecisionsMore(ctx context.Context, state string) (ds []*store.Decision, more bool, err error) {
	return e.decisionsMore(ctx, "", state, true)
}

func (e *Engine) decisionsMore(ctx context.Context, clientID, state string, user bool) (ds []*store.Decision, more bool, err error) {
	if err := checkDecisionState(state); err != nil {
		return nil, false, err
	}
	if user {
		ds, err = e.store.UserDecisions(ctx, state, MaxDecisionList+1)
	} else {
		ds, err = e.store.Decisions(ctx, clientID, state, MaxDecisionList+1)
	}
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
	showDecisions(user, ds...)
	return ds, more, nil
}

// DecisionSearch selects decisions for ListDecisions; an empty field does
// not filter.
type DecisionSearch struct {
	// ClientID limits the list to the decisions of one client. Empty means
	// the decisions of all clients: only for a caller that may see them.
	ClientID string
	// User says that a user reads, not a client (see UserDecision).
	User   bool
	State  string
	Query  string // a part of the question
	Ticket string // see ticket.Forms
	Before string // the ID of the last decision of the page before
	Limit  int    // 1 to MaxDecisionList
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
	f := store.DecisionFilter{ClientID: in.ClientID, State: in.State, User: in.User, Query: in.Query, Limit: in.Limit + 1}
	if in.Ticket != "" {
		f.Tickets = ticket.Forms(e.cfg.Tickets.BaseURL, in.Ticket)
	}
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
	showDecisions(in.User, ds...)
	return ds, more, nil
}

// DecisionPage is what the page of the decisions lists for a search: the open
// ones (at most MaxDecisionList, the oldest stay) and, apart from them, the
// newest closed ones, at most limit; more says that there are older closed
// ones. Newer closed ones never push out an open one.
func (e *Engine) DecisionPage(ctx context.Context, query string, limit int) (open, closed []*store.Decision, more bool, err error) {
	open, err = e.store.UserOpenDecisions(ctx, query, MaxDecisionList)
	if err != nil {
		return nil, nil, false, err
	}
	closed, err = e.store.ListDecisions(ctx, store.DecisionFilter{User: true, Closed: true, Query: query, Limit: limit + 1})
	if err != nil {
		return nil, nil, false, err
	}
	if more = len(closed) > limit; more {
		closed = closed[:limit]
	}
	// One that was answered between the two queries is in both.
	closed = slices.DeleteFunc(closed, func(c *store.Decision) bool {
		return slices.ContainsFunc(open, func(o *store.Decision) bool { return o.ID == c.ID })
	})
	showDecisions(true, open...)
	showDecisions(true, closed...)
	return open, closed, more, nil
}

// showDecisions turns decisions as they are stored into what a user or a
// client sees. It is the one place that decides who sees a provisional answer:
// a user sees it as answered, a client an open decision without a trace of it,
// also when its time is over in the meantime. An open decision past its time
// reads as expired.
func showDecisions(user bool, ds ...*store.Decision) {
	for _, d := range ds {
		switch {
		case d.Provisional() && user:
			d.State = store.DecisionAnswered
		case d.Provisional():
			d.AnswerKey, d.AnswerNote, d.AnsweredBy = "", "", ""
			d.AnsweredAt, d.AnswerFinalAt = time.Time{}, time.Time{}
		case d.State == store.DecisionOpen && time.Now().After(d.ExpiresAt):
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
