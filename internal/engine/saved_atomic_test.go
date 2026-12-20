package engine

import (
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// The limit of open approvals (limits.max_pending_per_client) counts the open
// runs and the open storage reviews of a client together. A submission checks
// it and is recorded in one step, like a run request (see
// create_atomic_test.go): parallel submissions never get past the limit
// together.

// submitted is the result of one SubmitAction.
type submitted struct {
	v     *store.SavedVersion
	dedup bool
	err   error
}

// fireSubmit submits n definitions in parallel (released by one channel). def(i)
// is the definition of request i.
func (en *env) fireSubmit(n int, who Requester, definition func(i int) []byte) []submitted {
	en.t.Helper()
	out := make([]submitted, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			out[i].v, out[i].dedup, out[i].err = en.e.SubmitAction(en.t.Context(), who, definition(i))
		})
	}
	close(start)
	wg.Wait()
	return out
}

// tally counts the submissions that were recorded and the ones that got the
// answer of an open identical submission, and reports every other failure
// that is not the wanted error.
func tally(t *testing.T, out []submitted, want error) (created, deduped int) {
	t.Helper()
	for i, o := range out {
		switch {
		case o.err == nil && o.dedup:
			deduped++
		case o.err == nil:
			created++
		case !errors.Is(o.err, want):
			t.Errorf("submission %d: %v, want %v", i, o.err, want)
		}
	}
	return created, deduped
}

// differentActions is the definition of an action of its own for every i.
func differentActions(t *testing.T) func(i int) []byte {
	t.Helper()
	return func(i int) []byte { return def(t, "saved-"+strconv.Itoa(i), "echo "+strconv.Itoa(i)) }
}

// openSaved counts the storage reviews that are open in the database.
func (en *env) openSaved(clientID string) int {
	en.t.Helper()
	n, err := en.st.CountPendingSaved(en.t.Context(), clientID)
	if err != nil {
		en.t.Fatal(err)
	}
	return n
}

func TestConcurrentSubmissionsRespectOpenLimit(t *testing.T) {
	const limit = 3
	for round := range 40 {
		t.Run(strconv.Itoa(round), func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) { c.Limits.MaxPendingPerClient = limit })
			out := en.fireSubmit(burst, bot, differentActions(t))
			if created, _ := tally(t, out, ErrRateLimited); created != limit {
				t.Fatalf("%d submissions were recorded, want exactly %d", created, limit)
			}
			if n := en.openSaved(bot.ClientID); n != limit {
				t.Fatalf("%d open storage reviews in the database, want %d", n, limit)
			}
		})
	}
}
