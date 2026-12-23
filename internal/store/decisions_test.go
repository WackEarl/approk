package store

import (
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

func newDecision(client string, ttl time.Duration) *Decision {
	return &Decision{
		ID: "d-" + client + "-" + strconv.FormatInt(time.Now().UnixNano(), 36), ClientID: client, Question: "A or B?",
		Options:      []DecisionOption{{Key: "a", Label: "A", Recommended: true}, {Key: "b", Label: "B"}},
		AllowComment: true, ExpiresAt: now().Add(ttl),
	}
}

func TestCreateDecisionRoundTrip(t *testing.T) {
	s, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := newDecision("c1", time.Hour)
	d.DocumentID, d.TicketURL, d.AllowComment = "doc1", "https://t.example/1", false
	if err := s.CreateDecision(t.Context(), d, 10); err != nil {
		t.Fatal(err)
	}
	got, err := s.DecisionByID(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != DecisionOpen || got.Question != "A or B?" || len(got.Options) != 2 || !got.Options[0].Recommended ||
		got.DocumentID != "doc1" || got.TicketURL != "https://t.example/1" || got.AllowComment || got.CreatedAt.IsZero() || !got.AnsweredAt.IsZero() {
		t.Errorf("decision = %+v", got)
	}
	if _, err := s.DecisionByID(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown decision: %v", err)
	}
}

func TestDecisionLimitRefusesTheEleventhOpen(t *testing.T) {
	s, _ := Open(t.Context(), ":memory:")
	defer s.Close()
	for i := range 10 {
		d := newDecision("c1", time.Hour)
		d.ID += strconv.Itoa(i)
		if err := s.CreateDecision(t.Context(), d, 10); err != nil {
			t.Fatalf("decision %d: %v", i, err)
		}
	}
	var le *LimitError
	if err := s.CreateDecision(t.Context(), newDecision("c1", time.Hour), 10); !errors.As(err, &le) || le.Count != 10 {
		t.Fatalf("11th decision: %v", err)
	}
	// The limit is per client.
	if err := s.CreateDecision(t.Context(), newDecision("c2", time.Hour), 10); err != nil {
		t.Fatalf("other client: %v", err)
	}
	// An answered decision no longer counts.
	ds, _ := s.Decisions(t.Context(), "c1", DecisionOpen, 200)
	if ok, err := s.AnswerDecision(t.Context(), ds[0].ID, "a", "", "alice"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.CreateDecision(t.Context(), newDecision("c1", time.Hour), 10); err != nil {
		t.Fatalf("after an answer: %v", err)
	}
}

func TestDecisionLimitIgnoresExpiredButUnswept(t *testing.T) {
	s, _ := Open(t.Context(), ":memory:")
	defer s.Close()
	old := newDecision("c1", -time.Minute) // open in state, past its time
	if err := s.CreateDecision(t.Context(), old, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDecision(t.Context(), newDecision("c1", time.Hour), 1); err != nil {
		t.Fatalf("expired decision counted: %v", err)
	}
}

func TestDecisionLimitIsAtomicWithParallelCalls(t *testing.T) {
	s, _ := Open(t.Context(), ":memory:")
	defer s.Close()
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, limited := 0, 0
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := newDecision("c1", time.Hour)
			d.ID += "-" + strconv.Itoa(i)
			err := s.CreateDecision(t.Context(), d, 10)
			var le *LimitError
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case errors.As(err, &le):
				limited++
			default:
				t.Errorf("create: %v", err)
			}
		}()
	}
	wg.Wait()
	if created != 10 || limited != 20 {
		t.Errorf("created %d, limited %d, want 10 and 20", created, limited)
	}
}

func TestAnswerDecisionOnce(t *testing.T) {
	s, _ := Open(t.Context(), ":memory:")
	defer s.Close()
	d := newDecision("c1", time.Hour)
	if err := s.CreateDecision(t.Context(), d, 10); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.AnswerDecision(t.Context(), d.ID, "b", "because", "alice"); err != nil || !ok {
		t.Fatalf("first answer: %v %v", ok, err)
	}
	if ok, err := s.AnswerDecision(t.Context(), d.ID, "a", "", "bob"); err != nil || ok {
		t.Fatalf("second answer: %v %v", ok, err)
	}
	got, _ := s.DecisionByID(t.Context(), d.ID)
	if got.State != DecisionAnswered || got.AnswerKey != "b" || got.AnswerNote != "because" || got.AnsweredBy != "alice" || got.AnsweredAt.IsZero() {
		t.Errorf("decision = %+v", got)
	}
	if ok, _ := s.AnswerDecision(t.Context(), "nope", "a", "", "alice"); ok {
		t.Error("answered an unknown decision")
	}
}

func TestAnswerDecisionRacesToOneWinner(t *testing.T) {
	s, _ := Open(t.Context(), ":memory:")
	defer s.Close()
	d := newDecision("c1", time.Hour)
	if err := s.CreateDecision(t.Context(), d, 10); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.AnswerDecision(t.Context(), d.ID, "a", "", "u"+strconv.Itoa(i))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if ok {
				wins++
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("%d winners", wins)
	}
}

func TestExpireDecisions(t *testing.T) {
	s, _ := Open(t.Context(), ":memory:")
	defer s.Close()
	late, fresh, done := newDecision("c1", -time.Minute), newDecision("c1", time.Hour), newDecision("c1", -time.Minute)
	late.ID, fresh.ID, done.ID = "late", "fresh", "done"
	for _, d := range []*Decision{late, fresh, done} {
		if err := s.CreateDecision(t.Context(), d, 0); err != nil {
			t.Fatal(err)
		}
	}
	// An answer after the time is refused, so "done" is answered through a
	// decision that is still open and then moved in time.
	if _, err := s.db.ExecContext(t.Context(), `UPDATE decisions SET state = 'answered' WHERE id = 'done'`); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.AnswerDecision(t.Context(), "late", "a", "", "alice"); ok {
		t.Fatal("answered after the expiry time")
	}
	got, err := s.ExpireDecisionsBefore(t.Context(), now())
	if err != nil || len(got) != 1 || got[0].ID != "late" || got[0].State != DecisionExpired {
		t.Fatalf("expired = %+v, %v", got, err)
	}
	if again, _ := s.ExpireDecisionsBefore(t.Context(), now()); len(again) != 0 {
		t.Errorf("expired twice: %+v", again)
	}
	if d, _ := s.DecisionByID(t.Context(), "fresh"); d.State != DecisionOpen {
		t.Errorf("fresh = %s", d.State)
	}
	if d, _ := s.DecisionByID(t.Context(), "done"); d.State != DecisionAnswered {
		t.Errorf("done = %s", d.State)
	}
}

func TestListDecisions(t *testing.T) {
	s, _ := Open(t.Context(), ":memory:")
	defer s.Close()
	for i, c := range []string{"c1", "c2", "c1"} {
		d := newDecision(c, time.Hour)
		d.ID = "d" + strconv.Itoa(i)
		if err := s.CreateDecision(t.Context(), d, 0); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	s.AnswerDecision(t.Context(), "d0", "a", "", "alice")
	ids := func(c, state string) (out []string) {
		ds, err := s.Decisions(t.Context(), c, state, 200)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range ds {
			out = append(out, d.ID)
		}
		return out
	}
	if got := ids("", ""); len(got) != 3 || got[0] != "d2" || got[2] != "d0" {
		t.Errorf("all = %v", got)
	}
	if got := ids("c1", ""); len(got) != 2 {
		t.Errorf("c1 = %v", got)
	}
	if got := ids("", DecisionOpen); len(got) != 2 {
		t.Errorf("open = %v", got)
	}
	if got := ids("c1", DecisionAnswered); len(got) != 1 || got[0] != "d0" {
		t.Errorf("c1 answered = %v", got)
	}
}
