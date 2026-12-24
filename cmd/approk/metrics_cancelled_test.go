package main

import (
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// #532: a run that is withdrawn while it waits for approval counts as
// outcome="cancelled" in the decided counter, and not as "denied", which is
// the decision of an approver.
func TestMetricsCountACancelledApprovalAsCancelled(t *testing.T) {
	st := openTestStore(t)
	m := newApprokMetrics("test", st)
	r := &store.Run{ID: "r1", ActionID: "act", Kind: "fixed", Title: "T", Category: "safe", Params: map[string]string{},
		State: store.StatePendingApproval, CodeHash: "x", ArchivePath: t.TempDir(),
		Parts: []*store.RunPart{{Idx: 0, PartID: "p", Category: "safe", Executor: "local", State: "pending"}}}
	ap := &store.Approval{ID: "ap-r1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.CreateRun(t.Context(), r, ap); err != nil {
		t.Fatal(err)
	}
	if err := st.CloseApproval(t.Context(), "ap-r1", store.ApprovalCancelled, "client:bot", "cancelled by client:bot", store.StateCancelled, "cancelled by client:bot"); err != nil {
		t.Fatal(err)
	}
	m.runFinished("r1")

	var b strings.Builder
	m.reg.WriteTo(&b)
	got := b.String()
	if !strings.Contains(got, `approk_approval_requests_decided_total{outcome="cancelled"} 1`+"\n") {
		t.Errorf("want outcome=\"cancelled\" 1:\n%s", got)
	}
	if strings.Contains(got, `outcome="denied"`) {
		t.Errorf("a withdrawn approval was counted as denied:\n%s", got)
	}
	if !strings.Contains(got, `approk_runs_finished_total{state="cancelled"} 1`+"\n") {
		t.Errorf("want the cancelled run counted as finished:\n%s", got)
	}
}
