package store

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
)

// tableRows reads the named columns of all decisions, by ID.
func tableRows(t *testing.T, db *sql.DB, cols string) map[string][]any {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT `+cols+` FROM decisions`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]any{}
	for rows.Next() {
		vals, ptrs := make([]any, len(names)), make([]any, len(names))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out[vals[0].(string)] = vals
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// 0025 makes the table decisions again: every row keeps every column, and the
// table takes the new state and has its indexes.
func TestMigration0025(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 24)); err != nil {
		t.Fatal(err)
	}
	// Every column has another value than its default and its neighbours
	// somewhere, so that two swapped columns show.
	const cols = `id, client_id, question, options, document_id, ticket_url, allow_comment, state, answer_key, answer_comment, answered_by, answered_at, created_at, expires_at, multiple, min_choices, max_choices, allow_other`
	for _, row := range [][]any{
		{"open", "c1", "q1", `[{"key":"a"}]`, "doc1", "https://t.example/1", 0, "open", "", "", "", "", "2026-01-01T00:00:00.000000000Z", "2999-01-01T00:00:00.000000000Z", 1, 2, 3, 1},
		{"one", "c2", "q2", `[{"key":"b"}]`, "", "", 1, "answered", "b", "note", "alice", "2026-01-02T00:00:00.000000000Z", "2026-01-01T00:00:01.000000000Z", "2026-01-03T00:00:00.000000000Z", 0, 1, 1, 0},
		{"several", "c1", "q3", `[]`, "doc3", "", 1, "answered", "a,b", "", "bob", "2026-01-02T00:00:01.000000000Z", "2026-01-01T00:00:02.000000000Z", "2026-01-03T00:00:01.000000000Z", 1, 1, 4, 0},
		{"own", "c1", "q4", `[]`, "", "https://t.example/4", 1, "answered", "", "something else", "carol", "2026-01-02T00:00:02.000000000Z", "2026-01-01T00:00:03.000000000Z", "2026-01-03T00:00:02.000000000Z", 0, 1, 1, 1},
		{"late", "c3", "q5", `[]`, "", "", 0, "expired", "", "", "", "", "2026-01-01T00:00:04.000000000Z", "2026-01-01T01:00:00.000000000Z", 0, 1, 1, 0},
	} {
		if _, err := db.Exec(`INSERT INTO decisions (`+cols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, row...); err != nil {
			t.Fatal(err)
		}
	}
	before := tableRows(t, db, cols)
	if all := tableRows(t, db, "*"); len(before) != 5 || len(all["open"]) != len(before["open"]) {
		t.Fatalf("%d rows, %d of %d columns named", len(before), len(before["open"]), len(all["open"]))
	}
	db.Close()

	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if after := tableRows(t, s.db, cols); !reflect.DeepEqual(after, before) {
		t.Errorf("rows changed:\nbefore %v\nafter  %v", before, after)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM decisions WHERE answer_final_at = ''`); n != 5 {
		t.Errorf("answer_final_at is empty in %d of 5 rows", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND tbl_name = 'decisions' AND name IN ('decisions_open', 'decisions_client')`); n != 2 {
		t.Errorf("%d of the 2 indexes are there", n)
	}
	if _, err := s.db.Exec(`UPDATE decisions SET state = 'cancelled' WHERE id = 'open'`); err != nil {
		t.Errorf("state cancelled: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE decisions SET state = 'bogus' WHERE id = 'open'`); err == nil {
		t.Error("an unknown state is accepted")
	}
	// The defaults are the ones of 0018 and 0024.
	if _, err := s.db.Exec(`INSERT INTO decisions (id, client_id, question, options, state, created_at, expires_at) VALUES ('new', 'c', 'q', '[]', 'open', 'x', 'y')`); err != nil {
		t.Fatal(err)
	}
	want := []any{"new", "c", "q", "[]", "", "", int64(1), "open", "", "", "", "", "x", "y", int64(0), int64(1), int64(1), int64(0)}
	if got := tableRows(t, s.db, cols)["new"]; !reflect.DeepEqual(got, want) {
		t.Errorf("defaults = %v, want %v", got, want)
	}
}
