package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestDecisionMultipleRoundTrip(t *testing.T) {
	s := open(t)
	d := newDecision("c1", time.Hour)
	d.Options = append(d.Options, DecisionOption{Key: "c", Label: "C, with a comma"})
	d.Multiple, d.MinChoices, d.MaxChoices = true, 2, 3
	if err := s.CreateDecision(t.Context(), d, 0, 0); err != nil {
		t.Fatal(err)
	}
	got, err := s.DecisionByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Multiple || got.MinChoices != 2 || got.MaxChoices != 3 {
		t.Errorf("decision = %+v", got)
	}
	if k, l := got.AnswerKeys(), got.AnswerLabels(); k == nil || len(k) != 0 || l == nil || len(l) != 0 {
		t.Errorf("without an answer: keys %#v, labels %#v, want empty lists", k, l)
	}
	if ok, err := s.AnswerDecision(t.Context(), d.ID, "a,c", "", "alice"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	got, _ = s.DecisionByID(t.Context(), d.ID)
	if !slices.Equal(got.AnswerKeys(), []string{"a", "c"}) || !slices.Equal(got.AnswerLabels(), []string{"A", "C, with a comma"}) {
		t.Errorf("keys %q, labels %q", got.AnswerKeys(), got.AnswerLabels())
	}
}

// Without multiple the limits are 1, whatever the caller left in them.
func TestDecisionMultipleOffStoresOne(t *testing.T) {
	s := open(t)
	d := newDecision("c1", time.Hour)
	d.MaxChoices = 5
	if err := s.CreateDecision(t.Context(), d, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := s.DecisionByID(t.Context(), d.ID); err != nil || got.Multiple || got.MinChoices != 1 || got.MaxChoices != 1 {
		t.Errorf("decision = %+v, %v", got, err)
	}
}

func TestDecisionMultipleRacesToOneWinner(t *testing.T) {
	s := open(t)
	d := newDecision("c1", time.Hour)
	d.Multiple, d.MinChoices, d.MaxChoices = true, 1, 2
	if err := s.CreateDecision(t.Context(), d, 0, 0); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var won []string
	for i := range 20 {
		key := []string{"a", "b", "a,b"}[i%3]
		wg.Go(func() {
			ok, err := s.AnswerDecision(t.Context(), d.ID, key, "", "alice")
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				won = append(won, key)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if got, _ := s.DecisionByID(t.Context(), d.ID); len(won) != 1 || got.AnswerKey != won[0] {
		t.Errorf("winners %q, stored %q", won, got.AnswerKey)
	}
}

// Decisions from before the migration take exactly one option; an open one can
// still be answered.
func TestMigration0024DecisionAnswers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 23)); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO decisions (id, client_id, question, options, allow_comment, state, answer_key, answer_comment, answered_by, answered_at, created_at, expires_at)
		VALUES (?, 'c1', 'A or B?', '[{"key":"a","label":"A"},{"key":"b","label":"B"}]', 1, ?, ?, ?, ?, ?, ?, ?)`
	at, later := ts(time.Now()), ts(time.Now().Add(time.Hour))
	for _, row := range [][]any{{"open", DecisionOpen, "", "", "", "", at, later}, {"done", DecisionAnswered, "b", "fine", "alice", at, at, later}} {
		if _, err := db.Exec(insert, row...); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"open", "done"} {
		d, err := s.DecisionByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Multiple || d.MinChoices != 1 || d.MaxChoices != 1 || !d.AllowComment || len(d.Options) != 2 {
			t.Errorf("%s: %+v", id, d)
		}
		var other int
		if err := s.db.QueryRow(`SELECT allow_other FROM decisions WHERE id = ?`, id).Scan(&other); err != nil || other != 0 {
			t.Errorf("%s: allow_other = %d, %v", id, other, err)
		}
	}
	if d, _ := s.DecisionByID(t.Context(), "done"); d.State != DecisionAnswered || !slices.Equal(d.AnswerKeys(), []string{"b"}) || d.AnswerNote != "fine" || d.AnsweredBy != "alice" {
		t.Errorf("answered: %+v", d)
	}
	if ok, err := s.AnswerDecision(t.Context(), "open", "a", "", "alice"); err != nil || !ok {
		t.Errorf("answer of the open one: %v %v", ok, err)
	}
}
