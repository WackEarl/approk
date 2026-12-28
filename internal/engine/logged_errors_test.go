package engine

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// logRecorder is a slog handler that keeps every record. hook, when set,
// is called synchronously for each record.
type logRecorder struct {
	mu   sync.Mutex
	recs []string
	hook func(level slog.Level, msg string)
}

func (l *logRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *logRecorder) WithGroup(string) slog.Handler            { return l }
func (l *logRecorder) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", r.Level, r.Message)
	r.Attrs(func(a slog.Attr) bool { fmt.Fprintf(&b, " %s=%v", a.Key, a.Value); return true })
	l.mu.Lock()
	l.recs = append(l.recs, b.String())
	hook := l.hook
	l.mu.Unlock()
	if hook != nil {
		hook(r.Level, r.Message)
	}
	return nil
}

// find returns the records that contain every part.
func (l *logRecorder) find(parts ...string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, r := range l.recs {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(r, p)
		}
		if ok {
			out = append(out, r)
		}
	}
	return out
}

func newLoggedEnv(t *testing.T) (*env, *logRecorder) {
	t.Helper()
	rec := &logRecorder{}
	en := newEnv(t, nil)
	en.close()
	en.log = slog.New(rec)
	en.open()
	return en, rec
}

// injectFailure makes the store fail statements through a trigger, the way
// a busy or broken database would. It returns a function that removes the
// trigger again.
func injectFailure(t *testing.T, en *env, name, trigger string) func() {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER ` + name + ` ` + trigger + ` BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := db.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
			t.Error(err)
		}
	}
}

func lockedAction(en *env) {
	p := part("a", action.Safe, "exit 0")
	p.Targets = []string{"file:/x"}
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
}

// A transient failure to release the locks is retried, so the targets do
// not stay blocked for later runs.
func TestUnlockFailureIsRetried(t *testing.T) {
	en, rec := newLoggedEnv(t)
	lockedAction(en)
	drop := injectFailure(t, en, "fail_unlock", "BEFORE DELETE ON locks")
	var once sync.Once
	rec.hook = func(level slog.Level, msg string) {
		if level >= slog.LevelWarn && strings.Contains(msg, "release locks") {
			once.Do(drop)
		}
	}
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	en.e.Wait()
	if r.State != store.StateSucceeded {
		t.Fatalf("state %s (%s)", r.State, r.Message)
	}
	if l, _ := en.st.LocksOf(t.Context(), r.ID); len(l) != 0 {
		t.Fatalf("locks left after a transient unlock failure: %v", l)
	}
	if len(rec.find("release locks", r.ID, "injected")) == 0 {
		t.Fatal("unlock failure not logged")
	}
}

// When the locks cannot be released at all, this is logged as an error and
// audited, so an operator can release them by hand.
func TestUnlockFailureIsReported(t *testing.T) {
	en, rec := newLoggedEnv(t)
	lockedAction(en)
	injectFailure(t, en, "fail_unlock", "BEFORE DELETE ON locks")
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	en.e.Wait()
	if l, _ := en.st.LocksOf(t.Context(), r.ID); len(l) != 1 {
		t.Fatalf("locks %v, want the one that could not be released", l)
	}
	if len(rec.find("ERROR", "locks still held", r.ID)) == 0 {
		t.Fatal("locks left held without an error log")
	}
	if ev := en.auditEvents(r.ID); !slices.Contains(ev, "locks_release_failed") {
		t.Fatalf("no audit entry for the held locks: %v", ev)
	}
}

// Errors when the dry run result is stored are logged, not dropped.
func TestDryRunStoreErrorIsLogged(t *testing.T) {
	en, rec := newLoggedEnv(t)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{dryPart("a", action.Reversible, "echo plan")}})
	injectFailure(t, en, "fail_dry", "BEFORE UPDATE OF dry_run_result ON runs WHEN NEW.dry_run_state = 'done'")
	c, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	en.e.Wait()
	if len(rec.find("ERROR", "dry run", c.Run.ID, "injected")) == 0 {
		t.Fatal("dry run store error not logged")
	}
}

// Errors when the work directory cleanup time is stored are logged.
func TestWorkdirCleanupStoreErrorIsLogged(t *testing.T) {
	en, rec := newLoggedEnv(t)
	p := part("a", action.Reversible, "exit 0")
	p.Test = script("exit 1")
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{p}})
	injectFailure(t, en, "fail_cleanup", "BEFORE UPDATE OF workdir_cleanup_at ON runs")
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	en.e.Wait()
	if r.State != store.StateReverted && r.State != store.StateHalted {
		t.Fatalf("state %s, want a state that keeps the work directory", r.State)
	}
	if len(rec.find("ERROR", "work directory cleanup", r.ID, "injected")) == 0 {
		t.Fatal("workdir cleanup store error not logged")
	}
}

// While the service shuts down, the pauses between unlock attempts do not
// delay the shutdown.
func TestUnlockRetryDoesNotDelayShutdown(t *testing.T) {
	en, _ := newLoggedEnv(t)
	lockedAction(en)
	injectFailure(t, en, "fail_unlock", "BEFORE DELETE ON locks")
	en.e.UnlockPauses = []time.Duration{5 * time.Second, 5 * time.Second}
	if holder, err := en.st.TryLock(t.Context(), "run", []string{"file:/x"}); holder != "" || err != nil {
		t.Fatal(holder, err)
	}
	en.e.stop() // shutdown began
	start := time.Now()
	en.e.releaseRunLocks(t.Context(), "run", "act")
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("release locks took %s after shutdown began", d)
	}
}

// breakCatalogRebuild makes the catalog rebuild fail the way a broken table
// would: it reads the revocations, which are gone.
func breakCatalogRebuild(t *testing.T, en *env) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`DROP TABLE standing_revocations`); err != nil {
		t.Fatal(err)
	}
}

// A catalog that cannot be rebuilt after a submission or an expiry does not
// fail the caller (the change is stored), but it is logged: the catalog is the
// old one until the next rebuild.
func TestCatalogRebuildErrorIsLogged(t *testing.T) {
	en, rec := newLoggedEnv(t)
	en.cfg.Approvals.TTL = action.Duration(time.Millisecond)
	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "logged-one", "echo v1"))
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.find("rebuild catalog failed"); len(got) != 0 {
		t.Fatalf("logged before the failure was injected: %v", got)
	}
	breakCatalogRebuild(t, en)

	time.Sleep(5 * time.Millisecond)
	en.e.ExpireApprovals(t.Context())
	if got, _ := en.st.SavedVersionByID(t.Context(), v.ID); got.State != store.VersionExpired {
		t.Fatalf("the submission is %s, want expired (the expiry stands when the rebuild fails)", got.State)
	}
	if len(rec.find("ERROR", "rebuild catalog failed", "after=submission expired", "standing_revocations")) == 0 {
		t.Errorf("expiry: catalog rebuild error not logged: %q", rec.recs)
	}

	en.cfg.Approvals.TTL = action.Duration(time.Hour)
	if _, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "logged-two", "echo v1")); err != nil {
		t.Fatalf("a failed rebuild must not fail the submission: %v", err)
	}
	if len(rec.find("ERROR", "rebuild catalog failed", "after=submission error", "standing_revocations")) == 0 {
		t.Errorf("submission: catalog rebuild error not logged: %q", rec.recs)
	}
}
