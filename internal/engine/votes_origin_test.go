package engine

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// With several approvals needed the person who saved a run as a template
// cannot approve its storage review. When the origin of the version cannot be
// read, the vote is refused: a failed lookup never skips the check.
func TestMinApprovalsStorageReviewRefusedWhenTheOriginIsUnreadable(t *testing.T) {
	en := newEnv(t, nil)
	r := en.approved(bot, scriptOf(1, "a"))
	v, _, err := en.e.SaveRunAsAction(t.Context(), approver, r.ID, TemplateInput{ID: "deploy-web", Title: "Deploy web"})
	if err != nil {
		t.Fatal(err)
	}
	en.cfg.Approvals.MinApprovals = 2

	// Break the lookup from a second connection to the same file.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.dbDir, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `ALTER TABLE saved_version_origins RENAME TO saved_version_origins_gone`); err != nil {
		t.Fatal(err)
	}

	if err := en.e.ApproveSubmission(t.Context(), v.ID, approver, ""); err == nil {
		t.Fatal("the author approved the template although the origin could not be read")
	}
	if err := en.e.ApproveSubmission(t.Context(), v.ID, carol, ""); err == nil {
		t.Fatal("a vote was taken although the origin could not be read")
	}
	if votes, _ := en.st.SubmissionVotes(t.Context(), v.ID); len(votes) != 0 {
		t.Fatalf("votes were stored: %+v", votes)
	}
}
