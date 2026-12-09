package engine

import (
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/store"
)

// TestReloadWhileBackgroundPolls runs manual reloads (as from
// POST /api/v1/admin/reload) while the background poll compares the
// directory signature. Under -race this used to report a data race on the
// stored signature.
func TestReloadWhileBackgroundPolls(t *testing.T) {
	en := newEnv(t, nil)
	en.close()
	st, err := store.Open(t.Context(), filepath.Join(en.dbDir, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	e := New(en.cfg, st, map[string]executor.Executor{"fake": en.fake, "noadhoc": en.fake}, nil, secretbox.New("test-key"), slog.New(slog.DiscardHandler))
	e.SweepInterval, e.ReloadPoll = time.Hour, time.Millisecond
	if err := e.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer e.Shutdown(5 * time.Second)
	for deadline := time.Now().Add(300 * time.Millisecond); time.Now().Before(deadline); {
		if _, err := e.Reload(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
