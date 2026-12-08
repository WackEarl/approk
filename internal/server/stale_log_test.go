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
	ap, err := en.st.GetApproval(apID)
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
