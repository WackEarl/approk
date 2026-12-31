package server

import (
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// addRuns stores n runs of the action auto in a state, without executing
// them. The IDs sort by the order of creation.
func addRuns(t *testing.T, en *env, prefix, state string, n int) []string {
	t.Helper()
	var ids []string
	for i := range n {
		r := &store.Run{ID: fmt.Sprintf("%s-%03d", prefix, i), ActionID: "auto", Kind: "fixed", ActionVersion: "v", Title: "Auto check", Category: "safe",
			ClientID: "c1", Params: map[string]string{}, ParamsHash: "ph", State: state, CodeHash: "ch", ArchivePath: t.TempDir(),
			Parts: []*store.RunPart{{Idx: 0, PartID: "check", Category: "safe", Executor: "local", State: "pending"}}}
		if err := en.st.CreateRun(t.Context(), r, nil); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
		time.Sleep(2 * time.Millisecond) // created_at orders the list
	}
	return ids
}

type revokeAnswer struct {
	OpenRuns []openRun `json:"open_runs"`
	More     bool      `json:"open_runs_more"`
	Unknown  bool      `json:"open_runs_unknown"`
	Summary  any       `json:"summary"`
}

// A revocation does not stop a run that is queued or restarting; a run that
// has finished is none of its business.
func TestStandingRevocationNamesRestartingRuns(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	alice := en.session("alice")
	q := addRuns(t, en, "queued", store.StateQueued, 1)
	rs := addRuns(t, en, "restart", store.StateRestarting, 1)
	addRuns(t, en, "done", store.StateSucceeded, 1)
	var out revokeAnswer
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, &out); st != 200 {
		t.Fatalf("revoke: %d", st)
	}
	if len(out.OpenRuns) != 2 || out.More || out.Unknown {
		t.Fatalf("open runs: %+v", out)
	}
	got := map[string]string{}
	for _, r := range out.OpenRuns {
		got[r.ID] = r.State
	}
	if got[q[0]] != store.StateQueued || got[rs[0]] != store.StateRestarting {
		t.Fatalf("open runs: %v", got)
	}
	_, page := alice.page("/actions/auto")
	if !strings.Contains(page, `action="/runs/`+rs[0]+`/cancel"`) {
		t.Errorf("the action page does not offer to cancel the restarting run:\n%s", page)
	}
}

// At most engine.OpenRunsLimit runs are named; the answer and the page say
// that there are more.
func TestStandingRevocationOpenRunsLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		n    int
		more bool
	}{{"exactly the limit", engine.OpenRunsLimit, false}, {"one more", engine.OpenRunsLimit + 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
			alice := en.session("alice")
			addRuns(t, en, "queued", store.StateQueued, tc.n)
			var out revokeAnswer
			if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, &out); st != 200 {
				t.Fatalf("revoke: %d", st)
			}
			if len(out.OpenRuns) != engine.OpenRunsLimit || out.More != tc.more || out.Unknown {
				t.Fatalf("%d runs, more %v, unknown %v", len(out.OpenRuns), out.More, out.Unknown)
			}
			_, page := alice.page("/actions/auto")
			if n := strings.Count(page, `/cancel"`); n != engine.OpenRunsLimit {
				t.Errorf("the page offers %d cancel forms", n)
			}
			if has := strings.Contains(page, "There are more than 50 of them"); has != tc.more {
				t.Errorf("the page says that there are more: %v, want %v", has, tc.more)
			}
		})
	}
}

// The revocation form names the open runs in its message.
func TestStandingRevocationFormMessage(t *testing.T) {
	t.Parallel()
	en := newEnv(t, windowAction(time.Now().Add(time.Hour)))
	alice := en.session("alice")
	addRuns(t, en, "restart", store.StateRestarting, 2)
	st, loc, _ := alice.form("/actions/auto/standing", url.Values{"op": {"revoke"}})
	if msg, _ := url.QueryUnescape(loc); st != 303 || !strings.Contains(msg, "2 run(s) of this action are queued or restarting") {
		t.Fatalf("%d %q", st, loc)
	}
}

// When the open runs cannot be listed the revocation still holds and the
// answer says that the list is unknown instead of an empty one.
func TestStandingRevocationOpenRunsUnknown(t *testing.T) {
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
	var out revokeAnswer
	if st := alice.do("POST", "/api/v1/actions/auto/standing/revoke", nil, &out); st != 200 {
		t.Fatalf("revoke: %d", st)
	}
	if !out.Unknown || !out.More || len(out.OpenRuns) != 0 {
		t.Fatalf("answer: %+v", out)
	}
	var one struct {
		Summary actionSummary `json:"summary"`
	}
	if st := alice.do("GET", "/api/v1/actions/auto", nil, &one); st != 200 || one.Summary.Standing != "revoked" {
		t.Fatalf("the revocation did not hold: %d %+v", st, one.Summary)
	}
	if _, page := alice.page("/actions/auto"); !strings.Contains(page, "could not be read") {
		t.Errorf("the action page does not say that the list is unknown:\n%s", page)
	}
}
