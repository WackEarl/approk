package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/store"
)

// Paging lists more open decisions than one list has, each once.
func TestListDecisionsPagesOverOpenOnes(t *testing.T) {
	en := newEnv(t, nil)
	for i := range 230 {
		en.storeDecision(fmt.Sprintf("open-%03d", i), "c1", time.Hour)
		if i%10 == 0 {
			en.storeDecision(fmt.Sprintf("past-%03d", i), "c1", -time.Hour)
		}
	}
	in := DecisionSearch{State: store.DecisionOpen, Limit: 50}
	n := 229
	for page := 1; ; page++ {
		ds, more, err := en.e.ListDecisions(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			if want := fmt.Sprintf("open-%03d", n); d.ID != want || d.State != store.DecisionOpen {
				t.Fatalf("page %d: %s (%s), want %s", page, d.ID, d.State, want)
			}
			n--
		}
		if more != (page < 5) {
			t.Errorf("page %d: more = %v", page, more)
		}
		if !more || page > 5 {
			break
		}
		in.Before = ds[len(ds)-1].ID
		if page == 2 {
			// Answered between two pages: it no longer matches the state, the paging goes on.
			if ok, err := en.st.AnswerDecision(t.Context(), in.Before, "a", "", "alice"); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
	}
	if n != -1 {
		t.Errorf("the pages end before open-%03d", n)
	}
}

func TestListDecisionsMoreAtTheLimit(t *testing.T) {
	en := newEnv(t, nil)
	for i := range 201 {
		en.storeDecision(fmt.Sprintf("d%03d", i), "c1", time.Hour)
		if i != 199 && i != 200 {
			continue
		}
		for _, state := range []string{"", store.DecisionOpen} {
			ds, more, err := en.e.DecisionsMore(t.Context(), "", state)
			if err != nil || len(ds) != 200 || more != (i == 200) {
				t.Errorf("%d decisions, state %q without a page: %d, more = %v, %v", i+1, state, len(ds), more, err)
			}
			ds, more, err = en.e.ListDecisions(t.Context(), DecisionSearch{State: state, Limit: 200})
			if err != nil || len(ds) != 200 || more != (i == 200) || ds[0].ID != fmt.Sprintf("d%03d", i) {
				t.Errorf("%d decisions, state %q, limit 200: %d, more = %v, %v", i+1, state, len(ds), more, err)
			}
		}
	}
}

func TestListDecisionsRefusals(t *testing.T) {
	en := newEnv(t, nil)
	en.storeDecision("own", "c1", time.Hour)
	en.storeDecision("foreign", "c2", time.Hour)
	list := func(tweak func(*DecisionSearch)) ([]*store.Decision, error) {
		in := DecisionSearch{ClientID: "c1", Limit: 50}
		tweak(&in)
		ds, _, err := en.e.ListDecisions(t.Context(), in)
		return ds, err
	}
	for name, tweak := range map[string]func(*DecisionSearch){
		"state":     func(in *DecisionSearch) { in.State = "bogus" },
		"limit 0":   func(in *DecisionSearch) { in.Limit = 0 },
		"limit -1":  func(in *DecisionSearch) { in.Limit = -1 },
		"limit 201": func(in *DecisionSearch) { in.Limit = 201 },
		"q":         func(in *DecisionSearch) { in.Query = strings.Repeat("x", 101) },
	} {
		if _, err := list(tweak); !isValidation(err) {
			t.Errorf("%s: %v, want it refused", name, err)
		}
	}
	// 100 characters, not bytes.
	if _, err := list(func(in *DecisionSearch) { in.Query = strings.Repeat("\u20ac", 100) }); err != nil {
		t.Errorf("q with 100 characters: %v", err)
	}
	_, foreign := list(func(in *DecisionSearch) { in.Before = "foreign" })
	_, unknown := list(func(in *DecisionSearch) { in.Before = "nope" })
	if !isValidation(foreign) || !isValidation(unknown) || foreign.Error() != unknown.Error() {
		t.Errorf("before: foreign %q, unknown %q; want the same refusal", foreign, unknown)
	}
	if ds, err := list(func(in *DecisionSearch) { in.Before = "own" }); err != nil || len(ds) != 0 {
		t.Errorf("before the only own one: %d, %v", len(ds), err)
	}
}
