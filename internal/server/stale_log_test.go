package server

import (
	"bytes"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/WackEarl/approk/internal/store"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// H2: viewing an approval whose isolation changed closes it as stale. That
// is the normal outcome and must not be logged as a warning.
func TestStaleApprovalIsNotLoggedAsWarning(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	var logs syncBuffer
	en.srv.Config.Handler.(*Server).log = slog.New(slog.NewTextHandler(&logs, nil))
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	apID := approvalID(t, rr.ApprovalURL)
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE run_parts SET isolation = isolation || ', write paths /srv/wp' WHERE run_id = ?`, rr.RunID); err != nil {
		t.Fatal(err)
	}
	alice := en.session("alice")
	if st := alice.do("GET", "/api/v1/approvals/"+apID, nil, nil); st != 200 {
		t.Fatalf("approval detail: %d", st)
	}
	ap, err := en.st.GetApproval(t.Context(), apID)
	if err != nil {
		t.Fatal(err)
	}
	if ap.State != store.StateStale {
		t.Fatalf("approval state %q, want stale", ap.State)
	}
	if strings.Contains(logs.String(), "approval check failed") {
		t.Errorf("closing as stale was logged as a warning:\n%s", logs.String())
	}
}

// G1: if the isolation changed but the approval could not be closed as stale
// (store error), the approval stays pending in the database. The page must not
// offer Approve or Start dry run then (every click would answer 409); it says
// why. The API detail carries the reason as well.
func TestApprovalPageOffersNoButtonsWhenStaleCannotBeSaved(t *testing.T) {
	t.Parallel()
	en := newEnv(t, mixedAction())
	bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	bot.do("POST", "/api/v1/actions/mixed/runs", map[string]any{"reason": "x"}, &rr)
	apID := approvalID(t, rr.ApprovalURL)
	alice := webLogin(t, en, "alice")
	// Control: a normal pending approval offers both.
	_, page := alice.page("/approvals/" + apID)
	if !strings.Contains(page, `form="approve"`) || !strings.Contains(page, "/dry-run") {
		t.Fatal("setup: a pending approval must offer Approve and Start dry run")
	}

	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE run_parts SET isolation = isolation || ', write paths /srv/wp' WHERE run_id = ?`, rr.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_stale BEFORE UPDATE OF state ON approvals WHEN NEW.state = 'stale' BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}

	_, page = alice.page("/approvals/" + apID)
	if ap, _ := en.st.GetApproval(t.Context(), apID); ap.State != "pending" {
		t.Fatalf("setup: the trigger did not keep the approval pending (%s)", ap.State)
	}
	for _, bad := range []string{`form="approve"`, `/dry-run`} {
		if strings.Contains(page, bad) {
			t.Errorf("the page offers %q although every click would be refused", bad)
		}
	}
	if !strings.Contains(page, "cannot be decided") || !strings.Contains(page, "sandbox configuration changed since the request") {
		t.Errorf("the page does not say why:\n%s", page)
	}
	var d struct {
		Blocked string `json:"blocked"`
	}
	if st := alice.do("GET", "/api/v1/approvals/"+apID, nil, &d); st != 200 || !strings.Contains(d.Blocked, "sandbox configuration changed") {
		t.Errorf("API detail: %d blocked %q", st, d.Blocked)
	}
	// Deciding is still refused (fail closed).
	if st, _, _ := alice.form("/approvals/"+apID+"/approve", nil); st != 409 {
		t.Errorf("approve: %d, want 409", st)
	}
	if r, _ := en.st.GetRun(t.Context(), rr.RunID); r.State != store.StatePendingApproval {
		t.Errorf("run is %s", r.State)
	}
}
