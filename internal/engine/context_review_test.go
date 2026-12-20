package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
	"gopkg.in/yaml.v3"
)

func cancelled(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// An audit entry records a change that is already made, so a context that
// ended meanwhile (client gone, shutdown) does not drop it.
func TestAuditSurvivesCancelledContext(t *testing.T) {
	en := newEnv(t, nil)
	en.e.audit(cancelled(t), "system", "probe_event", "run1", "act", "")
	if got := en.auditEvents("run1"); !slices.Equal(got, []string{"probe_event"}) {
		t.Fatalf("audit events %v, want the entry written despite the cancelled context", got)
	}
}

// The archive shows the final state of a run even when the caller's context
// ended after the state change: here the shutdown begins while the expiry
// job is working on an approval.
func TestExpiredApprovalIsArchivedWhenContextEnds(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Approvals.TTL = action.Duration(time.Millisecond) })
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 0")}})
	r := en.request("act", nil)
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	en.e.OnEvent(func(ev Event) {
		if ev.Name == EventExpired {
			cancel() // shutdown begins after the approval was closed
		}
	})
	en.e.ExpireApprovals(ctx)
	got, err := en.st.GetRun(t.Context(), r.ID)
	if err != nil || got.State != store.StateExpired {
		t.Fatalf("run %v %v", got, err)
	}
	b, err := os.ReadFile(filepath.Join(got.ArchivePath, "run.json"))
	if err != nil || !strings.Contains(string(b), `"state": "expired"`) {
		t.Fatalf("run.json does not show the expired state: %v\n%s", err, b)
	}
}

// Approving a submission changes the stored version. The catalog follows
// even when the caller's context ends meanwhile; otherwise the approved
// action would be missing until some other change rebuilds the catalog.
func TestApproveSubmissionRebuildsCatalogWhenContextEnds(t *testing.T) {
	en := newEnv(t, nil)
	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "late", "echo x"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	en.e.OnEvent(func(ev Event) {
		if ev.Name == EventSubmissionApproved {
			cancel()
		}
	})
	if err := en.e.ApproveSubmission(ctx, v.ID, approver, ""); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if a := en.e.Catalog().Actions["late"]; a == nil || a.Source != action.SourceSaved {
		t.Fatalf("approved action missing from the catalog: %+v", a)
	}
}

// Reload stores the new load and remembers the directory signature. A
// context that ended must not leave the old catalog in place, because the
// poll compares only the signature and would never retry.
func TestReloadRebuildsCatalogWithCancelledContext(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "first", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	b, err := yaml.Marshal(action.Action{ID: "second", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(en.cfg.Paths.Actions, "second.yaml"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := en.e.Reload(cancelled(t)); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if en.e.Catalog().Actions["second"] == nil {
		t.Fatalf("catalog lacks the new action after a reload with a cancelled context")
	}
	if changed, err := en.e.reloadIfChanged(t.Context()); changed || err != nil {
		t.Fatalf("poll sees a change after the reload: %v %v", changed, err)
	}
}

// spyExec records whether the work directory of a probe is removed under a
// deadline: a target that stopped answering must not hold a probe slot.
type spyExec struct {
	executor.Executor
	bounded atomic.Int32 // Close calls with a deadline
	closed  atomic.Int32
}

func (s *spyExec) Language() string { return s.Executor.(executor.Declarative).Language() }
func (s *spyExec) Plan(c string) ([]string, error) {
	return s.Executor.(executor.Declarative).Plan(c)
}
func (s *spyExec) CheckReadOnly(c string) error {
	return s.Executor.(executor.ReadOnlyChecker).CheckReadOnly(c)
}

func (s *spyExec) Prepare(ctx context.Context, run string) (executor.Session, error) {
	sess, err := s.Executor.Prepare(ctx, run)
	if err != nil {
		return nil, err
	}
	return &spySession{Session: sess, spy: s}, nil
}

type spySession struct {
	executor.Session
	spy *spyExec
}

func (s *spySession) Close(ctx context.Context, remove bool) error {
	s.spy.closed.Add(1)
	if _, ok := ctx.Deadline(); ok {
		s.spy.bounded.Add(1)
	}
	return s.Session.Close(ctx, remove)
}

func TestProbeCleanupHasDeadline(t *testing.T) {
	srv, _ := slowAPI(t, 0, `{"status":"ok"}`)
	en := httpProbeEnv(t, srv, func(*config.Executor) {})
	spy := &spyExec{Executor: en.e.execs["app-api"]}
	en.e.execs["app-api"] = spy
	if r, err := en.e.Probe(t.Context(), "app-api/health", true); err != nil || r.State != ProbeOK {
		t.Fatalf("%+v %v", r, err)
	}
	if spy.closed.Load() != 1 || spy.bounded.Load() != 1 {
		t.Fatalf("session closed %d times, %d with a deadline; want one close, bounded", spy.closed.Load(), spy.bounded.Load())
	}
}
