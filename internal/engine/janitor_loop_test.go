package engine

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
	"gopkg.in/yaml.v3"
)

// hangingExec is a target that does not answer: Prepare blocks until gone is
// closed, or with obeys until its context ends.
type hangingExec struct {
	*fakeExec
	gone  chan struct{}
	obeys bool
	asked chan struct{} // gets a value for every Prepare
}

func (h *hangingExec) Prepare(ctx context.Context, runID string) (executor.Session, error) {
	h.asked <- struct{}{}
	var done <-chan struct{}
	if h.obeys {
		done = ctx.Done()
	}
	select {
	case <-h.gone:
	case <-done:
		return nil, ctx.Err()
	}
	return h.fakeExec.Prepare(ctx, runID)
}

// hangingJanitor opens an engine whose janitor hangs on a target.
func hangingJanitor(t *testing.T, obeys bool) (*env, *hangingExec, *logRecorder) {
	t.Helper()
	en, _ := newLoggedEnv(t)
	a := part("a", action.Reversible, "exit 0")
	a.Test = script("exit 1")
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{a}})
	due := finishedRun(t, en, "act")
	setRunTimes(t, en, due.ID, due.FinishedAt, time.Now().Add(-time.Minute))
	en.close()

	rec := &logRecorder{}
	h := &hangingExec{fakeExec: en.fake, gone: make(chan struct{}), obeys: obeys, asked: make(chan struct{}, 100)}
	en.cfg.Approvals.TTL = action.Duration(100 * time.Millisecond)
	st, err := store.Open(context.Background(), filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	en.st = st
	en.e = New(en.cfg, st, map[string]executor.Executor{"fake": h, "noadhoc": h}, nil, secretbox.New("test-key"), slog.New(rec))
	en.e.SweepInterval, en.e.ReloadPoll = 20*time.Millisecond, 20*time.Millisecond
	if err := en.e.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	en.opened = append(en.opened, openedEngine{e: en.e, st: st})
	t.Cleanup(en.stopOpened)
	t.Cleanup(sync.OnceFunc(func() { close(h.gone) })) // before stopOpened
	select {
	case <-h.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the janitor did not start")
	}
	return en, h, rec
}

// The janitor asks targets, and one that does not answer holds up neither the
// other background jobs nor the stop of approk.
func TestJanitorDoesNotBlock(t *testing.T) {
	t.Run("sweep and reload", func(t *testing.T) {
		en, h, _ := hangingJanitor(t, false)
		r := en.request("act", nil)
		eventually(t, "the approval has expired", func() bool { return en.state(r.ID) == store.StateExpired })

		b, err := yaml.Marshal(action.Action{ID: "new", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(en.cfg.Paths.Actions, "new.yaml"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the new action is loaded", func() bool { return en.e.Catalog().Actions["new"] != nil })

		time.Sleep(10 * en.e.SweepInterval)
		if n := len(h.asked); n != 0 {
			t.Errorf("%d more janitors started while the first one was running", n)
		}
	})
	for _, c := range []struct {
		name    string
		obeys   bool
		timeout time.Duration
		warns   int
	}{
		{"shutdown, target ignores the context", false, 200 * time.Millisecond, 1},
		{"shutdown, target obeys the context", true, 30 * time.Second, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			en, _, rec := hangingJanitor(t, c.obeys)
			done := make(chan struct{})
			go func() { en.e.Shutdown(c.timeout); close(done) }()
			select {
			case <-done:
			case <-time.After(min(c.timeout, time.Second) + time.Second):
				t.Fatalf("Shutdown(%s) waits for the janitor", c.timeout)
			}
			if l := rec.find("WARN", "background jobs still active"); len(l) != c.warns {
				t.Errorf("warnings %v, want %d", l, c.warns)
			}
			if l := rec.find("WARN", "runs still active"); len(l) != 0 {
				t.Errorf("no run was active: %v", l)
			}
		})
	}
}
