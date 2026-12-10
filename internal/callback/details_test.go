package callback

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/store"
)

// finishedRun delivers run_finished of a run with a title, a ticket, a reason
// and a run log of nLines lines, and returns what the receiver got.
func finishedRun(t *testing.T, en *env, nLines int, extraLog string) Payload {
	t.Helper()
	rec := &headerRecorder{}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	en.client(t, srv.URL+"/hook")
	runID := en.runWith(t, func(r *store.Run) {
		r.Title, r.Ticket, r.Reason = "Restart the proxy", "T-42", "certificate renewed"
		var b strings.Builder
		for i := 1; i <= nLines; i++ {
			fmt.Fprintf(&b, "10:00:%02d.000 [restart/run] line %d\n", i%60, i)
		}
		b.WriteString(extraLog)
		if err := os.WriteFile(filepath.Join(r.ArchivePath, "run.log"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	en.d.Start(t.Context())
	en.d.Notify(engine.Event{Name: engine.EventRunFinished, RunID: runID})
	en.waitAudit(t, "callback_delivered")
	_, body, _ := rec.snapshot()
	var p Payload
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("payload %q: %v", body, err)
	}
	return p
}

// The receiver learns what the run was about without a second request.
func TestPayloadCarriesTitleTicketAndReason(t *testing.T) {
	p := finishedRun(t, newEnv(t, true), 3, "")
	if p.Title != "Restart the proxy" || p.Ticket != "T-42" || p.Reason != "certificate renewed" {
		t.Errorf("title/ticket/reason = %q/%q/%q, want the ones of the run", p.Title, p.Ticket, p.Reason)
	}
	if len(p.LogTail) != 0 || p.LogTruncated {
		t.Errorf("log_tail = %v (truncated %v), want none without callbacks.clients.<name>.log_lines", p.LogTail, p.LogTruncated)
	}
}

func TestPayloadCarriesTheLastLogLines(t *testing.T) {
	en := newEnvWith(t, true, clientBearer("bot", config.CallbackClient{LogLines: 3}))
	p := finishedRun(t, en, 10, "")
	want := []string{"10:00:08.000 [restart/run] line 8", "10:00:09.000 [restart/run] line 9", "10:00:10.000 [restart/run] line 10"}
	if strings.Join(p.LogTail, "\n") != strings.Join(want, "\n") || !p.LogTruncated {
		t.Errorf("log_tail = %q (truncated %v), want %q (truncated true)", p.LogTail, p.LogTruncated, want)
	}
}

func TestLogTail(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "run.log"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("x", 5*maxLogLineBytes)
	big := strings.Repeat("0123456789\n", logTailBytes/11*2) // far more than is read

	tests := []struct {
		name      string
		log       string
		n         int
		want      []string
		wantTrunc bool
	}{
		{"fewer lines than asked", "a\nb\n", 5, []string{"a", "b"}, false},
		{"exactly n", "a\nb\nc\n", 3, []string{"a", "b", "c"}, false},
		{"more than n", "a\nb\nc\nd\n", 2, []string{"c", "d"}, true},
		{"no final newline", "a\nb", 5, []string{"a", "b"}, false},
		{"windows line ends", "a\r\nb\r\n", 5, []string{"a", "b"}, false},
		{"empty log", "", 5, nil, false},
		{"long line is cut", long + "\n", 1, []string{long[:maxLogLineBytes] + "…"}, false},
		{"only the end of a huge log is read", big, 2, []string{"0123456789", "0123456789"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			write(tc.log)
			got, trunc := logTail(dir, tc.n)
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") || len(got) != len(tc.want) || trunc != tc.wantTrunc {
				t.Errorf("logTail(%d) = %q, %v; want %q, %v", tc.n, got, trunc, tc.want, tc.wantTrunc)
			}
		})
	}

	t.Run("no log", func(t *testing.T) {
		if got, trunc := logTail(t.TempDir(), 5); got != nil || trunc {
			t.Errorf("logTail(no log) = %q, %v, want nothing", got, trunc)
		}
		if got, _ := logTail("", 5); got != nil {
			t.Errorf("logTail(no archive) = %q, want nothing", got)
		}
	})
	t.Run("a link out of the archive is not followed", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(outside, []byte("outside\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(d, "run.log")); err != nil {
			t.Skip("no symlinks here")
		}
		if got, _ := logTail(d, 5); got != nil {
			t.Errorf("logTail followed a link out of the archive: %q", got)
		}
	})
}

func TestLogLinesIsValidated(t *testing.T) {
	for _, tc := range []struct {
		n  int
		ok bool
	}{{0, true}, {1, true}, {config.MaxCallbackLogLines, true}, {config.MaxCallbackLogLines + 1, false}, {-1, false}} {
		cfg, err := config.Parse(fmt.Appendf(nil, "server: { base_url: \"https://approk.example\" }\ncallbacks:\n  clients:\n    bot: { bearer_token_env: X, log_lines: %d }\n", tc.n))
		if (err == nil) != tc.ok {
			t.Errorf("log_lines %d: err = %v, want ok=%v (%v)", tc.n, err, tc.ok, cfg != nil)
		}
	}
}
