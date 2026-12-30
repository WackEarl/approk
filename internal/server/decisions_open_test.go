package server

import (
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// An open decision stays visible everywhere, however many newer ones exist.
func TestDecisionsOpenAreComplete(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.client("bot", store.Permissions{AskDecision: true})
	en.client("other", store.Permissions{AskDecision: true})
	id := storeDecision(t, en, "bot", func(d *store.Decision) { d.Question = "Still waiting?" })
	for range 1000 {
		storeDecision(t, en, "other", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	}
	alice := webLogin(t, en, "alice")
	_, inbox := alice.page("/")
	contains(t, inbox, "Still waiting?", "/decisions/"+id, `Decisions <span class="count">1<`)
	_, list := alice.page("/decisions")
	contains(t, list, "Still waiting?", "/decisions/"+id, `<h2 class="day">Open</h2>`, `<span class="state expired">expired</span>`, `Decisions <span class="count">1<span class="sr-only"> open</span>`)
	lacks(t, list, "No open decisions")

	var got struct {
		Decisions []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"decisions"`
	}
	user := en.session("alice")
	if st := user.do("GET", "/api/v1/decisions?state=open", nil, &got); st != 200 || len(got.Decisions) != 1 || got.Decisions[0].ID != id {
		t.Errorf("state=open: %d, %d decisions, want the one that waits", st, len(got.Decisions))
	}
	got.Decisions = nil
	if st := user.do("GET", "/api/v1/decisions?state=expired", nil, &got); st != 200 || len(got.Decisions) != 200 {
		t.Errorf("state=expired: %d, %d decisions, want 200", st, len(got.Decisions))
	}
	for _, d := range got.Decisions {
		if d.ID == id || d.State != store.DecisionExpired {
			t.Fatalf("state=expired lists %s (%s)", d.ID, d.State)
		}
	}
}
