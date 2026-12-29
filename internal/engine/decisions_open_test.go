package engine

import (
	"fmt"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// storeDecision records a decision with a time that AskDecision would refuse.
func (en *env) storeDecision(id, client string, ttl time.Duration) {
	en.t.Helper()
	d := &store.Decision{ID: id, ClientID: client, Question: "A or B?", Options: abOptions(), ExpiresAt: time.Now().Add(ttl)}
	if err := en.st.CreateDecision(en.t.Context(), d, 0, 0); err != nil {
		en.t.Fatal(err)
	}
}

func TestDecisionsOpenAreComplete(t *testing.T) {
	en := newEnv(t, nil)
	list := func(client, state string) []*store.Decision {
		t.Helper()
		ds, err := en.e.Decisions(t.Context(), client, state)
		if err != nil {
			t.Fatal(err)
		}
		return ds
	}
	en.storeDecision("waits", "c1", time.Hour)
	for i := range 1000 {
		en.storeDecision(fmt.Sprintf("past-%04d", i), "c2", -time.Minute)
	}
	if ds := list("", store.DecisionOpen); len(ds) != 1 || ds[0].ID != "waits" {
		t.Fatalf("%d open behind 1000 newer ones, want the one that waits", len(ds))
	}
	// Not swept yet, but it reads as expired and is listed as such.
	ds := list("", store.DecisionExpired)
	if len(ds) != 200 || ds[0].ID != "past-0999" {
		t.Errorf("%d expired, want the 200 newest", len(ds))
	}
	for _, d := range ds {
		if d.State != store.DecisionExpired {
			t.Fatalf("%s reads as %s in the list of expired ones", d.ID, d.State)
		}
	}
	if ds := list("c1", store.DecisionExpired); len(ds) != 0 {
		t.Errorf("c1 sees %d expired decisions of others", len(ds))
	}

	for i := range 200 {
		en.storeDecision(fmt.Sprintf("open-%03d", i), "c2", time.Hour)
	}
	ds = list("", store.DecisionOpen)
	if len(ds) != 200 || ds[199].ID != "waits" || ds[0].ID != "open-198" {
		t.Errorf("201 open: %d listed, first %s, last %s; want the 200 oldest, the newest first", len(ds), ds[0].ID, ds[len(ds)-1].ID)
	}
}
