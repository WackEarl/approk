package executor

import (
	"bytes"
	"context"
	"strconv"
	"testing"
	"time"
)

// Code of a part that restarts approk must outlive the shutdown that the
// restart causes; code of any other part must not.
func TestSSHRestartingCodeSurvivesShutdown(t *testing.T) {
	ex := startSSH(t)
	if ex == nil {
		return
	}
	if sr, ok := ex.(SelfRestarter); !ok || !sr.CanRestartApprok() {
		t.Fatal("the ssh executor must say that it can restart approk")
	}
	for _, tc := range []struct {
		name     string
		restarts bool
	}{{"restarts approk", true}, {"other code", false}} {
		t.Run(tc.name, func(t *testing.T) {
			run := "01RESTART" + strconv.FormatInt(time.Now().UnixNano(), 36)
			s, err := ex.Prepare(t.Context(), run)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close(context.Background(), true) })
			ctx, cancel := context.WithCancelCause(t.Context())
			time.AfterFunc(400*time.Millisecond, func() { cancel(ErrShutdown) })
			var log bytes.Buffer
			start := time.Now()
			res, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p1", Language: "bash", Timeout: time.Minute, Restarts: tc.restarts,
				Code: "sleep 1.5\necho done > \"$APPROK_OUT/marker\"\n"}, &log)
			if err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took > 1200*time.Millisecond {
				t.Errorf("Exec took %v after the shutdown, want a prompt return", took)
			}
			if !res.Canceled || res.Detached != tc.restarts {
				t.Errorf("result %+v, want Canceled and Detached=%v", res, tc.restarts)
			}
			// approk is back: a new connection to the same work directory.
			time.Sleep(2500 * time.Millisecond)
			s2, err := ex.Prepare(t.Context(), run)
			if err != nil {
				t.Fatal(err)
			}
			defer s2.Close(context.Background(), false)
			out, err := s2.Get(t.Context(), "out/marker", 100)
			if tc.restarts && (err != nil || string(out) != "done\n") {
				t.Errorf("the restarting code did not run on after the shutdown: %q, %v", out, err)
			}
			if !tc.restarts && err == nil {
				t.Errorf("other code ran on after the shutdown: %q", out)
			}
		})
	}
}

// The docker executor does not abort the API call of a restart when the
// shutdown that the restart causes arrives; for any other code the shutdown
// stops the call.
func TestDockerRestartingCodeFinishesDuringShutdown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		restarts bool
	}{{"restarts approk", true}, {"other code", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f, d := newDockerFake(t)
			if !d.CanRestartApprok() {
				t.Fatal("the docker executor must say that it can restart approk")
			}
			s, err := d.Prepare(t.Context(), "run1")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(ErrShutdown) // approk is already stopping when the step starts
			var log bytes.Buffer
			res, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: DockerLanguage, Code: "restart web\nrestart web", Timeout: 5 * time.Second, Restarts: tc.restarts}, &log)
			if err != nil {
				t.Fatal(err)
			}
			restarts := len(posts(f))
			if tc.restarts {
				if restarts != 1 || !res.Detached || !res.Canceled {
					t.Errorf("posts %v, result %+v: want the first restart sent, the second not, and Detached", posts(f), res)
				}
			} else if restarts != 0 || res.Detached || !res.Canceled {
				t.Errorf("posts %v, result %+v: want nothing sent for code that does not restart approk", posts(f), res)
			}
		})
	}
}
