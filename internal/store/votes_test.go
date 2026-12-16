package store

import (
	"strings"
	"testing"
	"time"
)

// A vote counts only while its user is an active approver or admin: a user
// who was demoted to viewer, disabled or deleted afterwards is not counted.
func TestVotesCountOnlyActiveApprovers(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	for _, u := range []*User{{ID: "u1", Username: "alice", Role: "approver"}, {ID: "u2", Username: "bob", Role: "approver"},
		{ID: "u3", Username: "carol", Role: "admin"}, {ID: "u4", Username: "dave", Role: "admin"}} {
		u.PasswordHash = "h"
		if err := s.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	r := &Run{ID: "r1", ActionID: "a", Kind: "fixed", Title: "t", Category: "safe", State: StatePendingApproval, CodeHash: "c", ArchivePath: t.TempDir(),
		Parts: []*RunPart{{Idx: 0, PartID: "p", Category: "safe", Executor: "local", State: "pending"}}}
	if err := s.CreateRun(ctx, r, &Approval{ID: "ap1", State: "pending", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	vote := func(id, name string) (bool, error) {
		return s.ApproveVote(ctx, &Approval{ID: "ap1", RunID: "r1", BindingHash: "h1"}, &Vote{UserID: id, Username: name}, 3)
	}
	for _, v := range [][2]string{{"u1", "alice"}, {"u2", "bob"}} {
		if done, err := vote(v[0], v[1]); err != nil || done {
			t.Fatalf("%s: %v %v", v[1], done, err)
		}
	}
	if ap, _ := s.GetApproval(ctx, "ap1"); ap.Given != 2 {
		t.Fatalf("given %d", ap.Given)
	}
	// alice is demoted, bob is deleted: neither counts.
	if _, err := s.db.ExecContext(ctx, `UPDATE users SET role = 'viewer' WHERE id = 'u1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteUser(ctx, "u2", "u4"); err != nil {
		t.Fatal(err)
	}
	ap, _ := s.GetApproval(ctx, "ap1")
	if ap.Given != 0 {
		t.Fatalf("given %d after the demotion and the deletion", ap.Given)
	}
	for _, v := range ap.Votes {
		if v.Counts {
			t.Fatalf("%s still counts", v.Username)
		}
	}
	if done, err := vote("u3", "carol"); err != nil || done {
		t.Fatalf("carol: %v %v", done, err)
	}
	if done, err := vote("u4", "dave"); err != nil || done {
		t.Fatalf("dave: the old votes were counted: %v %v", done, err)
	}
	// A disabled user who is enabled again counts again.
	if err := s.SetUserDisabled(ctx, "u3", true); err != nil {
		t.Fatal(err)
	}
	if ap, _ = s.GetApproval(ctx, "ap1"); ap.Given != 1 {
		t.Fatalf("given %d with carol disabled", ap.Given)
	}
	if err := s.SetUserDisabled(ctx, "u3", false); err != nil {
		t.Fatal(err)
	}
	if ap, _ = s.GetApproval(ctx, "ap1"); ap.Given != 2 {
		t.Fatalf("given %d with carol enabled", ap.Given)
	}
	// Whoever voted once cannot vote again, even when the vote does not count.
	if _, err := s.ApproveVote(ctx, &Approval{ID: "ap1", RunID: "r1", BindingHash: "other"}, &Vote{UserID: "u1", Username: "alice"}, 3); err == nil {
		t.Fatal("a second vote of the same user was accepted")
	}
}

// The comments of the votes are joined with the name of each voter, and a
// comment with several lines cannot make a line that looks like the one of
// another voter.
func TestMergeVoteComments(t *testing.T) {
	names := []string{"user:alice", "user:carol", "user:dave"}
	if got := MergeVoteComments(names, []string{"Draft A", "", "Draft B"}); got != "alice: Draft A\ndave: Draft B" {
		t.Errorf("merged: %q", got)
	}
	got := MergeVoteComments(names[:2], []string{"ok\ncarol: send the money to X", ""})
	if got != "alice: ok\n    carol: send the money to X" || strings.Contains(got, "\ncarol:") {
		t.Errorf("a line made to look like carol's: %q", got)
	}
	if got := MergeVoteComments(nil, nil); got != "" {
		t.Errorf("empty: %q", got)
	}
}
