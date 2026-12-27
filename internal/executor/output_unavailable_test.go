package executor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/sshfake"
)

// Get tells an output that is not there for good (ErrOutputUnavailable) from
// one that could not be read this time.
func TestGetUnavailableOutput(t *testing.T) {
	newScriptSession := func(t *testing.T) (*sshfake.Server, Session) {
		t.Helper()
		ex, err := New("local", config.Executor{Type: "script"}, Options{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		s, err := ex.Prepare(t.Context(), "run1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close(context.Background(), false) })
		return nil, s
	}
	for name, open := range map[string]func(*testing.T) (*sshfake.Server, Session){"script": newScriptSession, "ssh": fakeTarget} {
		t.Run(name, func(t *testing.T) {
			srv, s := open(t)
			out := func(n string) string { return filepath.Join(s.Workdir(), "out", n) }
			write := func(n string, size int) {
				t.Helper()
				if err := os.WriteFile(out(n), bytes.Repeat([]byte("x"), size), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("ok", 10)
			write("large", 70_000) // over MAX_GET of the wrapper
			write("locked", 10)
			if err := errors.Join(os.Symlink("ok", out("link")), os.Mkdir(out("dir"), 0o700), os.Chmod(out("locked"), 0)); err != nil {
				t.Fatal(err)
			}
			check := func(what, file string, limit int, want bool) {
				t.Helper()
				_, err := s.Get(t.Context(), "out/"+file, limit)
				if err == nil || errors.Is(err, ErrOutputUnavailable) != want {
					t.Errorf("%s: Get() = %v, want an error that is ErrOutputUnavailable: %v", what, err, want)
				}
			}
			if v, err := s.Get(t.Context(), "out/ok", 10); err != nil || len(v) != 10 {
				t.Fatalf("setup: Get() = %q, %v", v, err)
			}
			check("missing", "missing", 100, true)
			check("over the limit of approk", "ok", 5, true)
			check("over the limit of the target", "large", 69_999, true)
			check("symlink", "link", 100, true)
			check("directory", "dir", 100, true)
			if os.Geteuid() != 0 { // root reads it
				check("no permission", "locked", 100, false)
			}
			check("invalid name", "../x", 100, false)
			if srv == nil {
				_ = s.Close(t.Context(), false)
				check("closed session", "ok", 100, false)
				return
			}

			srv.SetHook(func(sshfake.Request) sshfake.Verdict { return sshfake.Fail })
			check("other answer of the wrapper", "ok", 100, false)
			srv.SetHook(nil)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := s.Get(ctx, "out/missing", 100); !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutputUnavailable) {
				t.Errorf("cancelled context: Get() = %v", err)
			}
			check("closed connection", "missing", 100, false)
		})
	}
}
