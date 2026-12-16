package engine

import (
	"errors"
	"strconv"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// The wording of the refusals of a submission, as clients and the audit log
// have always seen it, and whether the early check or the check in the
// transaction that records the version catches it.
const (
	textOpenLimit  = "rate limit exceeded: too many open approvals (1)"
	auditOpenLimit = "too many open approvals"
)

// beforeInsert makes the engine of en call f once, after a submission passed
// its early checks and before it records its version. A submission that
// another one overtakes at that moment is the case that the check in the
// transaction exists for. f can submit itself.
func (en *env) beforeInsert(f func()) {
	en.t.Helper()
	en.e.beforeSubmitInsert = func() {
		en.e.beforeSubmitInsert = nil
		f()
	}
}

// openLimitOne is the engine setting for the tests below: one open approval
// is the limit.
func openLimitOne(c *config.Config) { c.Limits.MaxPendingPerClient = 1 }

// Mixed: the open runs and the open storage reviews of a client share the
// limit, also when many submissions come at once.
func TestConcurrentSubmissionsCountRunsAndReviews(t *testing.T) {
	const limit = 4
	for round := range 5 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = limit })
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
			if _, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", false); err != nil {
				t.Fatal(err)
			}
			if _, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "first", "echo first")); err != nil {
				t.Fatal(err)
			}
			// One open run and one open review: two are free.
			out := en.fireSubmit(burst, bot, differentActions(t))
			if created, _ := tally(t, out, ErrRateLimited); created != limit-2 {
				t.Fatalf("%d submissions were recorded, want exactly %d", created, limit-2)
			}
			if runs, err := en.st.CountPending(t.Context(), bot.ClientID); err != nil || runs != 1 {
				t.Fatalf("%d open runs (%v), want 1", runs, err)
			}
			if n := en.openSaved(bot.ClientID); n != limit-1 {
				t.Fatalf("%d open storage reviews, want %d", n, limit-1)
			}
		})
	}
}

// The limit is per client: submissions of other clients are not held back by
// the one that reached it.
func TestOpenLimitIsPerClient(t *testing.T) {
	en := newEnv(t, openLimitOne)
	other := Requester{ClientID: "c2", Actor: "client:other"}
	for i, who := range []Requester{bot, other} {
		if _, _, err := en.e.SubmitAction(t.Context(), who, def(t, "mine-"+strconv.Itoa(i), "echo x")); err != nil {
			t.Fatalf("client %s: %v", who.ClientID, err)
		}
	}
	if _, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "mine-more", "echo x")); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second submission of one client: %v, want the limit", err)
	}
}

// Identical submissions of one action at once share one open version (the
// deduplication), and different definitions of one action at once leave
// exactly one open version and conflict with it.
func TestConcurrentSubmissionsOfOneAction(t *testing.T) {
	for round := range 5 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			t.Run("identical", func(t *testing.T) {
				en := newEnv(t, nil)
				out := en.fireSubmit(burst, bot, func(int) []byte { return def(t, "same", "echo same") })
				created, deduped := tally(t, out, ErrConflict)
				if created != 1 || deduped != burst-1 {
					t.Fatalf("%d recorded, %d deduplicated; want 1 and %d", created, deduped, burst-1)
				}
				for i, o := range out {
					if o.err == nil && o.v.ID != out[0].v.ID && out[0].err == nil {
						t.Fatalf("submission %d got version %s, submission 0 got %s", i, o.v.ID, out[0].v.ID)
					}
				}
				if n := en.openSaved(bot.ClientID); n != 1 {
					t.Fatalf("%d open storage reviews, want 1", n)
				}
			})
			t.Run("different", func(t *testing.T) {
				en := newEnv(t, nil)
				out := en.fireSubmit(burst, bot, func(i int) []byte { return def(t, "one", "echo "+strconv.Itoa(i)) })
				if created, deduped := tally(t, out, ErrConflict); created != 1 || deduped != 0 {
					t.Fatalf("%d recorded, %d deduplicated; want 1 and 0", created, deduped)
				}
				if n := en.openSaved(bot.ClientID); n != 1 {
					t.Fatalf("%d open storage reviews, want 1", n)
				}
			})
		})
	}
}

// The early check refuses a submission at the limit before anything else
// happens: the moment before the insert is never reached.
func TestSubmissionRefusalText(t *testing.T) {
	en := newEnv(t, openLimitOne)
	if _, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "first", "echo 1")); err != nil {
		t.Fatal(err)
	}
	reached := false
	en.beforeInsert(func() { reached = true })
	_, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "second", "echo 2"))
	if !errors.Is(err, ErrRateLimited) || err.Error() != textOpenLimit {
		t.Fatalf("err %q, want %q", err, textOpenLimit)
	}
	if reached {
		t.Fatal("the early check let a submission at the limit through")
	}
	if got := en.rateLimited(); len(got) != 1 || got[0] != auditOpenLimit {
		t.Fatalf("audit %q, want one entry %q", got, auditOpenLimit)
	}
}

// A submission that passes the early check but is overtaken before it records
// its version is refused by the transaction, with the same answer as by the
// early check, and leaves nothing behind. The competing submission runs at the
// moment between the two checks, so this is deterministic.
func TestOvertakenSubmissionIsRefusedInTransaction(t *testing.T) {
	en := newEnv(t, openLimitOne)
	var inner error
	en.beforeInsert(func() {
		_, _, inner = en.e.SubmitAction(t.Context(), bot, def(t, "inner", "echo inner"))
	})
	v, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "outer", "echo outer"))
	if inner != nil {
		t.Fatalf("the competing submission: %v", inner)
	}
	if !errors.Is(err, ErrRateLimited) || err.Error() != textOpenLimit {
		t.Fatalf("err %q (answer %v), want %q", err, v, textOpenLimit)
	}
	if got := en.rateLimited(); len(got) != 1 || got[0] != auditOpenLimit {
		t.Fatalf("audit %q, want one entry %q", got, auditOpenLimit)
	}
	if n := en.openSaved(bot.ClientID); n != 1 {
		t.Fatalf("%d open storage reviews, want 1 (the competing one)", n)
	}
	if vs, err := en.st.SavedVersionsOf(t.Context(), "outer"); err != nil || len(vs) != 0 {
		t.Fatalf("versions of the refused action: %v (%v)", vs, err)
	}
	if got := en.submittedAudit(); got != 1 {
		t.Fatalf("%d audit entries action_submitted, want 1", got)
	}
}

// The open runs of the client count in the transaction as well.
func TestOvertakenSubmissionCountsOpenRuns(t *testing.T) {
	en := newEnv(t, openLimitOne)
	en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Safe, "exit 0")}})
	en.beforeInsert(func() {
		if _, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "", "", false); err != nil {
			t.Error(err)
		}
	})
	_, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "outer", "echo outer"))
	if !errors.Is(err, ErrRateLimited) || err.Error() != textOpenLimit {
		t.Fatalf("err %q, want %q", err, textOpenLimit)
	}
	if n := en.openSaved(bot.ClientID); n != 0 {
		t.Fatalf("%d open storage reviews, want 0", n)
	}
}

// An identical submission that is overtaken gets the answer of the open
// version (the one of the competing submission), not an error.
func TestOvertakenIdenticalSubmissionIsDeduplicated(t *testing.T) {
	en := newEnv(t, nil)
	var first *store.SavedVersion
	en.beforeInsert(func() {
		var err error
		if first, _, err = en.e.SubmitAction(t.Context(), bot, def(t, "same", "echo same")); err != nil {
			t.Error(err)
		}
	})
	v, dedup, err := en.e.SubmitAction(t.Context(), bot, def(t, "same", "echo same"))
	if err != nil || first == nil {
		t.Fatalf("err %v, competing %v", err, first)
	}
	if !dedup || v.ID != first.ID {
		t.Fatalf("answer %+v (dedup %v), want the open version %s", v, dedup, first.ID)
	}
	if vs, _ := en.st.SavedVersionsOf(t.Context(), "same"); len(vs) != 1 {
		t.Fatalf("%d versions, want 1", len(vs))
	}
	if got := en.rateLimited(); len(got) != 0 {
		t.Fatalf("a duplicate is not a rate limit: %q", got)
	}
	if got := en.submittedAudit(); got != 1 {
		t.Fatalf("%d audit entries action_submitted, want 1", got)
	}
}

// Another definition of the action that is overtaken conflicts with the open
// version, in the words of the early check.
func TestOvertakenOtherVersionConflicts(t *testing.T) {
	en := newEnv(t, nil)
	en.beforeInsert(func() {
		if _, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "one", "echo a")); err != nil {
			t.Error(err)
		}
	})
	_, _, err := en.e.SubmitAction(t.Context(), bot, def(t, "one", "echo b"))
	const want = "conflict: version 1 of one is still waiting for review"
	if !errors.Is(err, ErrConflict) || err.Error() != want {
		t.Fatalf("err %q, want %q", err, want)
	}
	if vs, _ := en.st.SavedVersionsOf(t.Context(), "one"); len(vs) != 1 {
		t.Fatalf("%d versions, want 1", len(vs))
	}
}

// submittedAudit counts the audit entries "action_submitted".
func (en *env) submittedAudit() int {
	en.t.Helper()
	entries, err := en.st.SearchAudit(en.t.Context(), store.AuditFilter{Event: "action_submitted", Limit: 100})
	if err != nil {
		en.t.Fatal(err)
	}
	return len(entries)
}
