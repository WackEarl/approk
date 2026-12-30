package server

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// A failing audit write used to vanish silently. It must be logged.
func TestAuditFailureIsLogged(t *testing.T) {
	t.Parallel()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	s := &Server{st: st, log: slog.New(slog.NewTextHandler(&buf, nil))}

	s.audit(t.Context(), "user:alice", "login_failed", "", "", "")

	if out := buf.String(); !strings.Contains(out, "audit write failed") || !strings.Contains(out, "login_failed") {
		t.Fatalf("failed audit write was not logged: %q", out)
	}
}
