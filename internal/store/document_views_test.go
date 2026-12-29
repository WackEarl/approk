package store

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func docIDs(ds []*Document) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.ID)
	}
	return out
}

func newDoc(id string) *Document {
	return &Document{ID: id, ClientID: "c1", Title: id, Format: "text", Path: "/d/" + id}
}

const atOld = "2026-01-01T00:00:00.000000000Z"

// The documents of the inbox are the ones created in the window that the user
// has not opened and that are not the context of a decision or the attachment
// of a run; the newest comes first.
func TestDocumentViewsUnseen(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	step := 0
	prev := now
	t.Cleanup(func() { now = prev })
	now = func() time.Time { step++; return base.Add(time.Duration(step) * time.Minute) }

	for _, id := range []string{"d1", "d2", "d3", "ctx", "att"} {
		if err := s.CreateDocument(ctx, newDoc(id)); err != nil {
			t.Fatal(err)
		}
	}
	d := newDecision("c1", time.Hour)
	d.DocumentID = "ctx"
	if err := s.CreateDecision(ctx, d, 10, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO runs (id, action_id, kind, action_version, title, category, params, params_hash, state, code_hash, archive_path, created_at, document_id)
		VALUES ('r1', 'a', 'action', '1', 'T', 'safe', '{}', 'h', 'queued', 'h', '/a/r1', ?, 'att')`, atOld); err != nil {
		t.Fatal(err)
	}

	since := base.Add(-time.Hour)
	got, err := s.UnseenDocuments(ctx, "u1", since, 20)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"d3", "d2", "d1"}; !slices.Equal(docIDs(got), want) {
		t.Errorf("unseen = %v, want %v (newest first, without the context and the attachment)", docIDs(got), want)
	}

	if got, _ := s.UnseenDocuments(ctx, "u1", since, 2); !slices.Equal(docIDs(got), []string{"d3", "d2"}) {
		t.Errorf("limit 2 = %v, want d3, d2", docIDs(got))
	}
	// The window: a document created before since is not listed.
	if got, _ := s.UnseenDocuments(ctx, "u1", base.Add(3*time.Minute), 20); !slices.Equal(docIDs(got), []string{"d3"}) {
		t.Errorf("window from d3 = %v, want d3", docIDs(got))
	}

	// Opening one document is the state of this user only, and a second call changes nothing.
	for range 2 {
		if err := s.MarkDocumentSeen(ctx, "u1", "d2"); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.UnseenDocuments(ctx, "u1", since, 20); !slices.Equal(docIDs(got), []string{"d3", "d1"}) {
		t.Errorf("after opening d2 = %v, want d3, d1", docIDs(got))
	}
	if got, _ := s.UnseenDocuments(ctx, "u2", since, 20); len(got) != 3 {
		t.Errorf("other user sees %v, want all three", docIDs(got))
	}

	// Mark all: every unseen document of the window, not only the page shown.
	if err := s.MarkDocumentsSeen(ctx, "u1", since); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.UnseenDocuments(ctx, "u1", since, 20); len(got) != 0 {
		t.Errorf("after mark all = %v, want none", docIDs(got))
	}
	if got, _ := s.UnseenDocuments(ctx, "u2", since, 20); len(got) != 3 {
		t.Errorf("mark all of u1 changed u2: %v", docIDs(got))
	}
	// The context and the attachment are not marked (they never were unseen).
	if n := countRows(t, s, `SELECT COUNT(*) FROM document_views WHERE user_id = 'u1' AND document_id IN ('ctx', 'att')`); n != 0 {
		t.Errorf("mark all recorded %d context/attachment documents", n)
	}
}

// The record of who opened a document goes with the document and with the
// user.
func TestDocumentViewsRemoved(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, u := range []string{"alice", "bob", "root"} {
		role := "approver"
		if u == "root" {
			role = "admin"
		}
		if err := s.CreateUser(ctx, &User{ID: "u-" + u, Username: u, PasswordHash: "h", Role: role}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"d1", "d2"} {
		if err := s.CreateDocument(ctx, newDoc(id)); err != nil {
			t.Fatal(err)
		}
		for _, u := range []string{"u-alice", "u-bob"} {
			if err := s.MarkDocumentSeen(ctx, u, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.RemoveDocument(ctx, "d1"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM document_views WHERE document_id = 'd1'`); n != 0 {
		t.Errorf("RemoveDocument left %d view rows of d1", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM document_views WHERE document_id = 'd2'`); n != 2 {
		t.Errorf("RemoveDocument touched the view rows of d2: %d, want 2", n)
	}
	if _, err := s.DeleteUser(ctx, "u-alice", "u-root"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM document_views WHERE user_id = 'u-alice'`); n != 0 {
		t.Errorf("DeleteUser left %d view rows", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM document_views WHERE user_id = 'u-bob'`); n != 1 {
		t.Errorf("DeleteUser touched bob's view rows: %d, want 1", n)
	}
}

// Migration 21 marks every existing document as seen by every existing user
// (no flood after the update); a document created afterwards is unseen.
func TestMigration0021(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 20)); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO users (id, username, password_hash, role, created_at) VALUES
			('u-a', 'alice', 'h', 'approver', '` + atOld + `'), ('u-b', 'bob', 'h', 'viewer', '` + atOld + `')`,
		`INSERT INTO documents (id, client_id, title, format, mime, size, files, path, created_at) VALUES
			('d1', 'c1', 'one', 'text', '', 1, '[]', '/d/d1', '` + atOld + `'),
			('d2', 'c1', 'two', 'text', '', 1, '[]', '/d/d2', '` + atOld + `')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	for run := 1; run <= 2; run++ { // the second open changes nothing
		s, err := Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, s, `SELECT COUNT(*) FROM document_views`); n != 4 {
			t.Errorf("open %d: %d view rows, want 4 (2 users x 2 documents)", run, n)
		}
		for _, u := range []string{"u-a", "u-b"} {
			got, err := s.UnseenDocuments(t.Context(), u, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), 20)
			if err != nil || len(got) != 0 {
				t.Errorf("open %d: %s has unseen %v, %v; want none", run, u, docIDs(got), err)
			}
		}
		if n := countRows(t, s, `SELECT COUNT(*) FROM schema_migrations WHERE version = 21`); n != 1 {
			t.Errorf("open %d: migration 21 recorded %d times, want 1", run, n)
		}
		if run == 1 {
			if err := s.CreateDocument(t.Context(), newDoc("d3")); err != nil {
				t.Fatal(err)
			}
			got, _ := s.UnseenDocuments(t.Context(), "u-a", time.Now().Add(-time.Hour), 20)
			if !slices.Equal(docIDs(got), []string{"d3"}) {
				t.Errorf("a new document is unseen: %v, want d3", docIDs(got))
			}
			if n := countRows(t, s, `SELECT COUNT(*) FROM document_views`); n != 4 {
				t.Errorf("a new document added view rows: %d", n)
			}
			_, _ = s.db.Exec(`DELETE FROM documents WHERE id = 'd3'`)
		}
		s.Close()
	}
}
