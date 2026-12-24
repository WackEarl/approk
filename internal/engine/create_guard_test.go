package engine

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// The texts of the refusals of create, as clients and the audit log have
// always seen them. The limits are 1 (so one run is enough to reach them),
// the period is one hour.
const (
	textRate     = "rate limit exceeded: at most 1 runs per 1h0m0s"
	textCooldown = "rate limit exceeded: cooldown of 1h0m0s"
	textPending  = "rate limit exceeded: too many open approvals (1)"
	// The audit entry of a refused open-approvals limit has no prefix and no count.
	auditPending = "too many open approvals"
)

// guardCase is one limit of create: an action (with the engine settings that
// go with it) that a second request is refused by once the first one has
// created a run, and what that refusal looks like.
type guardCase struct {
	name   string
	tweak  func(c *config.Config)
	action action.Action
	err    string // the text of the error of the refused request
	audit  string // the details of its audit entry "rate_limited"
}

func guardCases() []guardCase {
	str := []action.Param{{Name: "n", Type: "string"}}
	hour := action.Duration(time.Hour)
	return []guardCase{
		{
			name:   "rate limit",
			action: action.Action{ID: "act", Title: "t", Params: str, RateLimit: &action.RateLimit{Max: 1, Per: hour}, Parts: []action.Part{part("a", action.Safe, "exit 0")}},
			tweak:  func(c *config.Config) { c.Limits.MaxPendingPerClient = 1000 },
			err:    textRate, audit: textRate,
		},
		{
			name:   "cooldown",
			action: action.Action{ID: "act", Title: "t", Params: str, Cooldown: hour, Parts: []action.Part{part("a", action.Safe, "exit 0")}},
			tweak:  func(c *config.Config) { c.Limits.MaxPendingPerClient = 1000 },
			err:    textCooldown, audit: textCooldown,
		},
		{
			name: "cooldown without approval",
			action: func() action.Action {
				a := standingAction(time.Time{})
				a.ID = "act"
				a.Cooldown = hour
				a.Params = []action.Param{{Name: "n", Type: "string", Pattern: "^[a-z]+$"}}
				return a
			}(),
			err: textCooldown, audit: textCooldown,
		},
		{
			name:   "open approvals",
			action: action.Action{ID: "act", Title: "t", Params: str, Parts: []action.Part{part("a", action.Safe, "exit 0")}},
			tweak:  func(c *config.Config) { c.Limits.MaxPendingPerClient = 1 },
			err:    textPending, audit: auditPending,
		},
	}
}

// rateLimited returns the details of the audit entries "rate_limited".
func (en *env) rateLimited() []string {
	en.t.Helper()
	entries, err := en.st.SearchAudit(en.t.Context(), store.AuditFilter{Event: "rate_limited", Limit: 100})
	if err != nil {
		en.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Details)
	}
	return out
}

// The wording of a refusal does not depend on whether the early check or the
// check in the transaction catches it.
func TestCreateRefusalTexts(t *testing.T) {
	for _, tc := range guardCases() {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, tc.tweak)
			en.addAction(tc.action)
			h := en.hooked(nil)
			if _, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "a"}, "", "", false); err != nil {
				t.Fatal(err)
			}
			_, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "b"}, "", "", false)
			if !errors.Is(err, ErrRateLimited) || err.Error() != tc.err {
				t.Fatalf("err %q, want %q", err, tc.err)
			}
			// The early check refuses before the calls of the code are checked.
			if n := h.checked(); n != 1 {
				t.Fatalf("%d call checks, want 1 (the refused request is refused before its check)", n)
			}
			if got := en.rateLimited(); len(got) != 1 || got[0] != tc.audit {
				t.Fatalf("audit %q, want one entry %q", got, tc.audit)
			}
		})
	}
}

// The limit for all clients together (the second limit of a rate limit or
// cooldown) has the same text and audit entry.
func TestCreateRefusalTextGlobalLimit(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
		Cooldown: action.Duration(time.Hour), Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	other := Requester{ClientID: "c2", Actor: "client:other"}
	if _, err := en.e.RequestFixed(t.Context(), other, "act", map[string]any{"n": "a"}, "", "", false); err != nil {
		t.Fatal(err)
	}
	_, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "b"}, "", "", false)
	if !errors.Is(err, ErrRateLimited) || err.Error() != textCooldown {
		t.Fatalf("err %q, want %q", err, textCooldown)
	}
	if got := en.rateLimited(); len(got) != 1 || got[0] != textCooldown {
		t.Fatalf("audit %q", got)
	}
}

// hookExec is the fake executor with a function that runs while a request
// checks the calls of its code: after its early check of the limits and
// before it records the run. A request that another request overtakes at
// that moment is the case that the check in the transaction exists for.
type hookExec struct {
	*fakeExec
	mu     sync.Mutex
	before func()
	checks int // call checks so far
}

func (h *hookExec) CheckCalls(context.Context, string, map[string]string) (string, error) {
	h.mu.Lock()
	f := h.before
	h.before = nil
	h.checks++
	h.mu.Unlock()
	if f != nil {
		f()
	}
	return "", nil
}

// hooked makes the engine of en call f (if not nil) once, during the next
// call check.
func (en *env) hooked(f func()) *hookExec {
	h := &hookExec{fakeExec: en.fake, before: f}
	en.e.execs["fake"] = h
	return h
}

// checked returns the number of call checks so far.
func (h *hookExec) checked() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.checks
}

// A request that passes the early check but is overtaken before it records
// its run is refused by the transaction, with the same answer as by the early
// check, and leaves nothing behind: no run of its own, no archive directory,
// and the audit entry only when a limit refused it. This is deterministic:
// the competing request runs inside the call check, between the two checks.
func TestOvertakenRequestIsRefusedInTransaction(t *testing.T) {
	for _, tc := range guardCases() {
		t.Run(tc.name, func(t *testing.T) {
			en := newEnv(t, tc.tweak)
			en.addAction(tc.action)
			var inner error
			en.hooked(func() {
				_, inner = en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "inner"}, "", "", false)
			})
			out, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "outer"}, "", "", false)
			if inner != nil {
				t.Fatalf("the competing request: %v", inner)
			}
			if !errors.Is(err, ErrRateLimited) || err.Error() != tc.err {
				t.Fatalf("err %q (answer %v), want %q", err, out, tc.err)
			}
			if got := en.rateLimited(); len(got) != 1 || got[0] != tc.audit {
				t.Fatalf("audit %q, want one entry %q", got, tc.audit)
			}
			if n := en.countRuns("act"); n != 1 {
				t.Fatalf("%d runs, want 1 (the competing one)", n)
			}
			if n := archiveDirs(t, en.cfg.Paths.Archive); n != 1 {
				t.Fatalf("%d archive directories, want 1: the refused request left its archive behind", n)
			}
		})
	}
}

// An identical request that is overtaken gets the answer of the open run (the
// run of the competing request), not an error, and leaves no archive.
func TestOvertakenIdenticalRequestIsDeduplicated(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
		Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	same := map[string]any{"n": "same"}
	var first *Created
	en.hooked(func() {
		var err error
		if first, err = en.e.RequestFixed(t.Context(), bot, "act", same, "", "", false); err != nil {
			t.Error(err)
		}
	})
	out, err := en.e.RequestFixed(t.Context(), bot, "act", same, "", "", false)
	if err != nil || first == nil {
		t.Fatalf("err %v, competing %v", err, first)
	}
	if !out.Deduped || out.Run.ID != first.Run.ID {
		t.Fatalf("answer %+v, want the open run %s as a duplicate", out.Run, first.Run.ID)
	}
	if n := en.countRuns("act"); n != 1 {
		t.Fatalf("%d runs, want 1", n)
	}
	if n := archiveDirs(t, en.cfg.Paths.Archive); n != 1 {
		t.Fatalf("%d archive directories, want 1", n)
	}
	if got := en.rateLimited(); len(got) != 0 {
		t.Fatalf("a duplicate is not a rate limit: %q", got)
	}
}

// execOn runs a statement on a second connection to the database of en, for
// breaking a table the engine reads.
func (en *env) execOn(stmt string) {
	en.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.dbDir, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		en.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(en.t.Context(), stmt); err != nil {
		en.t.Fatal(err)
	}
}

// A query of the early check that fails is the answer of the request as it
// is: not a rate limit (no audit entry), and nothing is recorded or archived.
func TestEarlyCheckFailureRefusesRequest(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
		Cooldown: action.Duration(time.Hour), Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	h := en.hooked(nil)
	en.execOn(`ALTER TABLE runs RENAME TO runs_gone`)
	c, err := en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "a"}, "", "", false)
	if err == nil || errors.Is(err, ErrRateLimited) || !strings.Contains(err.Error(), "no such table") {
		t.Fatalf("err %v (answer %v), want the database error", err, c)
	}
	if got := en.rateLimited(); len(got) != 0 {
		t.Fatalf("audit %q: a failed check is no rate limit", got)
	}
	if n := h.checked(); n != 0 {
		t.Fatalf("%d call checks, want none: the early check fails first", n)
	}
	if n := archiveDirs(t, en.cfg.Paths.Archive); n != 0 {
		t.Fatalf("%d archive directories, want none", n)
	}
}

// When a duplicate is found but its run cannot be read, the request fails
// with that error; it is neither answered with an empty run nor does it
// create a second run.
func TestDuplicateWithUnreadableRunFails(t *testing.T) {
	en := newEnv(t, nil)
	en.addAction(action.Action{ID: "act", Title: "t", Params: []action.Param{{Name: "n", Type: "string"}},
		Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	req := func() (*Created, error) {
		return en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"n": "same"}, "", "", false)
	}
	if _, err := req(); err != nil {
		t.Fatal(err)
	}
	// GetRun reads the parts after the run; the duplicate check reads only the run.
	en.execOn(`ALTER TABLE run_parts RENAME TO run_parts_gone`)
	c, err := req()
	if err == nil || !strings.Contains(err.Error(), "no such table") {
		t.Fatalf("err %v (answer %v), want the database error", err, c)
	}
	if n := en.countRuns("act"); n != 1 {
		t.Fatalf("%d runs, want 1", n)
	}
	if n := archiveDirs(t, en.cfg.Paths.Archive); n != 1 {
		t.Fatalf("%d archive directories, want 1", n)
	}
}

// fireAdhoc submits n ad-hoc requests in parallel; title(i) and code(i) are
// the title and the code of request i.
func (en *env) fireAdhoc(n int, title, code func(i int) string) ([]*Created, []error) {
	en.t.Helper()
	out := make([]*Created, n)
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			sub := &action.Submission{Title: title(i), Reason: "r", Parts: []action.Part{part("a", action.Safe, code(i))}}
			<-start
			out[i], errs[i] = en.e.SubmitAdhoc(en.t.Context(), bot, sub)
		})
	}
	close(start)
	wg.Wait()
	return out, errs
}

// The ad-hoc path has no rate limit or cooldown, but the same dedup and limit
// of open approvals.
func TestConcurrentAdhocRequests(t *testing.T) {
	t.Run("identical requests share one run", func(t *testing.T) {
		for round := range 5 {
			t.Run(strconv.Itoa(round), func(t *testing.T) {
				en := newEnv(t, nil)
				out, errs := en.fireAdhoc(burst, func(int) string { return "x" }, func(int) string { return "echo same" })
				created, deduped := outcome(t, out, errs, nil)
				if created != 1 || deduped != burst-1 {
					t.Fatalf("%d runs created, %d deduplicated; want 1 and %d", created, deduped, burst-1)
				}
				runs, err := en.st.ListRuns(t.Context(), store.RunFilter{Limit: 100})
				if err != nil || len(runs) != 1 {
					t.Fatalf("%d runs in the database (%v), want 1", len(runs), err)
				}
				if n := archiveDirs(t, en.cfg.Paths.Archive); n != 1 {
					t.Fatalf("%d archive directories, want 1", n)
				}
			})
		}
	})
	t.Run("open approvals", func(t *testing.T) {
		const limit = 3
		for round := range 5 {
			t.Run(strconv.Itoa(round), func(t *testing.T) {
				en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = limit })
				out, errs := en.fireAdhoc(burst, func(i int) string { return "title " + strconv.Itoa(i) }, func(i int) string { return "echo " + strconv.Itoa(i) })
				if created, _ := outcome(t, out, errs, ErrRateLimited); created != limit {
					t.Fatalf("%d requests created a run, want exactly %d", created, limit)
				}
				if n, err := en.st.CountPending(t.Context(), bot.ClientID); err != nil || n != limit {
					t.Fatalf("%d open approvals (%v), want %d", n, err, limit)
				}
				if n := archiveDirs(t, en.cfg.Paths.Archive); n != limit {
					t.Fatalf("%d archive directories, want %d", n, limit)
				}
			})
		}
	})
}
