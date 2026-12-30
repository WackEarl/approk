package server

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// The lists of the web UI (actions, runs, documents, decisions) share one
// row style: the template "listgroups".

// listGroup is a heading (empty for none) with its rows.
type listGroup struct {
	Name string
	Rows []listRow
}

// listRow is one row. Every text comes from a request or an action file and is
// shown through vis, except the fixed labels.
type listRow struct {
	Href, Title string
	Chips       []listChip
	State       string // class of the state mark, empty for none
	StateLabel  string
	Quiet       bool
	Meta        string
	At          time.Time // shown as clock time
	Extra       *listExtra
	Message     string // already passed through vis
	Probes      []probeView
}

// listChip is a tag: a risk category (with its icon) or a plain text.
type listChip struct {
	Risk        string
	Text, Class string
}

type listExtra struct{ Label, Value string }

// actionRow is the row of one action. It names only what differs from the
// default: the risk unless safe, and the hints about the approval.
func actionRow(a *action.Action, sum actionSummary) listRow {
	// The description follows the tags, on their line if it is short.
	r := listRow{Href: "/actions/" + a.ID, Title: a.Title, Meta: a.Description}
	origin := "File"
	if sum.Source != action.SourceYAML {
		origin = fmt.Sprintf("Saved · v%d", sum.VersionNo)
	}
	r.Chips = append(r.Chips, listChip{Text: origin})
	if c := a.Category(); c != action.Safe {
		r.Chips = append(r.Chips, listChip{Risk: string(c)})
	}
	warn := func(class, text string) { r.Chips = append(r.Chips, listChip{Class: class, Text: text}) }
	if sum.NoApproval {
		text := "no approval"
		if sum.ApprovalUntil != nil {
			text += " until " + sum.ApprovalUntil.Local().Format("2006-01-02 15:04:05 MST")
		}
		warn("irreversible", text)
	}
	if sum.Standing == "expired" || sum.Standing == "revoked" {
		warn("", "approval required again")
	}
	if sum.IrreversibleRun {
		warn("irreversible", "irreversible, runs without confirmation")
	}
	if sum.Approval == "disabled" || sum.State != "active" {
		warn("", "disabled")
	}
	if sum.PendingReview != "" {
		warn("", "review pending")
	}
	return r
}

// webActions lists the actions by group, those without a group at the end.
func (s *Server) webActions(w http.ResponseWriter, r *http.Request, p *principal) error {
	c := s.e.Catalog()
	var groups []listGroup
	var other []listRow
	for _, a := range visibleActions(p, c) { // sorted by group and title
		row := actionRow(a, summarize(a, c))
		row.Probes = s.probeViews(a)
		if a.Group == "" {
			other = append(other, row)
			continue
		}
		if n := len(groups); n == 0 || groups[n-1].Name != a.Group {
			groups = append(groups, listGroup{Name: a.Group})
		}
		groups[len(groups)-1].Rows = append(groups[len(groups)-1].Rows, row)
	}
	if len(other) > 0 {
		name := "Other"
		if len(groups) == 0 {
			name = "" // no action has a group: no heading
		}
		groups = append(groups, listGroup{Name: name, Rows: other})
	}
	var broken int
	for _, l := range c.Loaded {
		if l.Err != nil {
			broken++
		}
	}
	s.render(w, r, p, 200, "actions", "Actions", map[string]any{"Groups": groups, "Broken": broken})
	return nil
}

// dayName is the heading of the day of t, in the time zone of now (the server's,
// as "when"). It counts calendar days, not hours, so a change of the clocks
// does not move a day.
func dayName(t, now time.Time) string {
	day := t.In(now.Location()).Format("2 Jan 2006")
	switch day {
	case now.Format("2 Jan 2006"):
		return "Today"
	case time.Date(now.Year(), now.Month(), now.Day()-1, 12, 0, 0, 0, now.Location()).Format("2 Jan 2006"):
		return "Yesterday"
	}
	return day
}

// addToDay appends a row to the group of its day; rows come newest first.
func addToDay(groups []listGroup, row listRow, now time.Time) []listGroup {
	name := dayName(row.At, now)
	if n := len(groups); n == 0 || groups[n-1].Name != name {
		groups = append(groups, listGroup{Name: name})
	}
	groups[len(groups)-1].Rows = append(groups[len(groups)-1].Rows, row)
	return groups
}

// filterLink is a quick filter of a list.
type filterLink struct {
	Label, Href string
	Current     bool
}

// filterLinks are the quick filters; the first one is the default and has no
// view in its address. They keep the search.
func filterLinks(path, current, q string, views ...[2]string) []filterLink {
	var out []filterLink
	for i, v := range views {
		query := url.Values{}
		if i > 0 {
			query.Set("view", v[0])
		}
		if q != "" {
			query.Set("q", q)
		}
		href := path
		if len(query) > 0 {
			href += "?" + query.Encode()
		}
		out = append(out, filterLink{Label: v[1], Href: href, Current: v[0] == current})
	}
	return out
}

// runViews are the states of the quick filters of the runs page. Every state
// is in exactly one of them.
var runViews = map[string][]string{
	"running":  {store.StatePendingApproval, store.StateDryRun, store.StateQueued, store.StateRunning, store.StateRestarting, store.StateReverting},
	"problems": {store.StateHalted, store.StateHaltedReverted, store.StateReverted, store.StateInterrupted, store.StateQueuedTimeout},
	"done":     {store.StateSucceeded, store.StateDenied, store.StateExpired, store.StateStale, store.StateCancelled},
}

// runMessageMax is the longest message of a run in its row, in characters.
const runMessageMax = 120

func runRow(r *store.Run, requester string) listRow {
	row := listRow{Href: "/runs/" + r.ID, Title: r.Title, Meta: requester, At: r.CreatedAt,
		State: r.State, StateLabel: strings.ReplaceAll(r.State, "_", " "), Quiet: r.State == store.StateSucceeded}
	if r.State == store.StatePendingApproval {
		row.State, row.StateLabel = store.StateQueued, "waiting for approval"
	}
	if slices.Contains(runViews["problems"], r.State) {
		if m := []rune(visibleControls(r.Message)); len(m) > runMessageMax {
			row.Message = string(m[:runMessageMax-1]) + "…"
		} else {
			row.Message = string(m)
		}
	}
	return row
}

// shortNames are the names of the clients and users by ID, loaded once for a
// whole list.
func (s *Server) shortNames(ctx context.Context) (map[string]string, error) {
	names := s.clientNames(ctx)
	users, err := s.st.Users(ctx)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		names[u.ID] = u.Username
	}
	return names, nil
}

// webRuns lists the runs by day. A chosen state or action ("More filters",
// also old addresses) goes before the quick filter.
func (s *Server) webRuns(w http.ResponseWriter, r *http.Request, p *principal) error {
	q := r.URL.Query()
	search, state, actionID := q.Get("q"), q.Get("state"), q.Get("action")
	view := q.Get("view")
	if runViews[view] == nil {
		view = "all"
	}
	limit := atoi(q.Get("limit"), 100)
	if limit <= 0 || limit > 1000 {
		limit = 100
	}
	f := store.RunFilter{ActionID: actionID, Query: search, Limit: min(limit+1, 1000), States: runViews[view]}
	manual := state != "" || actionID != ""
	if manual {
		view, f.States = "", nil
		if state != "" {
			f.States = []string{state}
		}
	}
	runs, err := s.st.ListRuns(r.Context(), f)
	if err != nil {
		return err
	}
	// The store lists at most 1000, so a full page of that size counts as cut.
	more := len(runs) > limit || limit == 1000 && len(runs) == limit
	if len(runs) > limit {
		runs = runs[:limit]
	}
	names, err := s.shortNames(r.Context())
	if err != nil {
		return err
	}
	var groups []listGroup
	now := time.Now()
	for _, run := range runs {
		var requester string
		if run.Display != nil && run.Display.RequestedBy != "" {
			requester = run.Display.Requester
		} else if id := cmp.Or(run.ClientID, run.UserID); names[id] != "" {
			requester = names[id]
		} else {
			requester = id
		}
		groups = addToDay(groups, runRow(run, requester), now)
	}
	hidden := url.Values{}
	for _, k := range []string{"view", "state", "action", "limit"} {
		if v := q.Get(k); v != "" && (k != "view" || !manual) {
			hidden.Set(k, v)
		}
	}
	s.render(w, r, p, 200, "runs", "Runs", map[string]any{
		"Groups": groups, "More": more, "Limit": limit, "Search": search, "Hidden": hidden, "Manual": manual,
		"Filtered": search != "" || manual || view != "all", "State": state, "Action": actionID,
		"Views": filterLinks("/runs", view, search, [2]string{"all", "All"}, [2]string{"running", "Running"}, [2]string{"problems", "Problems"}, [2]string{"done", "Done"}),
		"States": []string{
			store.StatePendingApproval, store.StateDryRun, store.StateQueued, store.StateRunning, store.StateRestarting, store.StateReverting, store.StateSucceeded,
			store.StateReverted, store.StateHalted, store.StateHaltedReverted, store.StateDenied, store.StateExpired, store.StateStale, store.StateQueuedTimeout,
			store.StateInterrupted, store.StateCancelled}})
	return nil
}

// documentsMax is the number of documents the page lists at most.
const documentsMax = 200

// webDocuments lists the documents by day: those shared on their own, or with
// view=all also the texts of decisions and runs.
func (s *Server) webDocuments(w http.ResponseWriter, r *http.Request, p *principal) error {
	search, view := r.URL.Query().Get("q"), r.URL.Query().Get("view")
	if view != "all" {
		view = "shared"
	}
	ds, err := s.st.ListDocuments(r.Context(), view == "shared", search, documentsMax+1)
	if err != nil {
		return err
	}
	more := len(ds) > documentsMax
	if more {
		ds = ds[:documentsMax]
	}
	var ofDecision, ofRun map[string]bool
	if view == "all" {
		if ofDecision, ofRun, err = s.st.DocumentUses(r.Context()); err != nil {
			return err
		}
	}
	names := s.clientNames(r.Context())
	var groups []listGroup
	now := time.Now()
	for _, d := range ds {
		row := listRow{Href: "/documents/" + d.ID, Title: d.Title, Meta: requesterOf(names, d.ClientID), At: d.CreatedAt}
		if d.Format == "text" || d.Format == "image" {
			row.Chips = append(row.Chips, listChip{Text: d.Format})
		}
		if ofDecision[d.ID] {
			row.Chips = append(row.Chips, listChip{Text: "decision"})
		}
		if ofRun[d.ID] {
			row.Chips = append(row.Chips, listChip{Text: "run"})
		}
		groups = addToDay(groups, row, now)
	}
	hidden := url.Values{}
	if view == "all" {
		hidden.Set("view", view)
	}
	s.render(w, r, p, 200, "documents", "Documents", map[string]any{
		"Groups": groups, "More": more, "Limit": documentsMax, "Search": search, "Hidden": hidden,
		"Views": filterLinks("/documents", view, search, [2]string{"shared", "Shared"}, [2]string{"all", "All"})})
	return nil
}

// decisionAnswer is the answer of a decision in the words of its options.
func decisionAnswer(d *store.Decision) string {
	if d.AnsweredOther() {
		return "None of these"
	}
	return strings.Join(d.AnswerLabels(), ", ")
}

// webDecisions lists the open decisions and below them the closed ones by day.
func (s *Server) webDecisions(w http.ResponseWriter, r *http.Request, p *principal) error {
	search := r.URL.Query().Get("q")
	open, closed, more, err := s.e.DecisionPage(r.Context(), search, decisionListDone)
	if err != nil {
		return err
	}
	names := s.clientNames(r.Context())
	var groups []listGroup
	if len(open) > 0 {
		g := listGroup{Name: "Open"}
		for _, d := range open {
			g.Rows = append(g.Rows, listRow{Href: "/decisions/" + d.ID, Title: d.Question,
				Meta: requesterOf(names, d.ClientID) + " · " + untilText(d.ExpiresAt)})
		}
		groups = append(groups, g)
	}
	now := time.Now()
	for _, d := range closed {
		row := listRow{Href: "/decisions/" + d.ID, Title: d.Question, Meta: requesterOf(names, d.ClientID), At: d.CreatedAt,
			State: d.State, StateLabel: d.State}
		switch d.State {
		case store.DecisionAnswered:
			row.Quiet = true
			row.Extra = &listExtra{Label: "Answer:", Value: decisionAnswer(d)}
		case store.DecisionCancelled:
			row.StateLabel = "withdrawn"
		}
		groups = addToDay(groups, row, now)
	}
	s.render(w, r, p, http.StatusOK, "decisions", "Decisions", map[string]any{
		"Groups": groups, "Open": len(open), "More": more, "Limit": decisionListDone, "Search": search, "Hidden": url.Values{}})
	return nil
}
