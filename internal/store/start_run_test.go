package store

import (
	"testing"
	"time"
)

// StartRun starts a queued run only while its saved action is active, in the
// statement itself.
func TestStartRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		saved   string // state of the saved action "act"; "" = no such row
		savedID string // what the caller passes
		state   string // state of the run before
		want    bool
	}{
		{"queued, saved action active", SavedActive, "act", StateQueued, true},
		{"queued, saved action disabled", SavedDisabled, "act", StateQueued, false},
		{"queued, saved action deleted", SavedDeleted, "act", StateQueued, false},
		{"queued, saved action missing", "", "act", StateQueued, false},
		{"queued, no saved action given (YAML, ad-hoc)", SavedDisabled, "", StateQueued, true},
		{"queued, no row and none given", "", "", StateQueued, true},
		{"cancelled, saved action active", SavedActive, "act", StateCancelled, false},
		{"already running", SavedActive, "act", StateRunning, false},
		{"pending approval", SavedActive, "act", StatePendingApproval, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t)
			ctx := t.Context()
			if tc.saved != "" {
				stamp := ts(time.Now())
				if _, err := s.db.ExecContext(ctx, `INSERT INTO saved_actions (id, state, active_version_no, created_at, updated_at) VALUES ('act', ?, 1, ?, ?)`, tc.saved, stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			r := newRun("r1", "c1", tc.state)
			var ap *Approval
			if tc.state == StatePendingApproval {
				ap = &Approval{ID: "a1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
			}
			if err := s.CreateRun(ctx, r, ap); err != nil {
				t.Fatal(err)
			}
			got, err := s.StartRun(ctx, "r1", tc.savedID)
			if err != nil || got != tc.want {
				t.Fatalf("StartRun = %v, %v; want %v", got, err, tc.want)
			}
			run, err := s.GetRun(ctx, "r1")
			if err != nil {
				t.Fatal(err)
			}
			wantState := tc.state
			if tc.want {
				wantState = StateRunning
			}
			if run.State != wantState {
				t.Errorf("run is %s, want %s", run.State, wantState)
			}
			if started := !run.StartedAt.IsZero(); started != tc.want {
				t.Errorf("started_at set = %v, want %v", started, tc.want)
			}
		})
	}
}

// A second start of the same run changes nothing.
func TestStartRunTwice(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.CreateRun(ctx, newRun("r1", "c1", StateQueued), nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.StartRun(ctx, "r1", ""); err != nil || !ok {
		t.Fatalf("first StartRun = %v, %v", ok, err)
	}
	if ok, err := s.StartRun(ctx, "r1", ""); err != nil || ok {
		t.Fatalf("second StartRun = %v, %v; want false", ok, err)
	}
}
