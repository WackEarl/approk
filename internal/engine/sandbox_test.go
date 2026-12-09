package engine

import (
	"database/sql"

	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// isoFake is a fake executor that confines scripts: it reports a
// configured isolation and an enforced sandbox per execution.
type isoFake struct {
	*fakeExec
	mu  sync.Mutex
	iso string
}

func (f *isoFake) Isolation() string { f.mu.Lock(); defer f.mu.Unlock(); return f.iso }

func (f *isoFake) set(iso string) { f.mu.Lock(); defer f.mu.Unlock(); f.iso = iso }

func (f *isoFake) Prepare(ctx context.Context, runID string) (executor.Session, error) {
	s, err := f.fakeExec.Prepare(ctx, runID)
	return isoSession{s}, err
}

type isoSession struct{ executor.Session }

func (s isoSession) Exec(ctx context.Context, req executor.ExecRequest, log io.Writer) (executor.ExecResult, error) {
	res, err := s.Session.Exec(ctx, req, log)
	res.Sandbox = "enforced: test profile"
	return res, err
}

func newIsoEnv(t *testing.T) (*env, *isoFake) {
	t.Helper()
	en := newEnv(t, nil)
	iso := &isoFake{fakeExec: en.fake, iso: "profile workdir"}
	en.e.execs["fake"] = iso
	en.execs = en.e.execs // survives a simulated restart (en.open)
	return en, iso
}

func TestSandboxIsStoredAndShownPerPart(t *testing.T) {
	en, _ := newIsoEnv(t)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	if r.Parts[0].Isolation != "profile workdir" {
		t.Fatalf("configured isolation not stored: %+v", r.Parts[0])
	}
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	if r.State != store.StateSucceeded {
		t.Fatal(r.State, r.Message)
	}
	if got := r.Parts[0].Sandbox; got != "enforced: test profile" {
		t.Fatalf("enforced sandbox not stored: %q", got)
	}
	b, _ := os.ReadFile(filepath.Join(r.ArchivePath, "parts/01-a/run.log"))
	if !strings.Contains(string(b), "sandbox: enforced: test profile") {
		t.Fatalf("sandbox missing in part log: %q", b)
	}
}

func TestWeakerSandboxAfterApprovalStopsRun(t *testing.T) {
	en, iso := newIsoEnv(t)
	slow := part("a", action.Safe, "sleep 400ms")
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{slow, part("b", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.waitState(r.ID, store.StateRunning)
	iso.set("profile none") // the admin weakens the sandbox while the run is under way
	r = en.wait(r.ID)
	if r.State != store.StateHalted || !strings.Contains(r.Message, "approval no longer valid") {
		t.Fatalf("state %s (%s), want halted because of the binding hash", r.State, r.Message)
	}
	for _, c := range en.fake.Calls() {
		if strings.HasPrefix(c, "b.") {
			t.Fatalf("part b ran with a weaker sandbox: %v", en.fake.Calls())
		}
	}
}

func TestDryRunPlanIsLabelledAsReported(t *testing.T) {
	en, _ := newIsoEnv(t)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo would do x")}})
	c, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "because", "", true)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, _ := en.st.GetRun(t.Context(), c.Run.ID)
		if r.DryRunState == "done" || r.DryRunState == "failed" {
			if !strings.Contains(r.DryRunResult, "reported by the script") {
				t.Fatalf("plan not labelled: %q", r.DryRunResult)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("dry run stuck: %s", r.DryRunState)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// N1: the isolation shown on an open approval is the one stored when the
// run was created. If the sandbox configuration changes before the
// decision, approving must not bind the new configuration unseen.
func TestIsolationChangeBeforeApprovalInvalidatesIt(t *testing.T) {
	en, iso := newIsoEnv(t)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	if r.State != store.StatePendingApproval || r.Parts[0].Isolation != "profile workdir" {
		t.Fatalf("state %s, isolation %q", r.State, r.Parts[0].Isolation)
	}
	iso.set("profile workdir, write paths /srv/wp") // config change and restart
	err := en.approve(r.ID, ApprovalInput{})
	if err == nil {
		t.Error("approval accepted although the isolation changed since the request")
	}
	got, _ := en.st.GetRun(t.Context(), r.ID)
	if got.State == store.StateQueued || got.State == store.StateRunning || got.State == store.StateSucceeded {
		t.Fatalf("run went on with the new isolation: %s", got.State)
	}
	if got.State != store.StateStale {
		t.Errorf("run state %s, want stale", got.State)
	}
	if ap, _ := en.st.ApprovalByRun(t.Context(), r.ID); ap.State != store.StateStale {
		t.Errorf("approval state %s, want stale", ap.State)
	}
	en.e.Wait()
	if calls := en.fake.Calls(); len(calls) != 0 {
		t.Fatalf("script ran: %v", calls)
	}
}

// N1: a restart with a changed sandbox configuration closes open approvals
// as stale; without a change they stay open.
func TestRestartClosesApprovalsWithChangedIsolation(t *testing.T) {
	for _, change := range []bool{false, true} {
		en, iso := newIsoEnv(t)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
		r := en.request("act", nil)
		en.e.Shutdown(5 * time.Second)
		en.st.Close()
		if change {
			iso.set("profile workdir, limits: processes 7, open files unlimited, file size unlimited")
		}
		en.open()
		want := store.StatePendingApproval
		if change {
			want = store.StateStale
		}
		if got, _ := en.st.GetRun(t.Context(), r.ID); got.State != want {
			t.Errorf("changed=%v: run %s, want %s", change, got.State, want)
		}
	}
}

// A manual dry run on an open approval must not run with an isolation
// other than the one stored when the run was requested.
func TestIsolationChangeBlocksManualDryRun(t *testing.T) {
	for _, change := range []bool{false, true} {
		en, iso := newIsoEnv(t)
		en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
		r := en.request("act", nil)
		if change {
			iso.set("profile workdir, write paths /srv/wp")
		}
		err := en.e.StartDryRun(t.Context(), r.ID, approver)
		en.e.Wait()
		got, _ := en.st.GetRun(t.Context(), r.ID)
		if change {
			if err == nil {
				t.Error("manual dry run started although the isolation changed")
			}
			if got.State != store.StateStale {
				t.Errorf("run %s, want stale", got.State)
			}
			if calls := en.fake.Calls(); len(calls) != 0 {
				t.Errorf("dry run ran the script: %v", calls)
			}
		} else if err != nil || got.State == store.StateStale {
			t.Errorf("unchanged isolation: dry run refused: %v (%s)", err, got.State)
		}
	}
}

// F1: if closing the approval as stale fails, approve and manual dry run
// must still be refused (fail closed), not continue with the new isolation.
func TestStaleCheckFailsClosedOnStoreError(t *testing.T) {
	for _, action := range []string{"approve", "dry run"} {
		t.Run(action, func(t *testing.T) {
			en, iso := newIsoEnv(t)
			en.addAction(action2("act"))
			r := en.request("act", nil)
			db, err := sql.Open("sqlite", filepath.Join(en.dbDir, "approk.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TRIGGER fail_stale BEFORE UPDATE OF state ON approvals WHEN NEW.state = 'stale' BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
				t.Fatal(err)
			}
			iso.set("profile workdir, write paths /srv/wp")
			if action == "approve" {
				err = en.approve(r.ID, ApprovalInput{})
			} else {
				err = en.e.StartDryRun(t.Context(), r.ID, approver)
			}
			if err == nil {
				t.Errorf("%s accepted although the isolation changed and the stale update failed", action)
			}
			en.e.Wait()
			if calls := en.fake.Calls(); len(calls) != 0 {
				t.Errorf("script ran: %v", calls)
			}
			if got, _ := en.st.GetRun(t.Context(), r.ID); got.State == store.StateQueued || got.State == store.StateRunning || got.State == store.StateSucceeded {
				t.Errorf("run went on: %s", got.State)
			}
		})
	}
}

func action2(id string) action.Action {
	return action.Action{ID: id, Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}}
}

// H1: when the executor reports that the sandbox supervisor was lost, the
// part message says so instead of the meaningless "code exited with -1".
func TestSupervisorLostPartMessage(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "lost", Title: "t", Parts: []action.Part{part("a", action.Safe, "supervisorlost")}})
	r := en.request("lost", nil)
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	r = en.wait(r.ID)
	const want = "the sandbox supervisor ended unexpectedly; the run is not trusted and was stopped"
	if got := r.Parts[0].Message; got != want {
		t.Errorf("part message %q, want %q", got, want)
	}
	if r.State == store.StateSucceeded {
		t.Errorf("run succeeded although the supervisor was lost")
	}
}

// Review stage 2, B3: when the isolation changed but the approval cannot be
// loaded, users see a fixed text; the store error only goes to the log.
func TestUnreadableApprovalIsNotShownToUsers(t *testing.T) {
	en, iso := newIsoEnv(t)
	var logs strings.Builder
	en.e.log = slog.New(slog.NewTextHandler(&logs, nil))
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	r := en.request("act", nil)
	db, err := sql.Open("sqlite", filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM approvals WHERE run_id = ?`, r.ID); err != nil {
		t.Fatal(err)
	}
	iso.set("profile none")

	err = en.e.StartDryRun(t.Context(), r.ID, approver)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("dry run: %v", err)
	}
	if strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "check the server log") {
		t.Fatalf("the user sees %q", err)
	}
	if !strings.Contains(logs.String(), "approval not loaded") || !strings.Contains(logs.String(), "not found") {
		t.Fatalf("the cause is not logged:\n%s", logs.String())
	}
}
