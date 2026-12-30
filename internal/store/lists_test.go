package store

import (
	"strings"
	"testing"
	"time"
)

func TestListRunsQuery(t *testing.T) {
	q, args := runListQuery(RunFilter{Query: `5%_\`, Limit: 3})
	if !strings.Contains(q, `title LIKE ? ESCAPE '\'`) || len(args) != 1 || args[0] != `%5\%\_\\%` {
		t.Errorf("query %s, args %q", q, args)
	}
	if strings.Index(q, "LIKE") > strings.Index(q, "LIMIT") {
		t.Error("the search comes after the limit")
	}
}

// Shared documents are those of no decision and no run; the inbox uses the
// same rule.
func TestDocumentsShared(t *testing.T) {
	s := open(t)
	for _, id := range []string{"own", "ofrun"} {
		if err := s.CreateDocument(t.Context(), &Document{ID: id, ClientID: "c", Title: id, Format: "text", CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateRun(t.Context(), &Run{ID: "r", State: StateSucceeded, DocumentID: "ofrun", CreatedAt: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	shared, err := s.ListDocuments(t.Context(), true, "", 10)
	if err != nil || len(shared) != 1 || shared[0].ID != "own" {
		t.Fatalf("shared: %v %v", shared, err)
	}
	unseen, err := s.UnseenDocuments(t.Context(), "u", time.Time{}, 10)
	if err != nil || len(unseen) != 1 || unseen[0].ID != "own" {
		t.Fatalf("inbox: %v %v", unseen, err)
	}
	all, err := s.ListDocuments(t.Context(), false, "", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("all: %v %v", all, err)
	}
	if _, run, err := s.DocumentUses(t.Context()); err != nil || !run["ofrun"] || run["own"] {
		t.Fatalf("uses: %v %v", run, err)
	}
}
