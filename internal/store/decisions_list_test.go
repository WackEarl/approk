package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestListDecisionsFilters(t *testing.T) {
	s, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Now().Add(-time.Hour)
	add := func(n int, id, client, question, ticket string, ttl time.Duration) {
		t.Helper()
		addDecision(t, s, id, client, start.Add(time.Duration(n)*time.Second), ttl, func(d *Decision) { d.Question, d.TicketURL = question, ticket })
	}
	const t1, t2 = "https://t.example/1", "https://t.example/12"
	add(0, "percent", "c1", "Use 100% of it?", t1, 24*time.Hour)
	add(1, "plain", "c2", "Use 1000 of it?", t1, 24*time.Hour)
	add(2, "under", "c1", "Rename a_b now?", t2, 24*time.Hour)
	add(3, "letter", "c2", "Rename axb now?", "", time.Minute)
	add(4, "slash", "c1", `Move C:\tmp there?`, "", time.Minute)
	add(5, "quote", "c2", "Don't ask again?", t1, 24*time.Hour)
	add(6, "umlaut", "c1", "Caf\u00c9 open?", "", 24*time.Hour)
	if ok, err := s.AnswerDecision(t.Context(), "quote", "a", "", "alice"); err != nil || !ok {
		t.Fatal(ok, err)
	}

	for name, tc := range map[string]struct {
		f    DecisionFilter
		want []string
	}{
		"none":                  {DecisionFilter{}, []string{"umlaut", "quote", "slash", "letter", "under", "plain", "percent"}},
		"client":                {DecisionFilter{ClientID: "c2"}, []string{"quote", "letter", "plain"}},
		"open":                  {DecisionFilter{State: DecisionOpen}, []string{"umlaut", "under", "plain", "percent"}},
		"answered":              {DecisionFilter{State: DecisionAnswered}, []string{"quote"}},
		"expired":               {DecisionFilter{State: DecisionExpired}, []string{"slash", "letter"}},
		"expired of c1":         {DecisionFilter{State: DecisionExpired, ClientID: "c1"}, []string{"slash"}},
		"text, both cases":      {DecisionFilter{Query: "uSe 1"}, []string{"plain", "percent"}},
		"percent":               {DecisionFilter{Query: "100%"}, []string{"percent"}},
		"only a percent":        {DecisionFilter{Query: "%"}, []string{"percent"}},
		"underscore":            {DecisionFilter{Query: "a_b"}, []string{"under"}},
		"backslash":             {DecisionFilter{Query: `\`}, []string{"slash"}},
		"backslash and text":    {DecisionFilter{Query: `:\tmp`}, []string{"slash"}},
		"quote":                 {DecisionFilter{Query: "'"}, []string{"quote"}},
		"quote and SQL":         {DecisionFilter{Query: "' OR 1=1 --"}, nil},
		"case beyond A to Z":    {DecisionFilter{Query: "caf\u00e9"}, nil},
		"ticket":                {DecisionFilter{Tickets: []string{t1}}, []string{"quote", "plain", "percent"}},
		"one of two tickets":    {DecisionFilter{Tickets: []string{"888", t1}, ClientID: "c2"}, []string{"quote", "plain"}},
		"part of a ticket":      {DecisionFilter{Tickets: []string{"https://t.example/"}}, nil},
		"ticket, state, client": {DecisionFilter{Tickets: []string{t1}, State: DecisionOpen, ClientID: "c2"}, []string{"plain"}},
		"all together":          {DecisionFilter{Tickets: []string{t1}, State: DecisionOpen, ClientID: "c1", Query: "use", Before: &Decision{ID: "plain", CreatedAt: start.Add(time.Second)}}, []string{"percent"}},
		"before":                {DecisionFilter{Before: &Decision{ID: "under", CreatedAt: start.Add(2 * time.Second)}}, []string{"plain", "percent"}},
		"limit after filter":    {DecisionFilter{Query: "use", Limit: 1}, []string{"plain"}},
	} {
		if tc.f.Limit == 0 {
			tc.f.Limit = 200
		}
		ds, err := s.ListDecisions(t.Context(), tc.f)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := decisionIDs(ds); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// Decisions of the same moment: the ID decides, none is lost or listed twice.
func TestListDecisionsPagesAtTheSameTime(t *testing.T) {
	s, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Now()
	for i := range 120 {
		addDecision(t, s, fmt.Sprintf("d%03d", (i*7)%120), "c1", at, time.Hour, nil)
	}
	var got []string
	var last *Decision
	for range 20 {
		ds, err := s.ListDecisions(t.Context(), DecisionFilter{Before: last, Limit: 7})
		if err != nil {
			t.Fatal(err)
		}
		if len(ds) == 0 {
			break
		}
		got = append(got, decisionIDs(ds)...)
		last = ds[len(ds)-1]
	}
	if len(got) != 120 || got[0] != "d119" || got[119] != "d000" || !slices.IsSortedFunc(got, func(a, b string) int { return strings.Compare(b, a) }) {
		t.Errorf("%d decisions over all pages, want each of the 120 once, in order: %v", len(got), got)
	}
}
