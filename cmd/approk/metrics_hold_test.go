package main

import (
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/engine"
)

// A held approval is counted as created when it is held, and not a second
// time when it is announced; one that was decided while held is counted too.
func TestMetricsCountAHeldApprovalOnce(t *testing.T) {
	m := newApprokMetrics("test", openTestStore(t))
	m.onEvent(engine.Event{Name: engine.EventApprovalHeld, RunID: "r1"})
	m.onEvent(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1", Review: engine.HoldOK, Released: true})
	m.onEvent(engine.Event{Name: engine.EventApprovalHeld, RunID: "r2"}) // decided while held: no announcement
	m.onEvent(engine.Event{Name: engine.EventApprovalRequested, RunID: "r3"})

	var b strings.Builder
	m.reg.WriteTo(&b)
	if got := b.String(); !strings.Contains(got, "approk_approval_requests_created_total 3\n") {
		t.Errorf("want 3 created approvals:\n%s", got)
	}
}
