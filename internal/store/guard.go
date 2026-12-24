package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// A CreateGuard holds the conditions under which a new run (or a new version
// of a saved action) may be recorded: not a duplicate of an open run, and
// below every limit. CreateRunGuarded and CreateSavedVersionGuarded check it
// in the transaction that inserts the run or the version. The checks and the
// insert are therefore one step: of many requests at once, the ones after
// the first see its row and are refused, which a check before the insert
// (CheckGuard) cannot promise. CheckGuard exists to refuse early, before the
// request does work that the guard then makes useless.
//
// The step is atomic for every process that uses the database, not only for
// this one: SQLite lets one write transaction run at a time (the
// transaction starts immediate, see Open).
type CreateGuard struct {
	// Dedup, if set, makes the call return a *DuplicateError when an open
	// run (pending approval or dry run) matches. It is checked first.
	Dedup *DedupMatch
	// SameTitle, if set, makes the call return a *TitleConflictError when an
	// open ad-hoc run (pending approval or dry run) of the same client has
	// the same title. It is checked after Dedup (the same request again is a
	// duplicate, not a conflict) and before Limits.
	SameTitle *TitleMatch
	// Limits are checked in order after SameTitle. The first one reached
	// ends the call with a *LimitError.
	Limits []Limit
}

// DedupMatch is what an open run has to match to count as the same
// request. An empty ActionID matches any ad-hoc run, see
// FindPendingDuplicate.
type DedupMatch struct {
	ActionID, ClientID, UserID, ParamsHash, CodeHash, DocumentID string
}

// TitleMatch is what an open ad-hoc run has to match to hold the title of
// another request: the same client and exactly the same title (compared byte
// for byte, no folding of case or white space).
type TitleMatch struct{ ClientID, Title string }

// LimitKind says what a Limit counts.
type LimitKind int

const (
	// LimitRuns counts the runs of ActionID created within the last Within
	// (all clients if ClientID is empty), see CountRunsSince.
	LimitRuns LimitKind = iota
	// LimitOpen counts the open approvals of ClientID, see CountPending.
	LimitOpen
	// LimitOpenWithReviews counts the open approvals of ClientID (as
	// LimitOpen) and its open storage reviews, see CountPendingSaved. A
	// submission of an action is held to this one.
	LimitOpenWithReviews
)

// Limit is reached when its count is Max or more. A cooldown is a Limit of
// Max 1.
type Limit struct {
	Kind     LimitKind
	ActionID string
	ClientID string
	Within   time.Duration
	Max      int
}

// DuplicateError is returned when an open run matches CreateGuard.Dedup.
type DuplicateError struct{ RunID string }

func (e *DuplicateError) Error() string { return "an open run " + e.RunID + " has the same request" }

// TitleConflictError is returned when an open ad-hoc run of the client has the
// title of CreateGuard.SameTitle. RunID, State and Title are those of that
// run.
type TitleConflictError struct{ RunID, State, Title string }

func (e *TitleConflictError) Error() string {
	return fmt.Sprintf("an open run %s (%s) of this client already has the title %q", e.RunID, e.State, e.Title)
}

// LimitError is returned when a Limit of CreateGuard is reached. Index is the
// place of the limit in CreateGuard.Limits, Count what it counted.
type LimitError struct {
	Index, Count int
}

func (e *LimitError) Error() string { return fmt.Sprintf("limit %d reached (%d)", e.Index, e.Count) }

// CheckGuard checks g without recording anything. It returns a
// *DuplicateError, a *TitleConflictError, a *LimitError, or another error if a query failed. The
// answer can be out of date when the caller records a run afterwards: use
// CreateRunGuarded for that.
func (s *Store) CheckGuard(ctx context.Context, g *CreateGuard) error {
	return checkGuard(ctx, s.db, g)
}

// CreateRunGuarded is CreateRun with g checked in the same transaction
// before the run is inserted; see CreateGuard. With a *DuplicateError, a *TitleConflictError or a
// *LimitError nothing is recorded. A nil g checks nothing.
func (s *Store) CreateRunGuarded(ctx context.Context, r *Run, a *Approval, g *CreateGuard) error {
	return s.createRun(ctx, r, a, g)
}

// checkGuard runs on the transaction of CreateRunGuarded or, for CheckGuard,
// on the database. It must only use q: the database has one connection, so a
// query on it while the transaction is open would wait for the transaction.
func checkGuard(ctx context.Context, q queryer, g *CreateGuard) error {
	if g == nil {
		return nil
	}
	// checkDedup returns a *DuplicateError for an open run that matches
	// g.Dedup, nil for none.
	checkDedup := func() error {
		d := g.Dedup
		if d == nil {
			return nil
		}
		dup, err := findPendingDuplicate(ctx, q, d.ActionID, d.ClientID, d.UserID, d.ParamsHash, d.CodeHash, d.DocumentID)
		switch {
		case err == nil:
			return &DuplicateError{RunID: dup.ID}
		case !errors.Is(err, ErrNotFound):
			return err
		}
		return nil
	}
	if err := checkDedup(); err != nil {
		return err
	}
	if m := g.SameTitle; m != nil {
		open, err := findOpenAdhocByTitle(ctx, q, m.ClientID, m.Title)
		switch {
		case err == nil:
			// On the database (CheckGuard) the two queries are not one
			// step: the run that holds the title can have been recorded
			// after the dedup query, and it can be the same request. Ask
			// again, so that the same request is a duplicate, not a
			// conflict. (In the transaction of CreateRunGuarded nothing
			// changes between the queries and the answer is the same.)
			if err := checkDedup(); err != nil {
				return err
			}
			return &TitleConflictError{RunID: open.ID, State: open.State, Title: open.Title}
		case !errors.Is(err, ErrNotFound):
			return err
		}
	}
	t := now()
	for i, l := range g.Limits {
		var n int
		var err error
		switch l.Kind {
		case LimitRuns:
			n, err = countRunsSince(ctx, q, l.ActionID, l.ClientID, t.Add(-l.Within))
		case LimitOpen:
			n, err = countPending(ctx, q, l.ClientID)
		case LimitOpenWithReviews:
			n, err = countPending(ctx, q, l.ClientID)
			if err == nil {
				var reviews int
				reviews, err = countPendingSaved(ctx, q, l.ClientID)
				n += reviews
			}
		default:
			err = fmt.Errorf("unknown limit kind %d", l.Kind)
		}
		if err != nil {
			return err
		}
		if n >= l.Max {
			return &LimitError{Index: i, Count: n}
		}
	}
	return nil
}
