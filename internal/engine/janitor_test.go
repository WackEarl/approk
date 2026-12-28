package engine

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// setRunTimes moves the finish time and the work directory cleanup time of
// a run, as if it had ended long ago.
func setRunTimes(t *testing.T, en *env, runID string, finished, cleanup time.Time) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := func(x time.Time) string {
		if x.IsZero() {
			return ""
		}
		return x.UTC().Format("2006-01-02T15:04:05.000000000Z")
	}
	if _, err := db.Exec(`UPDATE runs SET finished_at = ?, workdir_cleanup_at = ? WHERE id = ?`, f(finished), f(cleanup), runID); err != nil {
		t.Fatal(err)
	}
}

func finishedRun(t *testing.T, en *env, id string) *store.Run {
	t.Helper()
	r := en.request(id, nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	return en.wait(r.ID)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// TestJanitorArchiveRetention checks which archive directories the janitor
// removes: only those of final runs that finished before the cutoff.
func TestJanitorArchiveRetention(t *testing.T) {
	en, rec := newLoggedEnv(t)
	en.cfg.Retention.Archive = action.Duration(24 * time.Hour)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	old := finishedRun(t, en, "act")
	recent := finishedRun(t, en, "act")
	open := en.request("act", nil) // pending approval, never final
	setRunTimes(t, en, old.ID, time.Now().Add(-48*time.Hour), time.Time{})
	setRunTimes(t, en, open.ID, time.Now().Add(-48*time.Hour), time.Time{})

	// Directories below the archive that are not runs must stay.
	docs := filepath.Join(en.cfg.Paths.Archive, "documents", old.ID[:10]+"DOCUMENT00")
	if err := os.MkdirAll(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(en.cfg.Paths.Archive, "README")
	if err := os.WriteFile(stray, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	en.e.Janitor(t.Context())
	if exists(old.ArchivePath) {
		t.Error("archive of an old final run kept")
	}
	for name, p := range map[string]string{"recent run": recent.ArchivePath, "open run": open.ArchivePath, "document": docs, "stray file": stray} {
		if !exists(p) {
			t.Errorf("%s removed: %s", name, p)
		}
	}
	if got, err := en.st.GetRun(t.Context(), old.ID); err != nil || got.State != store.StateSucceeded {
		t.Errorf("run row must stay after its archive is removed: %v", err)
	}
	if l := rec.find("ERROR"); len(l) != 0 {
		t.Errorf("unexpected errors: %v", l)
	}
}

// TestJanitorWorkdirCleanup checks that kept work directories are removed
// once due, and only then.
func TestJanitorWorkdirCleanup(t *testing.T) {
	en, _ := newLoggedEnv(t)
	p := part("a", action.Reversible, "exit 0")
	p.Test = script("exit 1")
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
	due := finishedRun(t, en, "act")
	later := finishedRun(t, en, "act")
	setRunTimes(t, en, due.ID, due.FinishedAt, time.Now().Add(-time.Minute))
	setRunTimes(t, en, later.ID, later.FinishedAt, time.Now().Add(time.Hour))

	en.e.Janitor(t.Context())
	if got := en.fake.Removed(); !slices.Equal(got, []string{"/fake/" + due.ID, "/fake/" + due.ID + "-dryrun"}) {
		t.Fatalf("removed work directories %v, want only the due one", got)
	}
	if left, _ := en.st.RunsWithWorkdirDue(t.Context(), time.Now().Add(time.Minute)); len(left) != 0 {
		t.Fatalf("cleanup time not cleared: %v", left[0].ID)
	}
	en.e.Janitor(t.Context())
	if got := en.fake.Removed(); len(got) != 2 {
		t.Fatalf("work directory removed twice: %v", got)
	}
}

// TestJanitorPurgesExpiredSessions checks that expired login sessions are
// deleted and valid ones stay.
func TestJanitorPurgesExpiredSessions(t *testing.T) {
	en, _ := newLoggedEnv(t)
	_ = en.st.CreateUser(t.Context(), &store.User{ID: "u1", Username: "alice", PasswordHash: "h", Role: "admin"}) // exists already in newEnv
	for hash, exp := range map[string]time.Time{"expired": time.Now().Add(-time.Minute), "valid": time.Now().Add(time.Hour)} {
		if err := en.st.CreateSession(t.Context(), &store.Session{TokenHash: hash, UserID: "u1", CSRF: "c", ExpiresAt: exp}); err != nil {
			t.Fatal(err)
		}
	}
	en.e.Janitor(t.Context())
	db, err := sql.Open("sqlite", filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hashes []string
	rows, err := db.Query(`SELECT token_hash FROM sessions ORDER BY token_hash`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var h string
		rows.Scan(&h)
		hashes = append(hashes, h)
	}
	if !slices.Equal(hashes, []string{"valid"}) {
		t.Fatalf("sessions %v, want only the valid one", hashes)
	}
}

// TestJanitorLogsErrors checks that a failed removal is logged instead of
// being dropped.
func TestJanitorLogsErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	en, rec := newLoggedEnv(t)
	en.cfg.Retention.Archive = action.Duration(time.Hour)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	old := finishedRun(t, en, "act")
	setRunTimes(t, en, old.ID, time.Now().Add(-48*time.Hour), time.Time{})
	year := filepath.Dir(old.ArchivePath)
	if err := os.Chmod(year, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(year, 0o700) })

	en.e.Janitor(t.Context())
	if len(rec.find("ERROR", "archive retention", old.ID)) == 0 {
		t.Fatal("failed archive removal not logged")
	}
}

// A run that succeeded but whose work directory could not be removed (the
// connection was lost and a new one could not be opened) gets a cleanup
// time, so the janitor removes the work directory later.
func TestUnremovedWorkdirIsScheduledForCleanup(t *testing.T) {
	en, _ := newLoggedEnv(t)
	en.cfg.Retention.Workdir = action.Duration(time.Hour)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	en.fake.mu.Lock()
	en.fake.closeRemoveErr = fmt.Errorf("%w: connection lost", executor.ErrWorkdirNotRemoved)
	en.fake.mu.Unlock()
	r := finishedRun(t, en, "act")
	if r.State != store.StateSucceeded {
		t.Fatalf("state %s", r.State)
	}
	stored, err := en.st.GetRun(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.WorkdirCleanupAt.IsZero() {
		t.Fatal("no cleanup time for a work directory that could not be removed")
	}
	// Once the target answers again, the janitor removes it when due.
	en.fake.mu.Lock()
	en.fake.closeRemoveErr = nil
	en.fake.mu.Unlock()
	setRunTimes(t, en, r.ID, r.FinishedAt, time.Now().Add(-time.Minute))
	en.e.Janitor(t.Context())
	if got := en.fake.Removed(); !slices.Equal(got, []string{"/fake/" + r.ID, "/fake/" + r.ID + "-dryrun"}) {
		t.Fatalf("removed work directories %v, want the run's", got)
	}
}

// A dry run whose work directory could not be removed schedules a cleanup
// too, and the janitor removes the dry run work directory (<run>-dryrun)
// together with the run's.
func TestDryRunUnremovedWorkdirIsScheduledForCleanup(t *testing.T) {
	en, _ := newLoggedEnv(t)
	en.cfg.Retention.Workdir = action.Duration(time.Hour)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Safe, "exit 0")}})
	en.fake.mu.Lock()
	en.fake.closeRemoveErr = fmt.Errorf("%w: connection lost", executor.ErrWorkdirNotRemoved)
	en.fake.mu.Unlock()
	r := en.request("act", nil)
	en.e.dryRun(r.ID)
	stored, _ := en.st.GetRun(t.Context(), r.ID)
	if stored.WorkdirCleanupAt.IsZero() {
		t.Fatal("no cleanup time after a dry run whose work directory could not be removed")
	}
}

// requireCleanupInRetention checks that the cleanup time of a run is about one
// retention.workdir (an hour in these tests) from now.
func requireCleanupInRetention(t *testing.T, en *env, runID string) *store.Run {
	t.Helper()
	r, err := en.st.GetRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(r.WorkdirCleanupAt); d < 59*time.Minute || d > time.Hour {
		t.Errorf("cleanup time %v, want about an hour from now", r.WorkdirCleanupAt)
	}
	return r
}

func newRetentionEnv(t *testing.T) *env {
	t.Helper()
	en := newEnv(t, func(c *config.Config) { c.Retention.Workdir = action.Duration(time.Hour) })
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	return en
}

// A run that was active when approk died gets a cleanup time: its work
// directory is removed when that has passed, and not before.
func TestInterruptedWorkdirIsRemovedAfterRetention(t *testing.T) {
	en := newRetentionEnv(t)
	r := en.request("act", nil)
	en.forceState(r.ID, store.StateRunning)
	if _, err := en.st.TryLock(t.Context(), r.ID, []string{"host"}); err != nil {
		t.Fatal(err)
	}
	en.reopen()

	if got := requireCleanupInRetention(t, en, r.ID); got.State != store.StateInterrupted {
		t.Fatalf("state %s", got.State)
	}
	if locks, _ := en.st.LocksOf(t.Context(), r.ID); !slices.Equal(locks, []string{"host"}) {
		t.Errorf("locks %v, want them kept", locks)
	}
	en.e.Janitor(t.Context())
	if got := en.fake.Removed(); len(got) != 0 {
		t.Fatalf("removed before the time: %v", got)
	}
	setRunTimes(t, en, r.ID, time.Now(), time.Now().Add(-time.Minute))
	en.e.Janitor(t.Context())
	if got := en.fake.Removed(); !slices.Equal(got, []string{"/fake/" + r.ID, "/fake/" + r.ID + "-dryrun"}) {
		t.Fatalf("removed work directories %v", got)
	}
}

// Both kinds of dry run that a restart interrupts get a cleanup time.
func TestInterruptedWorkdirOfDryRuns(t *testing.T) {
	for name, leave := range map[string]func(*env, string){
		"run in dry_run": func(en *env, id string) { en.forceState(id, store.StateDryRun) },
		"waiting run":    func(*env, string) {},
	} {
		t.Run(name, func(t *testing.T) {
			en := newRetentionEnv(t)
			r := en.request("act", nil)
			if err := en.st.SetDryRun(t.Context(), r.ID, "running", ""); err != nil {
				t.Fatal(err)
			}
			leave(en, r.ID)
			en.reopen()
			en.e.Wait()
			if got := requireCleanupInRetention(t, en, r.ID); got.State != store.StatePendingApproval || got.DryRunState != "failed" {
				t.Errorf("run %s, dry run %s", got.State, got.DryRunState)
			}
		})
	}
}

// The janitor leaves a working run alone, also when its cleanup time (from an
// earlier interrupted dry run) has passed. It removes the directory later.
func TestInterruptedWorkdirJanitorSkipsWorkingRuns(t *testing.T) {
	for _, state := range []string{store.StateDryRun, store.StateRunning, store.StateReverting, store.StateRestarting, "manual dry run"} {
		t.Run(state, func(t *testing.T) {
			en := newRetentionEnv(t)
			r := en.request("act", nil)
			if state == "manual dry run" {
				if err := en.st.SetDryRun(t.Context(), r.ID, "running", ""); err != nil {
					t.Fatal(err)
				}
			} else {
				en.forceState(r.ID, state)
			}
			setRunTimes(t, en, r.ID, time.Time{}, time.Now().Add(-time.Minute))
			en.e.Janitor(t.Context())
			if got := en.fake.Removed(); len(got) != 0 {
				t.Fatalf("removed work directories of a working run: %v", got)
			}
			if state == "manual dry run" {
				if err := en.st.SetDryRun(t.Context(), r.ID, "done", ""); err != nil {
					t.Fatal(err)
				}
			} else {
				en.forceState(r.ID, store.StatePendingApproval)
			}
			en.e.Janitor(t.Context())
			if got := en.fake.Removed(); len(got) != 2 {
				t.Fatalf("removed work directories %v, want those of the idle run", got)
			}
		})
	}
}
