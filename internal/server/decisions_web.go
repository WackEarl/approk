package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// The web pages of decisions: the list, one decision with a big button per
// option, and the answer (docs/api.md, "Decisions"). The answer is the one of
// the API: Engine.AnswerDecision.

const (
	// decisionListDone is how many decisions that are not open the list shows.
	decisionListDone = 50
	// ticketTextRunes cuts the visible text of a ticket link.
	ticketTextRunes = 48
	// answeredFlash is the message on the next decision after an answer.
	answeredFlash = "Answered."
)

func (s *Server) routesDecisionsWeb() {
	m := s.mux
	m.HandleFunc("GET /decisions", s.web(userOnly, s.webDecisions))
	m.HandleFunc("GET /decisions/{id}", s.web(userOnly, func(w http.ResponseWriter, r *http.Request, p *principal) error {
		return s.renderDecision(w, r, p, http.StatusOK, r.PathValue("id"), "", answerForm{AutoNext: autoNextOf(r)})
	}))
	m.HandleFunc("POST /decisions/{id}/answer", s.web(approverReq, s.webAnswerDecision))
	m.HandleFunc("POST /decisions/{id}/undo", s.web(approverReq, s.webUndoDecision))
}

// orderDecisions puts decisions in the order they were submitted: the oldest
// first, with the smaller ID first at the same time. The deadline does not
// decide the order (it only decides whether a decision is still open).
func orderDecisions(ds []*store.Decision) {
	sort.SliceStable(ds, func(i, j int) bool {
		if !ds[i].CreatedAt.Equal(ds[j].CreatedAt) {
			return ds[i].CreatedAt.Before(ds[j].CreatedAt)
		}
		return ds[i].ID < ds[j].ID
	})
}

// openDecisionsInOrder lists the open decisions (not expired, as the count in
// the menu) in the order of orderDecisions. The inbox and the next button
// both use it, so they never disagree.
func (s *Server) openDecisionsInOrder(ctx context.Context) ([]*store.Decision, error) {
	ds, err := s.e.UserDecisions(ctx, store.DecisionOpen)
	if err != nil {
		return nil, err
	}
	orderDecisions(ds)
	return ds, nil
}

// decisionRow is a line of the list.
type decisionRow struct {
	*store.Decision
	Requester string
}

func (s *Server) webDecisions(w http.ResponseWriter, r *http.Request, p *principal) error {
	// The open ones have their own query: in the list of all states newer
	// decisions would push them out.
	waiting, err := s.e.UserDecisions(r.Context(), store.DecisionOpen)
	if err != nil {
		return err
	}
	all, err := s.e.UserDecisions(r.Context(), "")
	if err != nil {
		return err
	}
	names := s.clientNames(r.Context())
	var open, done []decisionRow
	shown := map[string]bool{}
	for _, d := range waiting {
		shown[d.ID] = true
		open = append(open, decisionRow{Decision: d, Requester: requesterOf(names, d.ClientID)})
	}
	for _, d := range all {
		// One that was closed between the two queries is in both.
		if d.State != store.DecisionOpen && !shown[d.ID] && len(done) < decisionListDone {
			done = append(done, decisionRow{Decision: d, Requester: requesterOf(names, d.ClientID)})
		}
	}
	s.render(w, r, p, http.StatusOK, "decisions", "Decisions", map[string]any{"Open": open, "Done": done})
	return nil
}

func requesterOf(names map[string]string, id string) string {
	if n := names[id]; n != "" {
		return n
	}
	return "a client"
}

// ticketLink is the ticket of a decision as a link. Only an https address
// with a host is a link: the value is not trusted (the database may hold
// anything), so other schemes show nothing.
type ticketLink struct {
	Href, Text string
}

func ticketOf(raw string) *ticketLink {
	if !strings.HasPrefix(raw, "https://") {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil
	}
	text := u.Hostname() + u.EscapedPath()
	if r := []rune(text); len(r) > ticketTextRunes {
		text = string(r[:ticketTextRunes-1]) + "…"
	}
	return &ticketLink{Href: u.String(), Text: text}
}

// sortedOptions puts the recommended options first, else in the order of the
// client.
func sortedOptions(opts []store.DecisionOption) []store.DecisionOption {
	out := append([]store.DecisionOption(nil), opts...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Recommended && !out[j].Recommended })
	return out
}

func optionLabel(d *store.Decision, key string) string {
	for _, o := range d.Options {
		if o.Key == key {
			return o.Label
		}
	}
	return key
}

// nextDecisionID is the target of the "Next decision" button, or "" when
// there is none. open is the list of open decisions in order. For a decision
// that is not open it is the first open one, the oldest.
// For an open one it is the one after it, and after the last one again the
// first; never the decision itself.
func nextDecisionID(open []*store.Decision, d *store.Decision) string {
	if d.State == store.DecisionOpen {
		for i, o := range open {
			if o.ID == d.ID {
				if len(open) == 1 {
					return ""
				}
				return open[(i+1)%len(open)].ID
			}
		}
	}
	for _, o := range open { // not open (or just closed): the oldest open one
		if o.ID != d.ID {
			return o.ID
		}
	}
	return ""
}

// choiceHint says how many options of a decision with multiple can be picked.
// It is also the message when the number was wrong.
func choiceHint(d *store.Decision) string {
	lo, hi, all := d.MinChoices, d.MaxChoices, len(d.Options)
	switch {
	case lo == hi:
		return fmt.Sprintf("Choose exactly %d", lo)
	case hi == all && lo == 1:
		return "Choose one or more"
	case hi == all:
		return fmt.Sprintf("Choose at least %d", lo)
	}
	return fmt.Sprintf("Choose %d to %d", lo, hi)
}

// answerForm is what the form of a decision shows as filled in: nothing but
// the remembered checkbox at first, after a refused answer what was sent, with
// the message at the field that is wrong, and after an undo the answer that was
// taken back.
type answerForm struct {
	// Undone is the message after an undo.
	Undone   string
	Comment  string
	Picked   map[string]bool
	AutoNext bool
	// ChoiceError is the message at the options, TextError the one at the
	// text field.
	ChoiceError, TextError string
}

// refusedForm is the form after an answer with wrong input. notice is a
// message for the top of the page when the form has no field for it.
func refusedForm(r *http.Request, d *store.Decision, bad *engine.AnswerError) (form answerForm, notice string) {
	form = answerForm{Comment: r.PostFormValue("comment"), Picked: map[string]bool{}, AutoNext: r.PostFormValue("auto_next") == "1"}
	for _, k := range r.PostForm["key"] {
		form.Picked[k] = true
	}
	switch {
	case bad.Problem == engine.AnswerComment:
		return form, "This decision takes no comment. Your answer was not recorded."
	case bad.Problem == engine.AnswerTextMissing:
		form.TextError = "Write what should happen instead."
	case bad.Problem == engine.AnswerTextLong:
		form.TextError = fmt.Sprintf("Your answer is too long. Write at most %d characters.", engine.MaxCommentLength)
	case bad.Problem == engine.AnswerOtherPicked && d.Multiple:
		form.ChoiceError = "Untick the options, or send them with your comment."
	case d.Multiple:
		form.ChoiceError = choiceHint(d)
	default:
		form.ChoiceError = "Choose one of the options"
	}
	return form, ""
}

// renderDecision shows one decision. notice is a message for the top of the
// page (the refusal of a second answer).
func (s *Server) renderDecision(w http.ResponseWriter, r *http.Request, p *principal, status int, id, notice string, form answerForm) error {
	d, err := s.e.UserDecision(r.Context(), id)
	if err != nil {
		return err
	}
	var docView map[string]any
	docGone := false
	if d.DocumentID != "" {
		doc, err := s.st.DocumentByID(r.Context(), d.DocumentID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			docGone = true
		case err != nil:
			return err
		default:
			if docView, err = s.documentView(r.Context(), doc); err != nil {
				s.log.Warn("document preview", "document", d.DocumentID, "error", err) // the link still works
				docView = map[string]any{"Doc": doc, "Client": s.clientNames(r.Context())[doc.ClientID]}
			}
		}
	}
	open, err := s.openDecisionsInOrder(r.Context())
	if err != nil {
		return err
	}
	s.render(w, r, p, status, "decision", "Decision", map[string]any{
		"D": d, "Requester": requesterOf(s.clientNames(r.Context()), d.ClientID), "Ticket": ticketOf(d.TicketURL),
		"Options": sortedOptions(d.Options), "Open": d.State == store.DecisionOpen, "CanAnswer": d.State == store.DecisionOpen && p.canApprove(),
		"Answered": d.State == store.DecisionAnswered, "Label": optionLabel(d, d.AnswerKey), "Hint": choiceHint(d), "Form": form,
		// The message about the choice is below the last option: the focus goes
		// there, so that it is in view also under a long document.
		"Last":     len(d.Options) - 1,
		"Document": docView, "DocumentGone": docGone, "Notice": notice,
		"NextID": nextDecisionID(open, d),
	})
	return nil
}

// webAnswerDecision answers with the key of the tapped button, with multiple
// with the keys of the ticked boxes, or with the text (other). A decision that
// is not open any more is shown again with a note, and wrong input on an open one with the
// form as it was sent, not as an error page.
func (s *Server) webAnswerDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	id := r.PathValue("id")
	comment := r.PostFormValue("comment") // parses the form
	_, err := s.e.AnswerDecision(r.Context(), id, engine.DecisionAnswer{Keys: r.PostForm["key"], Other: r.PostForm.Get("other") == "1", Comment: comment}, p.user.Username)
	bad, refused := errors.AsType[*engine.AnswerError](err)
	if refused || errors.Is(err, engine.ErrConflict) {
		d, derr := s.e.UserDecision(r.Context(), id)
		if derr != nil {
			return derr
		}
		if refused && d.State == store.DecisionOpen {
			form, notice := refusedForm(r, d, bad)
			return s.renderDecision(w, r, p, http.StatusBadRequest, id, notice, form)
		}
		note := "Already answered. Your answer was not recorded."
		switch d.State {
		case store.DecisionExpired:
			note = "Expired. Your answer was not recorded."
		case store.DecisionCancelled:
			note = "Withdrawn. Your answer was not recorded."
		}
		return s.renderDecision(w, r, p, http.StatusConflict, id, note, answerForm{})
	}
	if err != nil {
		return err
	}
	// The checkbox of this request decides, not the cookie; the cookie only
	// fills the checkbox the next time.
	auto := r.PostFormValue("auto_next") == "1"
	s.setAutoNextCookie(w, r, auto)
	if auto {
		open, err := s.openDecisionsInOrder(r.Context())
		if err != nil {
			s.log.Warn("next decision after the answer", "error", err) // the answer is recorded: show it
		} else if len(open) > 0 {
			// The oldest open decision; the target is an ID from the store,
			// never a value of the request.
			redirect(w, r, "/decisions/"+open[0].ID, answeredFlash)
			return nil
		}
	}
	redirect(w, r, "/decisions/"+id, "")
	return nil
}

// webUndoDecision takes back an answer of this person and shows the form of the
// decision with it, so that only what was wrong has to change. When there is
// nothing to take back the page shows the decision with a note.
func (s *Server) webUndoDecision(w http.ResponseWriter, r *http.Request, p *principal) error {
	id := r.PathValue("id")
	was, err := s.e.UndoDecision(r.Context(), id, p.user.Username)
	switch {
	case errors.Is(err, engine.ErrUndoLate):
		return s.renderDecision(w, r, p, http.StatusConflict, id, "Too late. The answer has been sent.", answerForm{AutoNext: autoNextOf(r)})
	case errors.Is(err, engine.ErrUndoNothing):
		return s.renderDecision(w, r, p, http.StatusConflict, id, "There is no answer to undo.", answerForm{AutoNext: autoNextOf(r)})
	case err != nil:
		return err
	}
	form := answerForm{Undone: "Undone. Nothing was sent.", Comment: was.AnswerNote, Picked: map[string]bool{}, AutoNext: autoNextOf(r)}
	for _, k := range was.AnswerKeys() {
		form.Picked[k] = true
	}
	// The form shows ticks and the own answer; a button cannot show that it was
	// the answer.
	if !was.Multiple && !was.AnsweredOther() {
		form.Undone += " Your answer was: " + optionLabel(was, was.AnswerKey) + "."
	}
	return s.renderDecision(w, r, p, http.StatusOK, id, "", form)
}

// undoRow is one answer in the notice at the bottom of a page.
type undoRow struct {
	ID, Question, Answer string
	Left                 time.Duration // to take it back, when the page is made
}

// Millis is Left for the countdown of app.js.
func (u undoRow) Millis() int64 { return u.Left.Milliseconds() }

// Seconds is Left in full seconds, rounded up.
func (u undoRow) Seconds() int64 { return int64((u.Left + time.Second - 1) / time.Second) }

// undoRows are the answers that this person can take back now, the newest
// first. They come from the store, never from the request.
func (s *Server) undoRows(ctx context.Context, p *principal) []undoRow {
	if !p.canApprove() {
		return nil
	}
	ds, err := s.e.UndoableDecisions(ctx, p.user.Username)
	if err != nil {
		s.log.Warn("answers to undo", "error", err) // the page works without them
		return nil
	}
	var out []undoRow
	for _, d := range ds {
		answer := strings.Join(d.AnswerLabels(), ", ")
		if d.AnsweredOther() {
			answer = "None of these"
		}
		if left := time.Until(d.AnswerFinalAt); left > 0 {
			out = append(out, undoRow{ID: d.ID, Question: d.Question, Answer: answer, Left: left})
		}
	}
	return out
}

// autoNextCookie remembers the choice "After answering, go to the next open
// decision" in this browser. Only the value 1 means on.
const autoNextCookie = "approk_next"

func autoNextOf(r *http.Request) bool {
	c, err := r.Cookie(autoNextCookie)
	return err == nil && c.Value == "1"
}

func (s *Server) setAutoNextCookie(w http.ResponseWriter, r *http.Request, on bool) {
	c := &http.Cookie{Name: autoNextCookie, Path: "/", HttpOnly: true, Secure: s.secureCookie(r), SameSite: http.SameSiteLaxMode} //nolint:gosec // G124: Secure follows the connection (secureCookie) like the session cookie
	if on {
		c.Value, c.MaxAge = "1", 365*24*60*60
	} else {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}
