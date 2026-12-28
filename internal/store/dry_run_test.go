package store

import (
	"testing"
	"time"
)

// createDryRun stores a run in the given states.
func createDryRun(t *testing.T, s *Store, id, state, dryRunState string) {
	t.Helper()
	r := newRun(id, "c1", state)
	r.DryRunState, r.DryRunResult = dryRunState, "old"
	var ap *Approval
	if state == StatePendingApproval || state == StateDryRun {
		ap = &Approval{ID: "a-" + id, State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
	}
	if err := s.CreateRun(t.Context(), r, ap); err != nil {
		t.Fatal(err)
	}
}

// StartDryRun checks the state of the run and of its dry run in the statement
// itself, and changes nothing when it refuses.
func TestStartDryRun(t *testing.T) {
	for _, tc := range []struct {
		name, state, dryRun string
		want                bool
	}{
		{"no dry run before", StatePendingApproval, "", true},
		{"after a dry run", StatePendingApproval, "done", true},
		{"after a failed dry run", StatePendingApproval, "failed", true},
		{"dry run is running", StatePendingApproval, "running", false},
		{"automatic dry run", StateDryRun, "", false},
		{"approved", StateQueued, "", false},
		{"running", StateRunning, "done", false},
		{"denied", StateDenied, "", false},
		{"stale", StateStale, "failed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t)
			createDryRun(t, s, "r1", tc.state, tc.dryRun)
			got, err := s.StartDryRun(t.Context(), "r1")
			if err != nil || got != tc.want {
				t.Fatalf("StartDryRun() = %v, %v; want %v", got, err, tc.want)
			}
			wantState, wantResult := tc.dryRun, "old"
			if tc.want {
				wantState, wantResult = "running", ""
			}
			r, err := s.GetRun(t.Context(), "r1")
			if err != nil {
				t.Fatal(err)
			}
			if r.State != tc.state || r.DryRunState != wantState || r.DryRunResult != wantResult {
				t.Errorf("run %s, dry run %q %q; want %s, %q %q", r.State, r.DryRunState, r.DryRunResult, tc.state, wantState, wantResult)
			}
		})
	}
}

// FailPendingDryRuns ends only dry runs that are running, of runs that wait for
// their approval.
func TestFailPendingDryRuns(t *testing.T) {
	s := open(t)
	cases := []struct{ id, state, dryRun, wantDryRun, wantResult string }{
		{"r1", StatePendingApproval, "running", "failed", "interrupted"},
		{"r2", StatePendingApproval, "running", "failed", "interrupted"},
		{"r3", StatePendingApproval, "done", "done", "old"},
		{"r4", StatePendingApproval, "", "", "old"},
		{"r5", StateDryRun, "running", "running", "old"},
	}
	for _, tc := range cases {
		createDryRun(t, s, tc.id, tc.state, tc.dryRun)
	}
	if err := s.FailPendingDryRuns(t.Context(), "interrupted", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		r, err := s.GetRun(t.Context(), tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if r.State != tc.state || r.DryRunState != tc.wantDryRun || r.DryRunResult != tc.wantResult {
			t.Errorf("%s: run %s, dry run %q %q; want %s, %q %q", tc.id, r.State, r.DryRunState, r.DryRunResult, tc.state, tc.wantDryRun, tc.wantResult)
		}
	}
}
