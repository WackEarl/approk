package push

import (
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// heldRun creates a run whose approval is held for its reviews
// (review.hold_until_answered).
func (en *env) heldRun(t *testing.T, id string) {
	t.Helper()
	r := &store.Run{ID: id, ActionID: "deploy-app", Kind: "fixed", Title: "T", Category: "safe", State: store.StatePendingApproval,
		CodeHash: "x", ArchivePath: t.TempDir(), Params: map[string]string{},
		Parts: []*store.RunPart{{Idx: 0, PartID: "p", Category: "safe", Executor: "local", State: "pending"}}}
	ap := &store.Approval{ID: "ap-" + id, State: "pending", ExpiresAt: time.Now().Add(time.Hour), HoldUntil: time.Now().Add(10 * time.Minute)}
	if err := en.st.CreateRun(t.Context(), r, ap); err != nil {
		t.Fatal(err)
	}
}

// Nobody is notified about an approval while it is held, whatever event comes.
func TestHeldApprovalSendsNoNotification(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/alice-phone")
	en.heldRun(t, "r1")

	en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1"})
	en.svc.Notify(engine.Event{Name: engine.EventApprovalVoted, RunID: "r1"})
	en.fake.ExpectNone(t)
}

// When the hold ends the notification comes with the result of the reviews.
func TestReleasedApprovalNotificationNamesTheReviewResult(t *testing.T) {
	for _, tc := range []struct{ result, body string }{
		{engine.HoldOK, "deploy-app\nReview ok"},
		{engine.HoldFailed, "deploy-app\nReview failed"},
		{engine.HoldTimeout, "deploy-app\nReview not answered (timeout)"},
		{"", "deploy-app"},
	} {
		name := tc.result
		if name == "" {
			name = "none" // a name with # in it makes a temp path that sqlite reads as a URI fragment
		}
		t.Run(name, func(t *testing.T) {
			en := newEnv(t)
			en.subscribe(t, "ua", "/push/alice-phone")
			en.heldRun(t, "r1")
			if ok, err := en.st.ReleaseHold(t.Context(), "ap-r1", time.Now()); err != nil || !ok {
				t.Fatalf("release: %v %v", ok, err)
			}

			en.svc.Notify(engine.Event{Name: engine.EventApprovalRequested, RunID: "r1", Review: tc.result})
			got := wait(t, en.fake)
			if got.msg.Title != "Approval needed" || got.msg.Body != tc.body || got.msg.URL != "/approvals/ap-r1" || got.msg.Tag != "approval:ap-r1" {
				t.Fatalf("payload %+v, want body %q", got.msg, tc.body)
			}
		})
	}
}

// An approval that was decided while it was held (a person opened it by its
// link) was never announced, so no message withdraws it. One that was
// announced is withdrawn as before.
func TestNoCloseMessageForAnApprovalThatWasNeverAnnounced(t *testing.T) {
	en := newEnv(t)
	en.subscribe(t, "ua", "/push/alice-phone")
	en.heldRun(t, "r1")
	if err := en.st.CloseApproval(t.Context(), "ap-r1", store.StateDenied, "user:alice", "no", store.StateDenied, "no"); err != nil {
		t.Fatal(err)
	}
	en.svc.Notify(engine.Event{Name: engine.EventDenied, RunID: "r1"})
	en.fake.ExpectNone(t)

	en.heldRun(t, "r2")
	if ok, err := en.st.ReleaseHold(t.Context(), "ap-r2", time.Now()); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if err := en.st.CloseApproval(t.Context(), "ap-r2", store.StateDenied, "user:alice", "no", store.StateDenied, "no"); err != nil {
		t.Fatal(err)
	}
	en.svc.Notify(engine.Event{Name: engine.EventDenied, RunID: "r2"})
	if got := wait(t, en.fake); !got.msg.Close || got.msg.Tag != "approval:ap-r2" {
		t.Fatalf("payload %+v, want the message that closes approval:ap-r2", got.msg)
	}
}
