package engine

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// startSleepingDryRun requests a fixed action whose dry run sleeps for a
// minute and waits until the dry run is under way.
func startSleepingDryRun(t *testing.T, en *env) string {
	t.Helper()
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "sleep 60s")}})
	c, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(en.fake.Calls(), "a.dryrun") {
		if time.Now().After(deadline) {
			t.Fatal("the dry run did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return c.Run.ID
}

// waitDryRunKilled waits until the sleeping script of the dry run has been
// stopped (the fake records the cause of every cancelled sleep) and the dry
// run has ended.
func waitDryRunKilled(t *testing.T, en *env) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for len(en.fake.Causes()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the script of the dry run is still running 1s after the run was ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	en.e.Wait()
}

func openSide(t *testing.T, en *env) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.dbDir, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// Ending a run during its dry run must stop the script, not only close the
// database row (A4), and the cancelled dry run leaves no plan behind.
func TestCancelStopsTheRunningDryRun(t *testing.T) {
	en := newEnv(t, nil)
	id := startSleepingDryRun(t, en)
	if err := en.e.Cancel(t.Context(), id, "user:alice"); err != nil {
		t.Fatal(err)
	}
	waitDryRunKilled(t, en)
	r, _ := en.st.GetRun(t.Context(), id)
	if r.State != store.StateCancelled || r.DryRunResult != "" {
		t.Errorf("run %s, dry run result %q; want cancelled and no result", r.State, r.DryRunResult)
	}
}

func TestDenyStopsTheRunningDryRun(t *testing.T) {
	en := newEnv(t, nil)
	id := startSleepingDryRun(t, en)
	ap, err := en.st.ApprovalByRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.Deny(t.Context(), ap.ID, approver, "no"); err != nil {
		t.Fatal(err)
	}
	waitDryRunKilled(t, en)
	r, _ := en.st.GetRun(t.Context(), id)
	if r.State != store.StateDenied || r.DryRunResult != "" {
		t.Errorf("run %s, dry run result %q; want denied and no result", r.State, r.DryRunResult)
	}
}

func TestExpiryStopsTheRunningDryRun(t *testing.T) {
	en := newEnv(t, nil)
	id := startSleepingDryRun(t, en)
	if _, err := openSide(t, en).Exec(`UPDATE approvals SET expires_at = '2000-01-01T00:00:00.000000000Z' WHERE run_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	en.e.ExpireApprovals(t.Context())
	waitDryRunKilled(t, en)
	r, _ := en.st.GetRun(t.Context(), id)
	if r.State != store.StateExpired || r.DryRunResult != "" {
		t.Errorf("run %s, dry run result %q; want expired and no result", r.State, r.DryRunResult)
	}
}
