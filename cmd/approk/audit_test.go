package main

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/store"
)

// A failing audit write of a command line change must be logged, not dropped.
func TestCLIAuditFailureIsLogged(t *testing.T) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	a := &app{log: slog.New(slog.NewTextHandler(&buf, nil))}

	a.audit(t.Context(), st, "totp_disabled", "user=alice")

	if out := buf.String(); !strings.Contains(out, "audit write failed") || !strings.Contains(out, "totp_disabled") {
		t.Fatalf("failed audit write was not logged: %q", out)
	}
}
