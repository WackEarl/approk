package engine

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// titleBurst is the number of requests that arrive at the same moment.
const titleBurst = 20

func adhocSub(title, code string) *action.Submission {
	return &action.Submission{Title: title, Reason: "r", Parts: []action.Part{part("a", action.Safe, code)}}
}

// titleRefusals returns the details of the audit entries "duplicate_title_refused".
func (en *env) titleRefusals() []string {
	en.t.Helper()
	entries, err := en.st.SearchAudit(en.t.Context(), store.AuditFilter{Event: "duplicate_title_refused", Limit: 100})
	if err != nil {
		en.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Details)
	}
	return out
}

func (en *env) adhocRuns() int {
	en.t.Helper()
	runs, err := en.st.ListRuns(en.t.Context(), store.RunFilter{Limit: 1000})
	if err != nil {
		en.t.Fatal(err)
	}
	return len(runs)
}

func TestAdhocSameTitleRefused(t *testing.T) {
	t.Run("second request with the same title", func(t *testing.T) {
		en := newEnv(t, nil)
		first, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub("Restart agent", "echo one"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = en.e.SubmitAdhoc(t.Context(), bot, adhocSub("Restart agent", "echo two"))
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("second request: %v, want ErrConflict", err)
		}
		for _, want := range []string{first.Run.ID, `"Restart agent"`, "pending_approval", "approk_cancel_run", "already has the title"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("message %q lacks %q", err, want)
			}
		}
		if n := en.adhocRuns(); n != 1 {
			t.Fatalf("%d runs, want 1", n)
		}
		if n := archiveDirs(t, en.cfg.Paths.Archive); n != 1 {
			t.Fatalf("%d archive directories, want 1", n)
		}
		details := en.titleRefusals()
		if len(details) != 1 || !strings.Contains(details[0], first.Run.ID) || !strings.Contains(details[0], "Restart agent") {
			t.Fatalf("audit entries duplicate_title_refused: %q", details)
		}
	})

	t.Run("the same request again is deduplicated", func(t *testing.T) {
		en := newEnv(t, nil)
		first, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub("T", "echo one"))
		if err != nil {
			t.Fatal(err)
		}
		again, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub("T", "echo one"))
		if err != nil || !again.Deduped || again.Run.ID != first.Run.ID {
			t.Fatalf("same request: %+v, %v; want the first run, deduplicated", again, err)
		}
		if n := len(en.titleRefusals()); n != 0 {
			t.Fatalf("%d audit entries duplicate_title_refused, want none", n)
		}
	})

	t.Run("a title of 300 characters is cut in the message", func(t *testing.T) {
		en := newEnv(t, nil)
		long := strings.Repeat("ä", 300)
		if _, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub(long, "echo one")); err != nil {
			t.Fatal(err)
		}
		_, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub(long, "echo two"))
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("%v, want ErrConflict", err)
		}
		if !strings.Contains(err.Error(), strings.Repeat("ä", 128)+"…") || strings.Contains(err.Error(), strings.Repeat("ä", 129)) {
			t.Errorf("the title is not cut at 128 characters: %q", err)
		}
		if d := en.titleRefusals(); len(d) != 1 || strings.Contains(d[0], strings.Repeat("ä", 129)) {
			t.Errorf("audit details: %q", d)
		}
	})

	t.Run("a user with the same title", func(t *testing.T) {
		en := newEnv(t, nil)
		if _, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub("T", "echo one")); err != nil {
			t.Fatal(err)
		}
		user := Requester{UserID: "u1", Actor: "user:u1"}
		for _, code := range []string{"echo two", "echo three"} {
			if _, err := en.e.SubmitAdhoc(t.Context(), user, adhocSub("T", code)); err != nil {
				t.Fatalf("user request: %v, want the run recorded", err)
			}
		}
		if n := en.adhocRuns(); n != 3 {
			t.Fatalf("%d runs, want 3", n)
		}
	})

	t.Run("another client with the same title", func(t *testing.T) {
		en := newEnv(t, nil)
		if _, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub("T", "echo one")); err != nil {
			t.Fatal(err)
		}
		other := Requester{ClientID: "c2", Actor: "client:other"}
		if _, err := en.e.SubmitAdhoc(t.Context(), other, adhocSub("T", "echo two")); err != nil {
			t.Fatalf("other client: %v", err)
		}
	})

	t.Run("after the first run is settled", func(t *testing.T) {
		en := newEnv(t, nil)
		first, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub("T", "echo one"))
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := en.st.SetRunState(t.Context(), first.Run.ID, []string{store.StatePendingApproval}, store.StateCancelled, ""); err != nil || !ok {
			t.Fatalf("cancel: %v %v", ok, err)
		}
		if _, err := en.e.SubmitAdhoc(t.Context(), bot, adhocSub("T", "echo two")); err != nil {
			t.Fatalf("after the first run is cancelled: %v", err)
		}
	})
}

func TestConcurrentAdhocSameTitle(t *testing.T) {
	const same = "Restart agent"
	code := func(i int) string { return "echo " + strconv.Itoa(i) }

	t.Run("one title", func(t *testing.T) {
		for round := range 5 {
			t.Run(strconv.Itoa(round), func(t *testing.T) {
				en := newEnv(t, nil)
				out, errs := en.fireAdhoc(titleBurst, func(int) string { return same }, code)
				created, deduped := outcome(t, out, errs, ErrConflict)
				if created != 1 || deduped != 0 {
					t.Fatalf("%d requests created a run (%d deduplicated), want exactly 1", created, deduped)
				}
				var id string
				for i := range out {
					if errs[i] == nil {
						id = out[i].Run.ID
					}
				}
				for i, err := range errs {
					if err != nil && !strings.Contains(err.Error(), id) {
						t.Errorf("request %d: %q does not name the run %s", i, err, id)
					}
				}
				if n := en.adhocRuns(); n != 1 {
					t.Fatalf("%d runs in the database, want 1", n)
				}
				if n := archiveDirs(t, en.cfg.Paths.Archive); n != 1 {
					t.Fatalf("%d archive directories, want 1", n)
				}
				if n := len(en.titleRefusals()); n != titleBurst-1 {
					t.Fatalf("%d audit entries duplicate_title_refused, want %d", n, titleBurst-1)
				}
			})
		}
	})

	t.Run("four titles", func(t *testing.T) {
		for round := range 5 {
			t.Run(strconv.Itoa(round), func(t *testing.T) {
				en := newEnv(t, nil)
				out, errs := en.fireAdhoc(titleBurst, func(i int) string { return "title " + strconv.Itoa(i%4) }, code)
				if created, _ := outcome(t, out, errs, ErrConflict); created != 4 {
					t.Fatalf("%d requests created a run, want exactly 4", created)
				}
				if n := en.adhocRuns(); n != 4 {
					t.Fatalf("%d runs in the database, want 4", n)
				}
				if n := archiveDirs(t, en.cfg.Paths.Archive); n != 4 {
					t.Fatalf("%d archive directories, want 4", n)
				}
			})
		}
	})

	// The title rule and the limit of open approvals do not get in each
	// other's way: 10 titles of 3 requests each against a limit of 3.
	t.Run("with the limit of open approvals", func(t *testing.T) {
		const limit = 3
		for round := range 5 {
			t.Run(strconv.Itoa(round), func(t *testing.T) {
				en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = limit })
				_, errs := en.fireAdhoc(30, func(i int) string { return "title " + strconv.Itoa(i%10) }, code)
				created := 0
				for i := range errs {
					switch {
					case errs[i] == nil:
						created++
					case !errors.Is(errs[i], ErrConflict) && !errors.Is(errs[i], ErrRateLimited):
						t.Errorf("request %d: %v, want a conflict or the limit", i, errs[i])
					}
				}
				if created != limit {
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
