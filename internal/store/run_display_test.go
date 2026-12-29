package store

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/action"
)

// A run from before the migration has no display.
func TestMigration0023RunDisplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approk.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db, upTo(t, 22)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO runs (id, action_id, kind, action_version, title, category, params, params_hash, state, code_hash, archive_path, created_at)
		VALUES ('r1', 'unlock', 'fixed', 'v', 'Unlock a server', 'safe', '{}', 'p', 'succeeded', 'h', '/x', '2026-01-02T03:04:05Z')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.GetRun(t.Context(), "r1")
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "Unlock a server" || r.Display != nil {
		t.Errorf("old run: title %q, display %+v, want no display", r.Title, r.Display)
	}
	if b, _ := json.Marshal(r); strings.Contains(string(b), `"display"`) {
		t.Errorf("the JSON of an old run has a display: %s", b)
	}
}

func TestRunDisplayIsStored(t *testing.T) {
	s := open(t)
	for id, d := range map[string]*action.RunDisplay{
		"full": {Requester: "homey (via mcportal)", RequestedBy: "homey", Via: "mcportal",
			Highlight: []action.Highlighted{{Param: "tool", Label: "Tool", Value: "edit <b>"}}, Details: []string{"request"}},
		"empty": {},
		"none":  nil,
	} {
		if err := s.CreateRun(t.Context(), &Run{ID: id, ActionID: "unlock", Kind: "fixed", Title: "t", State: StateQueued, Display: d}, nil); err != nil {
			t.Fatal(err)
		}
		r, err := s.GetRun(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(r.Display, d) {
			t.Errorf("%s: display = %+v, want %+v", id, r.Display, d)
		}
	}
}
