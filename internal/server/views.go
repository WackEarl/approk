package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// actionSummary is the list view of a fixed action. NoApproval is true while
// a request runs without approval. Standing is the state of the standing
// approval (approval: none): "active", "expired" (approval_until has passed)
// or "revoked" (a person ended it); an expired or revoked one needs an
// approval again.
type actionSummary struct {
	ID            string         `json:"id"`
	Title         string         `json:"title"`
	Description   string         `json:"description,omitempty"`
	Group         string         `json:"group,omitempty"`
	Source        string         `json:"source"`
	VersionNo     int            `json:"version_no,omitempty"`
	Version       string         `json:"version"`
	Approval      string         `json:"approval"`
	Categories    []string       `json:"categories"`
	Params        []action.Param `json:"params,omitempty"`
	State         string         `json:"state"`
	NoApproval    bool           `json:"no_approval"`
	Standing      string         `json:"standing_approval,omitempty"`
	ApprovalUntil *time.Time     `json:"approval_until,omitempty"`
	RevokedBy     string         `json:"revoked_by,omitempty"` // users only
	RevokedAt     *time.Time     `json:"revoked_at,omitempty"`
	// EarlierRevoked is when a person ended the standing approval of an
	// earlier version of this action: the definition changed since, so the
	// revocation does not apply to this version.
	EarlierRevoked  *time.Time `json:"earlier_revocation_at,omitempty"`
	IrreversibleRun bool       `json:"irreversible_without_confirmation"`
	PendingReview   string     `json:"pending_submission_id,omitempty"`
}

// forCaller leaves out what only a person may read: who revoked a standing
// approval. A client sees that it was revoked and when.
func (s actionSummary) forCaller(p *principal) actionSummary {
	if p.user == nil {
		s.RevokedBy = ""
	}
	return s
}

// approvalLabel is the approval mode as a client should read it now: a
// standing approval that ended counts as required.
func approvalLabel(s actionSummary) string {
	switch {
	case s.Standing == engine.StandingExpired || s.Standing == engine.StandingRevoked:
		return "required (the standing approval " + s.Standing + ")"
	case s.Standing == engine.StandingActive && s.ApprovalUntil != nil:
		return "none until " + s.ApprovalUntil.UTC().Format(time.RFC3339)
	}
	return s.Approval
}

func summarize(a *action.Action, c *engine.Catalog) actionSummary {
	sum := actionSummary{ID: a.ID, Title: a.Title, Description: a.Description, Group: a.Group,
		Source: a.Source, VersionNo: a.VersionNo, Version: a.Version, Approval: a.Approval, State: "active"}
	if sum.Source == "" {
		sum.Source = action.SourceYAML
	}
	if sum.Approval == "" {
		sum.Approval = action.ApprovalRequired
	}
	seen := map[string]bool{}
	for _, p := range a.Parts {
		if !seen[string(p.Category)] {
			seen[string(p.Category)] = true
			sum.Categories = append(sum.Categories, string(p.Category))
		}
	}
	sort.Strings(sum.Categories)
	for _, p := range a.Params {
		if p.Secret {
			p.Default = nil
		}
		sum.Params = append(sum.Params, p)
	}
	sum.Standing = c.StandingState(a, time.Now())
	sum.NoApproval = sum.Standing == engine.StandingActive
	if sum.Standing != "" && !a.ApprovalUntil.IsZero() {
		until := a.ApprovalUntil
		sum.ApprovalUntil = &until
	}
	if r := c.Revocation(a); r != nil && sum.Standing == engine.StandingRevoked {
		sum.RevokedBy, sum.RevokedAt = r.RevokedBy, &r.RevokedAt
	}
	if r := c.EarlierRevocation(a); r != nil && a.Approval == action.ApprovalNone {
		at := r.RevokedAt
		sum.EarlierRevoked = &at
	}
	sum.IrreversibleRun = sum.NoApproval && seen[string(action.Irreversible)]
	if info := c.Saved[a.ID]; info != nil {
		sum.State = info.State
		if info.Pending != nil {
			sum.PendingReview = info.Pending.ID
		}
	}
	return sum
}

// visibleActions lists the actions a caller may see, sorted by group and title.
func visibleActions(p *principal, c *engine.Catalog) []*action.Action {
	var out []*action.Action
	for _, a := range c.Actions {
		if p.client != nil && !engine.AllowedAction(p.client.Permissions.Actions, a) {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Title < out[j].Title
	})
	return out
}

// canSeeRun reports whether the caller may read a run.
func canSeeRun(p *principal, r *store.Run) bool {
	if p.user != nil {
		return true
	}
	return p.client.Permissions.ReadAllRuns || r.ClientID == p.client.ID
}

// approvalItem is one entry of the approval inbox.
type approvalItem struct {
	Type       string    `json:"type"` // run or action_submission
	ID         string    `json:"id"`
	RunID      string    `json:"run_id,omitempty"`
	ActionID   string    `json:"action_id"`
	Title      string    `json:"title"`
	Kind       string    `json:"kind,omitempty"`
	VersionNo  int       `json:"version_no,omitempty"`
	Categories []string  `json:"categories"`
	Requester  string    `json:"requester"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	DryRun     string    `json:"dry_run_state,omitempty"`
	// Given and Required are the approvals so far and the approvals needed
	// (approvals.min_approvals).
	Given    int `json:"approvals_given"`
	Required int `json:"approvals_required"`
	// Display is the display of the run, see store.Run.
	Display *action.RunDisplay `json:"display,omitempty"`
}

func (s *Server) requesterName(ctx context.Context, clientID, userID string) string {
	if clientID != "" {
		if c, err := s.st.ClientByID(ctx, clientID); err == nil {
			return "client:" + c.Name
		}
		return "client:" + clientID
	}
	if u, err := s.st.UserByID(ctx, userID); err == nil {
		return "user:" + u.Username
	}
	return ""
}

// runRequester is who asked for a run, as the pages show it: with the name that
// the client gave ("homey (via mcportal)") when the display of the run has one.
// The API has requesterName: a name that approk did not check is only shown.
func (s *Server) runRequester(ctx context.Context, r *store.Run) string {
	if r.Display != nil && r.Display.RequestedBy != "" {
		return r.Display.Requester
	}
	return s.requesterName(ctx, r.ClientID, r.UserID)
}

// inbox lists open run approvals and storage reviews, oldest first. An
// approval that is held for its reviews is not listed (the API, the page and
// the counter all use this list).
func (s *Server) inbox(ctx context.Context) ([]approvalItem, error) {
	aps, err := s.st.PendingApprovals(ctx)
	if err != nil {
		return nil, err
	}
	var out []approvalItem
	for _, ap := range aps {
		if ap.Held() {
			continue // waits for its reviews, announced when they are answered (SPEC 9.5)
		}
		r, err := s.st.GetRun(ctx, ap.RunID)
		if err != nil {
			continue
		}
		cats := map[string]bool{}
		var list []string
		for _, p := range r.Parts {
			if !cats[p.Category] {
				cats[p.Category] = true
				list = append(list, p.Category)
			}
		}
		sort.Strings(list)
		out = append(out, approvalItem{Type: "run", ID: ap.ID, RunID: r.ID, ActionID: r.ActionID, Title: r.Title, Kind: r.Kind,
			Categories: list, Requester: s.requesterName(ctx, r.ClientID, r.UserID), CreatedAt: ap.CreatedAt, ExpiresAt: ap.ExpiresAt, DryRun: r.DryRunState,
			Given: ap.Given, Required: s.e.RequiredApprovals(), Display: r.Display})
	}
	subs, err := s.st.PendingSavedVersions(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range subs {
		it := approvalItem{Type: "action_submission", ID: v.ID, ActionID: v.ActionID, VersionNo: v.VersionNo,
			Requester: s.requesterName(ctx, v.ClientID, ""), CreatedAt: v.SubmittedAt, ExpiresAt: v.ExpiresAt, Required: s.e.RequiredApprovals()}
		if votes, err := s.st.SubmissionVotes(ctx, v.ID); err == nil {
			for _, vt := range votes {
				if vt.Decision == "approve" && vt.Counts {
					it.Given++
				}
			}
		}
		if a, err := engine.SubmissionAction(v); err == nil {
			it.Title = a.Title
			it.Categories = summarize(a, &engine.Catalog{}).Categories
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// readLog returns the tail of a run log (whole run or one part). It reads
// through an os.Root on the run's archive, so no name taken from a request or
// from an archived definition can lead outside of it.
func readLog(r *store.Run, a *action.Action, part string, maxLines int, dry bool) (string, bool, error) {
	root, err := os.OpenRoot(r.ArchivePath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	defer func() { _ = root.Close() }()
	var files []string
	if part == "" {
		name := "run.log"
		if dry {
			name = "dryrun.log"
		}
		files = []string{name}
	} else {
		idx := -1
		if a != nil {
			for i, p := range a.Parts {
				if p.ID == part {
					idx = i
				}
			}
		}
		if idx < 0 {
			return "", false, store.ErrNotFound
		}
		dir := fmt.Sprintf("parts/%02d-%s", idx+1, a.Parts[idx].ID)
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", false, err
		}
		for _, e := range entries { // sorted by name
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".log") {
				files = append(files, dir+"/"+e.Name())
			}
		}
	}
	var b strings.Builder
	for _, f := range files {
		data, err := root.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", false, err
		}
		if part != "" {
			b.WriteString("== " + strings.TrimSuffix(path.Base(f), ".log") + " ==\n")
		}
		b.Write(data)
	}
	lines := strings.SplitAfter(b.String(), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	truncated := false
	if maxLines > 0 && len(lines) > maxLines {
		lines, truncated = lines[len(lines)-maxLines:], true
	}
	return strings.Join(lines, ""), truncated, nil
}
