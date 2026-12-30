package server

import (
	"fmt"
	"net/http"
	"time"

	"github.com/WackEarl/approk/internal/action"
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
	Text        string // a line of its own below the title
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
	r := listRow{Href: "/actions/" + a.ID, Title: a.Title, Text: a.Description}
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
