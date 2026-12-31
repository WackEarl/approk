package server

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// The message of the revocation form for a list of open runs that is longer
// than the limit: it says so and points to the run list (the case with a few
// runs is in TestStandingRevocationFormMessage).
func TestStandingRevocationFormMessageMoreThanTheLimit(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	alice := en.session("alice")
	addRuns(t, en, "queued", store.StateQueued, engine.OpenRunsLimit+1)
	st, loc, _ := alice.form("/actions/auto/standing", url.Values{"op": {"revoke"}})
	msg, _ := url.QueryUnescape(loc)
	if st != 303 || !strings.Contains(msg, "More than 50 runs of this action are queued or restarting") || strings.Contains(msg, "run(s) of this action are queued") {
		t.Fatalf("%d %q", st, loc)
	}
}

// The message of the revocation form when the open runs cannot be listed: it
// says that the list is unknown (not "none") and the revocation holds.
func TestStandingRevocationFormMessageUnknownList(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	alice := en.session("alice")
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.cfg.Paths.Data, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), `ALTER TABLE runs RENAME TO runs_gone`); err != nil {
		t.Fatal(err)
	}
	st, loc, _ := alice.form("/actions/auto/standing", url.Values{"op": {"revoke"}})
	msg, _ := url.QueryUnescape(loc)
	if st != 303 || !strings.Contains(msg, "Standing approval revoked") || !strings.Contains(msg, "could not be listed") {
		t.Fatalf("%d %q", st, loc)
	}
}
