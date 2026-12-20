package engine

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

var (
	carol = &store.User{ID: "u3", Username: "carol", Role: "approver"}
	dave  = &store.User{ID: "u4", Username: "dave", Role: "admin"}
)

func fourEyes(n int) func(c *config.Config) {
	return func(c *config.Config) { c.Approvals.MinApprovals = n }
}

func (en *env) addSimple() {
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}}, Parts: []action.Part{part("a", action.Reversible, "exit 0")}})
}

func (en *env) approvalOf(runID string) *store.Approval {
	en.t.Helper()
	ap, err := en.st.ApprovalByRun(en.t.Context(), runID)
	if err != nil {
		en.t.Fatal(err)
	}
	return ap
}

// eventsOf collects the engine events of a test.
func eventsOf(en *env) *[]Event {
	var mu sync.Mutex
	var got []Event
	en.e.OnEvent(func(ev Event) {
		mu.Lock()
		got = append(got, ev)
		mu.Unlock()
	})
	return &got
}

func TestMinApprovalsDefaultIsOneApproval(t *testing.T) {
	en := newEnv(t, nil)
	en.addSimple()
	if en.e.RequiredApprovals() != 1 {
		t.Fatalf("default %d", en.e.RequiredApprovals())
	}
	r := en.request("act", map[string]any{"n": "1"})
	if err := en.approve(r.ID, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
	ap := en.approvalOf(r.ID)
	if ap.State != "approved" || ap.DecidedBy != "user:alice" || ap.Given != 1 || len(ap.Votes) != 1 || ap.Votes[0].Decision != "approve" {
		t.Fatalf("%+v votes %+v", ap, ap.Votes)
	}
}

func TestMinApprovalsNeedsDifferentUsers(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	got := eventsOf(en)
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)

	if err := en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	// One approval is not a decision: nothing starts, the approval stays open.
	ap = en.approvalOf(r.ID)
	if ap.State != "pending" || ap.Given != 1 || ap.BindingHash != "" {
		t.Fatalf("after the first approval: %+v", ap)
	}
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StatePendingApproval || cur.BindingHash != "" {
		t.Fatalf("run %s binding %q", cur.State, cur.BindingHash)
	}
	// The same user again does not count; neither does a viewer.
	if err := en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "already voted") {
		t.Fatalf("second vote of the same user: %v", err)
	}
	if err := en.e.Approve(t.Context(), ap.ID, viewer, ApprovalInput{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if err := en.e.Approve(t.Context(), ap.ID, nil, ApprovalInput{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("no user (a client): %v", err)
	}
	if ap = en.approvalOf(r.ID); ap.Given != 1 || ap.State != "pending" {
		t.Fatalf("refused votes counted: %+v", ap)
	}

	if err := en.e.Approve(t.Context(), ap.ID, carol, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
	ap = en.approvalOf(r.ID)
	if ap.State != "approved" || ap.DecidedBy != "user:alice,user:carol" || ap.Given != 2 || len(ap.Votes) != 2 || ap.BindingHash == "" || ap.BindingHash != r.BindingHash {
		t.Fatalf("%+v", ap)
	}
	events := en.auditEvents(r.ID)
	for _, want := range []string{"approval_voted", "approved"} {
		if !slices.Contains(events, want) {
			t.Errorf("audit lacks %s: %v", want, events)
		}
	}
	// Notify the others after the first approval, not the voter or the
	// requester, and send approved only once.
	var voted, approved int
	for _, ev := range *got {
		switch ev.Name {
		case EventApprovalVoted:
			voted++
			if !slices.Contains(ev.Except, approver.ID) {
				t.Errorf("voter not excluded: %v", ev.Except)
			}
		case EventApproved:
			approved++
		}
	}
	if voted != 1 || approved != 1 {
		t.Fatalf("events voted %d approved %d", voted, approved)
	}
}

// The requester cannot add the second approval to their own request.
func TestMinApprovalsRequesterDoesNotCount(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	own := Requester{UserID: approver.ID, Actor: "user:alice"}
	c, err := en.e.RequestFixed(t.Context(), own, "act", map[string]any{"n": "1"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	ap := en.approvalOf(c.Run.ID)
	err = en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{})
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "other people") {
		t.Fatalf("requester approved: %v", err)
	}
	if ap = en.approvalOf(c.Run.ID); ap.Given != 0 || len(ap.Votes) != 0 {
		t.Fatalf("vote of the requester was stored: %+v", ap)
	}
	if err := en.e.Approve(t.Context(), ap.ID, carol, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if err := en.e.Approve(t.Context(), ap.ID, dave, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if r := en.wait(c.Run.ID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
}

// With one approval needed the requester may approve their own request, as
// before: only min_approvals above 1 turns the rule on.
func TestMinApprovalsOneKeepsSelfApproval(t *testing.T) {
	en := newEnv(t, nil)
	en.addSimple()
	own := Requester{UserID: approver.ID, Actor: "user:alice"}
	c, err := en.e.RequestFixed(t.Context(), own, "act", map[string]any{"n": "1"}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.Approve(t.Context(), en.approvalOf(c.Run.ID).ID, approver, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(c.Run.ID)
}

// Every approval confirms the same decision: another choice of categories
// does not complete the set, and the run only starts bound to one decision.
func TestMinApprovalsNeedTheSameDecision(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	if err := en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	err := en.e.Approve(t.Context(), ap.ID, carol, ApprovalInput{Categories: map[string]action.Category{"a": action.Safe}})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "different decision") || !strings.Contains(err.Error(), "deny the request and ask again") { // the way out is named
		t.Fatalf("another decision: %v", err)
	}
	if ap = en.approvalOf(r.ID); ap.State != "pending" || ap.Given != 1 {
		t.Fatalf("%+v", ap)
	}
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StatePendingApproval {
		t.Fatalf("run started on a mismatch: %s", cur.State)
	}
	if err := en.e.Approve(t.Context(), ap.ID, carol, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	en.wait(r.ID)
}

// A deny ends the request at once, also after one approval.
func TestMinApprovalsDenyEndsAtOnce(t *testing.T) {
	en := newEnv(t, fourEyes(3))
	en.addSimple()
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	if err := en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if err := en.e.Deny(t.Context(), ap.ID, carol, "no"); err != nil {
		t.Fatal(err)
	}
	ap = en.approvalOf(r.ID)
	if ap.State != "denied" || ap.DecidedBy != "user:carol" || len(ap.Votes) != 2 {
		t.Fatalf("%+v %+v", ap, ap.Votes)
	}
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StateDenied {
		t.Fatalf("run %s", cur.State)
	}
	if err := en.e.Approve(t.Context(), ap.ID, dave, ApprovalInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("approve after deny: %v", err)
	}
}

// The deadline belongs to the whole request: after it passed, the first
// approval does not help.
func TestMinApprovalsExpiryCoversTheRequest(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	en.cfg.Approvals.TTL = action.Duration(200 * time.Millisecond)
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	if err := en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	if err := en.e.Approve(t.Context(), ap.ID, carol, ApprovalInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second approval after the deadline: %v", err)
	}
	en.e.ExpireApprovals(t.Context())
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StateExpired {
		t.Fatalf("run %s", cur.State)
	}
}

// Two approvers at the same moment: the run starts once.
func TestMinApprovalsConcurrentVotes(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	got := eventsOf(en)
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, u := range []*store.User{approver, carol} {
		wg.Go(func() { errs[i] = en.e.Approve(t.Context(), ap.ID, u, ApprovalInput{}) })
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("%v %v", errs[0], errs[1])
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
	n := 0
	for _, ev := range *got {
		if ev.Name == EventApproved {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("approved events: %d", n)
	}
	n = 0
	for _, e := range en.auditEvents(r.ID) {
		if e == "approved" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("approved %d times in the audit log", n)
	}
}

// No request can set the number: a lowered setting counts for what is open
// (it is the configuration, not the request, that decides).
func TestMinApprovalsComesFromConfigOnly(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	if ap.Required != 0 {
		t.Fatalf("the store does not know the setting: %d", ap.Required)
	}
	if got := en.e.RequiredApprovals(); got != 2 {
		t.Fatalf("required %d", got)
	}
	en.cfg.Approvals.MinApprovals = 0 // unset in a test config: at least one
	if got := en.e.RequiredApprovals(); got != 1 {
		t.Fatalf("required %d", got)
	}
}

func TestMinApprovalsStorageReview(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	got := eventsOf(en)
	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-two", "echo v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	if cur, _ := en.st.SavedVersionByID(t.Context(), v.ID); cur.State != store.VersionPending {
		t.Fatalf("active after one approval: %s", cur.State)
	}
	if en.e.Catalog().Actions["saved-two"] != nil {
		t.Fatal("the action is usable after one approval")
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "already voted") {
		t.Fatalf("same user twice: %v", err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, carol, ""); err != nil {
		t.Fatal(err)
	}
	cur, _ := en.st.SavedVersionByID(t.Context(), v.ID)
	if cur.State != store.VersionActive || cur.DecidedBy != "user:alice,user:carol" {
		t.Fatalf("%+v", cur)
	}
	if a := en.e.Catalog().Actions["saved-two"]; a == nil {
		t.Fatal("not in the catalog")
	}
	votes, _ := en.st.SubmissionVotes(t.Context(), v.ID)
	if len(votes) != 2 {
		t.Fatalf("%+v", votes)
	}
	var voted int
	for _, ev := range *got {
		if ev.Name == EventSubmissionVoted {
			voted++
		}
	}
	if voted != 1 {
		t.Fatalf("voted events %d", voted)
	}

	// A deny ends it at once.
	v2, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-two", "echo v2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v2.ID, approver, ""); err != nil {
		t.Fatal(err)
	}
	if err := en.e.DenySubmission(t.Context(), v2.ID, carol, "no"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := en.st.SavedVersionByID(t.Context(), v2.ID); cur.State != store.VersionDenied {
		t.Fatalf("%s", cur.State)
	}
}

// The person who saves an approved ad-hoc run as a template cannot give the
// approvals of its storage review.
func TestMinApprovalsStorageReviewOfATemplate(t *testing.T) {
	en := newEnv(t, nil)
	r := en.approved(bot, scriptOf(1, "a"))
	v, _, err := en.e.SaveRunAsAction(t.Context(), approver, r.ID, TemplateInput{ID: "deploy-web", Title: "Deploy web"})
	if err != nil {
		t.Fatal(err)
	}
	en.cfg.Approvals.MinApprovals = 2
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("author approved the template: %v", err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, carol, ""); err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, dave, ""); err != nil {
		t.Fatal(err)
	}
	if cur, _ := en.st.SavedVersionByID(t.Context(), v.ID); cur.State != store.VersionActive {
		t.Fatalf("%s", cur.State)
	}
}

// Only votes of users who are still active approvers count. A vote of a user
// who was disabled stays in the history, is not counted while the request is
// open, and is not named as an approver.
func TestMinApprovalsVoteOfADisabledUserDoesNotCount(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	en.addSimple()
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	if err := en.e.Approve(t.Context(), ap.ID, approver, ApprovalInput{Comment: "alice says ok"}); err != nil {
		t.Fatal(err)
	}
	if err := en.st.SetUserDisabled(t.Context(), approver.ID, true); err != nil {
		t.Fatal(err)
	}
	// The second user alone is not two approvals any more.
	if err := en.e.Approve(t.Context(), ap.ID, carol, ApprovalInput{Comment: "carol says ok"}); err != nil {
		t.Fatal(err)
	}
	ap = en.approvalOf(r.ID)
	if ap.State != "pending" || ap.Given != 1 {
		t.Fatalf("after carol: %s given %d", ap.State, ap.Given)
	}
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StatePendingApproval {
		t.Fatalf("the run started with one active approver: %s", cur.State)
	}
	counts := map[string]bool{}
	for _, v := range ap.Votes {
		counts[v.Username] = v.Counts
	}
	if len(counts) != 2 || counts["alice"] || !counts["carol"] {
		t.Fatalf("votes %+v", counts)
	}
	// A third, active approver completes it; the disabled one is not named.
	if err := en.e.Approve(t.Context(), ap.ID, dave, ApprovalInput{Comment: "dave says ok"}); err != nil {
		t.Fatal(err)
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
	if ap = en.approvalOf(r.ID); ap.DecidedBy != "user:carol,user:dave" {
		t.Fatalf("decided_by %q", ap.DecidedBy)
	}
	// The comment the requester reads is the one of the votes that count: the
	// disabled user's comment stays with the vote only.
	if ap.Comment != "carol: carol says ok\ndave: dave says ok" {
		t.Fatalf("comment %q", ap.Comment)
	}
}

// The same for a storage review and a deleted user.
func TestMinApprovalsVoteOfADeletedUserDoesNotCountForAStorageReview(t *testing.T) {
	en := newEnv(t, fourEyes(2))
	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "saved-del", "echo v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, "alice says ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := en.st.DeleteUser(t.Context(), approver.ID, dave.ID); err != nil {
		t.Fatal(err)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, carol, "carol says ok"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := en.st.SavedVersionByID(t.Context(), v.ID); cur.State != store.VersionPending {
		t.Fatalf("active with one active approver: %s", cur.State)
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, dave, "dave says ok"); err != nil {
		t.Fatal(err)
	}
	cur, _ := en.st.SavedVersionByID(t.Context(), v.ID)
	if cur.State != store.VersionActive || cur.DecidedBy != "user:carol,user:dave" {
		t.Fatalf("%s decided by %q", cur.State, cur.DecidedBy)
	}
	if cur.Comment != "carol: carol says ok\ndave: dave says ok" {
		t.Fatalf("comment %q: the deleted user's comment is no part of it", cur.Comment)
	}
}

// Lowering the setting does not re-count by itself: an open request that has
// enough votes under the new number is approved by the next vote.
func TestMinApprovalsLoweredSettingActsAtTheNextVote(t *testing.T) {
	en := newEnv(t, fourEyes(3))
	en.addSimple()
	r := en.request("act", map[string]any{"n": "1"})
	ap := en.approvalOf(r.ID)
	for _, u := range []*store.User{approver, carol} {
		if err := en.e.Approve(t.Context(), ap.ID, u, ApprovalInput{}); err != nil {
			t.Fatal(err)
		}
	}
	en.cfg.Approvals.MinApprovals = 2
	en.e.ExpireApprovals(t.Context())
	if cur, _ := en.st.GetRun(t.Context(), r.ID); cur.State != store.StatePendingApproval {
		t.Fatalf("a lowered setting approved by itself: %s", cur.State)
	}
	if err := en.e.Approve(t.Context(), ap.ID, dave, ApprovalInput{}); err != nil {
		t.Fatal(err)
	}
	if r = en.wait(r.ID); r.State != store.StateSucceeded {
		t.Fatalf("%s %s", r.State, r.Message)
	}
}
