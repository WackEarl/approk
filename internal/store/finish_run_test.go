package store

import (
	"slices"
	"testing"
)

// FinishRun stores the final state and releases the locks, both or neither.
func TestFinishRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trigger string // makes one of the two statements fail
		from    []string
		wantOK  bool
		wantErr bool
	}{
		{"both", "", []string{StateQueued, StateRunning}, true, false},
		{"not in an expected state", "", []string{StateReverting}, false, false},
		{"the state fails", "BEFORE UPDATE OF state ON runs", []string{StateRunning}, false, true},
		{"the locks fail", "BEFORE DELETE ON locks", []string{StateRunning}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t)
			ctx := t.Context()
			for _, id := range []string{"r1", "r2"} {
				if err := s.CreateRun(ctx, newRun(id, "c1", StateRunning), nil); err != nil {
					t.Fatal(err)
				}
				if _, err := s.TryLock(ctx, id, []string{"host-" + id}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.trigger != "" {
				if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail `+tc.trigger+` BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
					t.Fatal(err)
				}
			}
			ok, err := s.FinishRun(ctx, "r1", tc.from, StateSucceeded, "done")
			if ok != tc.wantOK || (err != nil) != tc.wantErr {
				t.Fatalf("FinishRun() = %v, %v; want %v, error %v", ok, err, tc.wantOK, tc.wantErr)
			}
			state, message, locks := StateRunning, "", []string{"host-r1"}
			if tc.wantOK {
				state, message, locks = StateSucceeded, "done", nil
			}
			r, err := s.GetRun(ctx, "r1")
			if err != nil {
				t.Fatal(err)
			}
			if r.State != state || r.Message != message || r.FinishedAt.IsZero() == tc.wantOK {
				t.Errorf("run is %q (%q), finished %v; want %q", r.State, r.Message, r.FinishedAt, state)
			}
			if got, err := s.LocksOf(ctx, "r1"); err != nil || !slices.Equal(got, locks) {
				t.Errorf("LocksOf(r1) = %v, %v; want %v", got, err, locks)
			}
			if got, _ := s.LocksOf(ctx, "r2"); !slices.Equal(got, []string{"host-r2"}) {
				t.Errorf("LocksOf(r2) = %v, want them untouched", got)
			}
		})
	}
}
