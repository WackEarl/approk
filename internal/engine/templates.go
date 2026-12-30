package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/similar"
	"github.com/WackEarl/approk/internal/store"
)

// Ad-hoc scripts as templates. Two things, neither of which touches the
// approval:
//
//   - Hints. When a person approves an ad-hoc run, approk stores a SimHash of
//     the normalised lines of its code (a fingerprint). A new ad-hoc run of
//     the same requester, executors and languages is compared against these:
//     approk shows how often similar scripts were approved before, and a line
//     diff against the most similar one. The hint never approves, skips or
//     shortens an approval; the approval is bound to the exact code as ever.
//   - Save as template. A person turns an approved ad-hoc run into the
//     definition of a fixed action. That definition goes through the normal
//     storage review (SPEC 3.1); the approval of the run is not carried over.

// candidateLimit is how many earlier approvals are compared per hint.
const candidateLimit = 500

// similarCountLimit is how many runs SimilarCounts looks at: each one means
// reading an archive.
const similarCountLimit = 50

// backfillLimit is how many approved runs without a fingerprint one
// janitor pass catches up on.
const backfillLimit = 200

// SimilarRun is an earlier approved ad-hoc run that resembles another one.
type SimilarRun struct {
	RunID      string    `json:"run_id"`
	Title      string    `json:"title"`
	ApprovedAt time.Time `json:"approved_at"`
	// Distance is the number of differing bits of the two SimHashes (0 to 64).
	Distance int `json:"distance"`
	// Identical is true when the code is byte for byte the same (same code hash).
	Identical bool `json:"identical"`
}

// Similar is the hint for an ad-hoc run: what was approved before that
// resembles it. It is information for the approver, not part of any decision.
type Similar struct {
	// Count is the number of earlier approved runs of the same requester,
	// with the same executors and languages, within templates.max_distance.
	Count int `json:"count"`
	// Suggest is true when Count reaches templates.min_similar.
	Suggest bool `json:"suggest"`
	// Best is the closest of them (ties: the newest), nil when Count is 0.
	Best *SimilarRun `json:"best,omitempty"`
	// Diff compares the code of Best (old, "-") with this run (new, "+").
	// It is empty when the code is the same or when there is no diff.
	Diff []similar.Line `json:"diff,omitempty"`
	// Same is true when Diff was computed and nothing differs.
	Same bool `json:"same,omitempty"`
	// DiffNote says why there is no diff although Best exists.
	DiffNote string `json:"diff_note,omitempty"`
	// DiffSummary is set instead of Diff when the difference is too large
	// to show (limits.diff_max_lines, limits.diff_max_bytes, or too many
	// differing lines to compute). Never part of a hash or a binding.
	DiffSummary *DiffSummary `json:"diff_summary,omitempty"`
}

// LineChange is the number of lines that differ from the closest earlier run.
type LineChange struct{ Added, Removed int }

// Changed counts the lines that differ from Best. It is nil when the two were
// not compared. It never goes by the hash: Identical does not cover targets,
// executor and time limit, the diff does.
func (out *Similar) Changed() *LineChange {
	switch {
	case out.Same:
		return &LineChange{}
	case len(out.Diff) > 0:
		added, removed := similar.Changes(out.Diff)
		return &LineChange{added, removed}
	case out.DiffSummary != nil && out.DiffSummary.Added != nil && out.DiffSummary.Removed != nil:
		return &LineChange{*out.DiffSummary.Added, *out.DiffSummary.Removed}
	}
	return nil
}

// OldShort and NewShort are the first 12 characters of the code hashes, for
// the page.
func (d *DiffSummary) OldShort() string { return shortHash(d.OldCodeHash) }

// NewShort is the short form of NewCodeHash.
func (d *DiffSummary) NewShort() string { return shortHash(d.NewCodeHash) }

// AddedCount and RemovedCount are Added and Removed for the page (0 when
// they were not computed).
func (d *DiffSummary) AddedCount() int { return derefInt(d.Added) }

// RemovedCount is Removed, or 0.
func (d *DiffSummary) RemovedCount() int { return derefInt(d.Removed) }

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// DiffSummary says how large a difference is that is not shown.
type DiffSummary struct {
	// Reason is similar.OmitLines, OmitBytes or OmitCells.
	Reason string `json:"reason"`
	// Limit is the limit that the diff exceeded (lines or bytes, by Reason);
	// 0 for OmitCells.
	Limit int `json:"limit,omitempty"`
	// DiffLines and DiffBytes are the size of the diff as it would be shown
	// (similar.Measure); 0 for OmitCells, where it is not computed.
	DiffLines int `json:"diff_lines,omitempty"`
	DiffBytes int `json:"diff_bytes,omitempty"`
	// OldLines to NewBytes are the size of the two compared texts
	// (similar.Document).
	OldLines int `json:"old_lines"`
	NewLines int `json:"new_lines"`
	OldBytes int `json:"old_bytes"`
	NewBytes int `json:"new_bytes"`
	// Added and Removed are the lines that differ; nil for OmitCells.
	Added   *int `json:"added,omitempty"`
	Removed *int `json:"removed,omitempty"`
	// OldCodeHash is the code hash of the earlier run, NewCodeHash that of
	// this run.
	OldCodeHash string `json:"old_code_hash"`
	NewCodeHash string `json:"new_code_hash"`
}

// requesterKey is the owner of a run for comparisons: the client, or the
// user if a person requested it.
func requesterKey(r *store.Run) string {
	if r.ClientID != "" {
		return "client:" + r.ClientID
	}
	return "user:" + r.UserID
}

// recordFingerprint stores the fingerprint of an ad-hoc run that was
// approved. A failure is logged and does not stop the run: the fingerprint
// only feeds hints.
func (e *Engine) recordFingerprint(ctx context.Context, r *store.Run, a *action.Action, at time.Time) {
	if r.Kind != action.KindAdhoc || !e.cfg.TemplateHintsEnabled() {
		return
	}
	f := &store.Fingerprint{RunID: r.ID, Requester: requesterKey(r), CodeHash: r.CodeHash, ApprovedAt: at}
	if h, ok := similar.SimHash(a); ok {
		f.Executors, f.Languages = similar.Group(a)
		f.SimHash = similar.Hex(h)
	}
	// A script without comparable lines gets a row with an empty SimHash: it
	// is never a candidate, and the backfill does not try it again.
	e.saveFingerprint(ctx, f)
}

// saveFingerprint stores f; a failure is logged.
func (e *Engine) saveFingerprint(ctx context.Context, f *store.Fingerprint) {
	if err := e.store.SaveFingerprint(context.WithoutCancel(ctx), f); err != nil {
		e.logStoreErr("save fingerprint", f.RunID, err)
	}
}

// backfillFingerprints gives the fingerprint to approved ad-hoc runs that
// have none, such as the runs approved before approk had this feature. It
// reads the archive (checked against the code hash of the run). A run whose
// archive is gone or does not match is marked (a row with an empty SimHash,
// see recordFingerprint) so the next pass does not try it again and the newest
// 200 such runs cannot keep the older ones from being caught up. Only a
// failure that may pass (the archive is not readable) is tried again.
func (e *Engine) backfillFingerprints(ctx context.Context) {
	if !e.cfg.TemplateHintsEnabled() {
		return
	}
	runs, err := e.store.UnfingerprintedAdhocRuns(ctx, time.Now().Add(-e.cfg.Retention.Archive.D()), backfillLimit)
	if err != nil {
		e.log.Error("fingerprints: list runs", "error", err)
		return
	}
	for _, r := range runs {
		at := r.CreatedAt
		if ap, err := e.store.ApprovalByRun(ctx, r.ID); err == nil && !ap.DecidedAt.IsZero() {
			at = ap.DecidedAt
		}
		a, err := LoadArchivedAction(r)
		if err != nil {
			e.log.Debug("fingerprints: skip run", "run", r.ID, "error", err)
			if !errors.Is(err, fs.ErrPermission) {
				e.saveFingerprint(ctx, &store.Fingerprint{RunID: r.ID, Requester: requesterKey(r), CodeHash: r.CodeHash, ApprovedAt: at})
			}
			continue
		}
		e.recordFingerprint(ctx, r, a, at)
	}
}

// SimilarApprovals compares an ad-hoc run with the earlier approved ad-hoc
// runs of the same requester. It returns nil when there is nothing to show:
// hints are off, the run is not ad-hoc, or no earlier approval is within
// templates.max_distance.
func (e *Engine) SimilarApprovals(ctx context.Context, r *store.Run, a *action.Action) (*Similar, error) {
	if !e.cfg.TemplateHintsEnabled() || r.Kind != action.KindAdhoc {
		return nil, nil
	}
	h, ok := similar.SimHash(a)
	if !ok {
		return nil, nil
	}
	ex, lang := similar.Group(a)
	cands, err := e.store.FingerprintCandidates(ctx, requesterKey(r), ex, lang, r.ID, candidateLimit)
	if err != nil {
		return nil, err
	}
	count, best, bestDist := e.matches(h, r.ID, cands)
	if best == nil {
		return nil, nil
	}
	out := &Similar{Count: count, Suggest: count >= e.cfg.Templates.MinSimilar}
	old, err := e.store.GetRun(ctx, best.RunID)
	if err != nil {
		return nil, err
	}
	out.Best = &SimilarRun{RunID: old.ID, Title: old.Title, ApprovedAt: best.ApprovedAt, Distance: bestDist, Identical: old.CodeHash == r.CodeHash}
	oa, err := LoadArchivedAction(old)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.DiffNote = "The archive of that run is gone (retention.archive), so there is no diff."
	case errors.Is(err, ErrArchiveMismatch):
		e.log.Warn("similar approvals: archive of the earlier run", "run", old.ID, "error", err)
		out.DiffNote = "The archive of that run does not match its code hash any more, so no diff is shown."
	case err != nil:
		e.log.Warn("similar approvals: archive of the earlier run", "run", old.ID, "error", err)
		out.DiffNote = "The archive of that run cannot be read, so no diff is shown."
	default:
		out.compare(e, r, old, oa, a)
	}
	return out, nil
}

// matches counts the candidates (newest first) within templates.max_distance
// of h and returns the closest one, on a tie the newest. The run itself does
// not count, and at most candidateLimit others are compared.
func (e *Engine) matches(h uint64, runID string, cands []*store.Fingerprint) (count int, best *store.Fingerprint, bestDist int) {
	bestDist = 65
	compared := 0
	for _, c := range cands {
		if c.RunID == runID {
			continue
		}
		if compared++; compared > candidateLimit {
			break
		}
		ch, err := similar.ParseHex(c.SimHash)
		if err != nil {
			continue
		}
		d := similar.Distance(h, ch)
		if d > e.cfg.Templates.MaxDistance {
			continue
		}
		count++
		if d < bestDist {
			best, bestDist = c, d
		}
	}
	return count, best, bestDist
}

// SimilarCounts is the Count of SimilarApprovals for several runs, by run ID,
// for the cards of the inbox. A run without a similar approval has no entry.
// It reads the archives of these runs, not those of the earlier ones, makes no
// diff, and looks at the first similarCountLimit ad-hoc runs only. A run that
// cannot be read has no entry either; the error names all of them and comes
// with the counts of the others.
func (e *Engine) SimilarCounts(ctx context.Context, runIDs []string) (map[string]int, error) {
	if !e.cfg.TemplateHintsEnabled() {
		return nil, nil
	}
	type group struct{ requester, executors, languages string }
	cands := map[group][]*store.Fingerprint{} // also of a group whose query failed
	out := map[string]int{}
	var errs []error
	seen := 0
	for _, id := range runIDs {
		r, err := e.store.GetRun(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", id, err))
			continue
		}
		if r.Kind != action.KindAdhoc {
			continue
		}
		if seen++; seen > similarCountLimit {
			break
		}
		a, err := LoadArchivedAction(r)
		if err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", id, err))
			continue
		}
		h, ok := similar.SimHash(a)
		if !ok {
			continue
		}
		g := group{requester: requesterKey(r)}
		g.executors, g.languages = similar.Group(a)
		list, loaded := cands[g]
		if !loaded {
			// One more than are compared: a run of the list may be in it.
			list, err = e.store.FingerprintCandidates(ctx, g.requester, g.executors, g.languages, "", candidateLimit+1)
			if err != nil {
				errs = append(errs, err)
			}
			cands[g] = list
		}
		if n, _, _ := e.matches(h, r.ID, list); n > 0 {
			out[r.ID] = n
		}
	}
	return out, errors.Join(errs...)
}

// compare sets the diff of the earlier run (oa) against this one (a), or,
// when it is too large to show, DiffSummary and DiffNote instead. A diff
// above a limit is left out altogether, never cut off: a part would look
// complete. Only the display is bounded; code hash, params hash and binding
// of the run do not depend on it, and nothing is stored.
func (out *Similar) compare(e *Engine, r, old *store.Run, oa, a *action.Action) {
	oldDoc, newDoc := similar.Document(oa), similar.Document(a)
	sum := &DiffSummary{OldLines: len(oldDoc), NewLines: len(newDoc), OldBytes: similar.TextBytes(oldDoc), NewBytes: similar.TextBytes(newDoc), OldCodeHash: old.CodeHash, NewCodeHash: r.CodeHash}
	lines, same, fits := similar.Diff(oldDoc, newDoc, 3)
	if !fits {
		sum.Reason = similar.OmitCells
		out.DiffNote = "The two scripts differ in too many lines for a diff."
		out.DiffSummary = sum
		e.log.Info("similar: diff omitted", "run", r.ID, "reason", sum.Reason, "lines", 0, "bytes", 0)
		return
	}
	n, b := similar.Measure(lines)
	maxLines, maxBytes := e.cfg.Limits.DiffMaxLines, e.cfg.Limits.DiffMaxBytes
	sum.Reason = similar.Exceeds(lines, maxLines, maxBytes)
	if sum.Reason == "" {
		out.Diff, out.Same = lines, same
		return
	}
	sum.Limit = maxLines
	if sum.Reason == similar.OmitBytes {
		sum.Limit = maxBytes
	}
	sum.DiffLines, sum.DiffBytes = n, b
	added, removed := similar.Changes(lines)
	sum.Added, sum.Removed = &added, &removed
	out.DiffNote = fmt.Sprintf("The change is too large for a diff (%d lines, %d bytes; limit %d %s): +%d / -%d lines. Read the full code.", n, b, sum.Limit, sum.Reason, added, removed)
	out.DiffSummary = sum
	e.log.Info("similar: diff omitted", "run", r.ID, "reason", sum.Reason, "lines", n, "bytes", b)
}

// TemplateInput is what a person gives when saving a run as a template.
type TemplateInput struct {
	// ID is the ID of the new fixed action ([a-z0-9-]+).
	ID string
	// Title defaults to the title of the run, Description to the reason that
	// was given for the run (an ad-hoc script has no description of its own).
	Title       string
	Description string
}

// SaveRunAsAction turns an approved ad-hoc run into a storage review: a
// pending version of a new fixed action with the exact code of the run.
// Nothing is activated and nothing runs; a person still decides in the
// storage review (SPEC 3.1), and the approval of the run does not carry over.
//
// Only an approver or admin can do this. The run has to be an ad-hoc run
// that was approved (not denied, expired or pending) and whose archive still
// matches its code hash. The definition keeps the parts, files, parameter
// definitions and env of the run; the approval mode stays "required". Its
// ID must be free: a template never becomes a new version of an action that
// already exists.
func (e *Engine) SaveRunAsAction(ctx context.Context, u *store.User, runID string, in TemplateInput) (*store.SavedVersion, bool, error) {
	if u == nil || !auth.CanApprove(u.Role) || u.Disabled {
		return nil, false, ErrForbidden
	}
	r, err := e.store.GetRun(ctx, runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, ErrNotFound
	} else if err != nil {
		return nil, false, err
	}
	if r.Kind != action.KindAdhoc {
		return nil, false, fmt.Errorf("%w: only an ad-hoc run can be saved as a template", ErrConflict)
	}
	if ap, err := e.store.ApprovalByRun(ctx, r.ID); err != nil || ap.State != "approved" {
		return nil, false, fmt.Errorf("%w: only an approved run can be saved as a template", ErrConflict)
	}
	a, err := LoadArchivedAction(r)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrConflict, err)
	}
	if _, taken := e.Catalog().Actions[in.ID]; taken {
		return nil, false, fmt.Errorf("%w: id %q is already an action", ErrConflict, in.ID)
	}
	if _, err := e.store.SavedActionByID(ctx, in.ID); err == nil {
		return nil, false, fmt.Errorf("%w: id %q belongs to a saved action", ErrConflict, in.ID)
	}
	t, err := templateOf(a, r.Reason, in)
	if err != nil {
		return nil, false, err
	}
	// The template has exactly the code that was approved for the run.
	if got := action.CodeHash(t); got != r.CodeHash {
		return nil, false, fmt.Errorf("%w: the template would differ from the approved code", ErrConflict)
	}
	req := Requester{UserID: u.ID, Actor: "user:" + u.Username}
	v, deduped, err := e.submitParsed(ctx, req, t, &store.VersionOrigin{RunID: r.ID, CreatedBy: req.Actor})
	if err != nil {
		return nil, false, err
	}
	if !deduped {
		e.audit(ctx, req.Actor, "template_saved", r.ID, t.ID, fmt.Sprintf("version=%d code_hash=%s submission=%s", v.VersionNo, v.CodeHash, v.ID))
	}
	return v, deduped, nil
}

// templateOf copies an ad-hoc action into the definition of a fixed action.
// The copy is made through JSON, so nothing is shared with the archive. An
// empty Title or Description in in is replaced by the one of the action, the
// description by the reason of the run if the action has none.
func templateOf(a *action.Action, reason string, in TemplateInput) (*action.Action, error) {
	b, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	var t action.Action
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, err
	}
	t.ID, t.Kind, t.Approval = in.ID, action.KindFixed, ""
	t.Version, t.Source, t.VersionNo, t.Status = "", "", 0, nil
	if in.Title != "" {
		t.Title = in.Title
	}
	switch {
	case in.Description != "":
		t.Description = in.Description
	case t.Description == "":
		t.Description = reason
	}
	return &t, nil
}
