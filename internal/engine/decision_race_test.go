package engine

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
)

// A-C3: concurrent decisions on one approval. Exactly one decision wins, and
// the run ends in the state of the winner: it never starts after a deny or a
// cancel.
func TestConcurrentDecisionsOnOneApproval(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	for i := range 40 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			r := en.request("act", nil)
			ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
			if err != nil {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			var mu sync.Mutex
			won := map[string]bool{}
			decide := func(name string, f func() error) {
				wg.Go(func() {
					if err := f(); err == nil {
						mu.Lock()
						won[name] = true
						mu.Unlock()
					}
				})
			}
			decide("approve", func() error { return en.e.Approve(context.Background(), ap.ID, approver, ApprovalInput{}) })
			decide("approve2", func() error { return en.e.Approve(context.Background(), ap.ID, approver, ApprovalInput{}) })
			decide("deny", func() error { return en.e.Deny(context.Background(), ap.ID, approver, "no") })
			decide("cancel", func() error { return en.e.Cancel(context.Background(), r.ID, "client:bot") })
			wg.Wait()

			approvals := 0
			if won["approve"] {
				approvals++
			}
			if won["approve2"] {
				approvals++
			}
			// Cancel is not only a decision on the approval: after an approval
			// it stops the run that was started. So an approval and a cancel
			// can both succeed, but a deny never goes together with another
			// decision, and two approvals never both succeed.
			if approvals > 1 {
				t.Fatalf("round %d: both approvals succeeded (%v)", i, won)
			}
			if won["deny"] && (approvals == 1 || won["cancel"]) {
				t.Fatalf("round %d: deny succeeded together with another decision (%v)", i, won)
			}
			if approvals == 0 && !won["deny"] && !won["cancel"] {
				t.Fatalf("round %d: no decision succeeded (%v)", i, won)
			}
			final := en.wait(r.ID)
			switch {
			case won["deny"]:
				if final.State != store.StateDenied {
					t.Errorf("round %d: deny won but run is %s", i, final.State)
				}
			case approvals == 0 && won["cancel"]:
				if final.State != store.StateCancelled {
					t.Errorf("round %d: cancel of the pending run won but run is %s", i, final.State)
				}
			case approvals == 1 && !won["cancel"]:
				if final.State != store.StateSucceeded {
					t.Errorf("round %d: approve won but run is %s", i, final.State)
				}
			case approvals == 1 && won["cancel"]:
				// Approved, then cancelled while queued or running.
				if final.State != store.StateCancelled && final.State != store.StateSucceeded && final.State != store.StateReverted {
					t.Errorf("round %d: approve and cancel succeeded, run is %s", i, final.State)
				}
			}
		})
	}
}

// An approval whose deadline has passed is never approved, even before the
// expiry job has closed it, and not when approve and expiry run together.
func TestApproveNeverWinsAgainstAnExpiredApproval(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "echo hi")}})
	for i := range 30 {
		en.cfg.Approvals.TTL = action.Duration(30 * time.Millisecond)
		r := en.request("act", nil)
		ap, err := en.st.ApprovalByRun(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
		var wg sync.WaitGroup
		var approveErr error
		wg.Go(func() { approveErr = en.e.Approve(context.Background(), ap.ID, approver, ApprovalInput{}) })
		wg.Go(func() { en.e.ExpireApprovals(context.Background()) })
		wg.Wait()
		if approveErr == nil {
			t.Fatalf("round %d: an expired approval was approved", i)
		}
		final := en.wait(r.ID)
		if final.State != store.StateExpired && final.State != store.StatePendingApproval {
			t.Errorf("round %d: run is %s, want expired", i, final.State)
		}
		en.e.ExpireApprovals(context.Background())
		if final, _ := en.st.GetRun(t.Context(), r.ID); final.State != store.StateExpired {
			t.Errorf("round %d: after expiry the run is %s, want expired", i, final.State)
		}
	}
}
