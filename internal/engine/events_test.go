package engine

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
)

type recorder struct {
	mu  sync.Mutex
	evs []string
}

func (r *recorder) add(ev Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := ev.RunID
	if ev.SubmissionID != "" {
		id = "s:" + ev.SubmissionID
	}
	r.evs = append(r.evs, ev.Name+"@"+id)
}

func (r *recorder) take() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := strings.Join(r.evs, ",")
	r.evs = nil
	return s
}

func TestEvents(t *testing.T) {
	en := newEnv(t, nil)
	rec := &recorder{}
	en.e.OnEvent(rec.add)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}}, Parts: []action.Part{part("a", action.Safe, "echo ok")}})

	r1 := en.request("act", map[string]any{"n": "1"})
	if err := en.approve(r1.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(r1.ID)
	if got := rec.take(); got != "approval_requested@"+r1.ID+",approved@"+r1.ID+",run_finished@"+r1.ID {
		t.Fatal(got)
	}

	r2 := en.request("act", map[string]any{"n": "2"})
	ap, _ := en.st.ApprovalByRun(t.Context(), r2.ID)
	en.e.Deny(t.Context(), ap.ID, approver, "no")
	if got := rec.take(); got != "approval_requested@"+r2.ID+",denied@"+r2.ID {
		t.Fatal(got)
	}

	en.cfg.Approvals.TTL = action.Duration(time.Millisecond)
	r3 := en.request("act", map[string]any{"n": "3"})
	time.Sleep(5 * time.Millisecond)
	en.e.ExpireApprovals(t.Context())
	if got := rec.take(); got != "approval_requested@"+r3.ID+",expired@"+r3.ID {
		t.Fatal(got)
	}
	en.cfg.Approvals.TTL = action.Duration(time.Hour)

	r4 := en.request("act", map[string]any{"n": "4"})
	en.e.Cancel(t.Context(), r4.ID, "client:bot")
	if got := rec.take(); got != "approval_requested@"+r4.ID+",run_finished@"+r4.ID {
		t.Fatal(got)
	}

	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-ev", "echo hi"))
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.take(); got != "action_submission_requested@s:"+v.ID {
		t.Fatal(got)
	}
	if _, dedup, _ := en.e.SubmitAction(t.Context(), bot, def(t, "saved-ev", "echo hi")); !dedup || rec.take() != "" {
		t.Fatal("an identical resubmission must not notify again")
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	if got := rec.take(); got != "action_submission_approved@s:"+v.ID {
		t.Fatal(got)
	}
	v2, _, _ := en.e.SubmitAction(t.Context(), bot, def(t, "saved-ev", "echo changed"))
	en.e.DenySubmission(t.Context(), v2.ID, approver, "no")
	if got := rec.take(); got != "action_submission_requested@s:"+v2.ID+",action_submission_denied@s:"+v2.ID {
		t.Fatal(got)
	}
}
