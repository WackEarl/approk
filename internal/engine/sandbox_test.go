package engine

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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
	en := newEnv(t, nil)
	iso := &isoFake{fakeExec: en.fake, iso: "profile workdir"}
	en.e.execs["fake"] = iso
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
	c, err := en.e.RequestFixed(bot, "act", nil, "because", "", true)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, _ := en.st.GetRun(c.Run.ID)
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
