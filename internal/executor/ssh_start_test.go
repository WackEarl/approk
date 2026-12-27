package executor

import (
	"context"
	"io"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/sshfake"
)

// fakeTarget starts an in-process target and opens a session on it.
func fakeTarget(t *testing.T) (*sshfake.Server, Session) {
	t.Helper()
	srv := sshfake.Start(t, "../../contrib/approk-wrapper.sh")
	ex, err := New("test-ssh", srv.Config, Options{KillGrace: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	s, err := ex.Prepare(t.Context(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background(), false) })
	return srv, s
}

// sessionGoroutines counts the goroutines started by an ssh Exec.
func sessionGoroutines() int {
	buf := make([]byte, 4<<20)
	n := 0
	for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "(*sshSession).") {
			n++
		}
	}
	return n
}

// A target that stops answering after the handshake used to block Exec before
// the timeout and the context were looked at: while the session was opened, or
// while the command was started.
func TestSSHHangStart(t *testing.T) {
	for name, hold := range map[string]func(*sshfake.Server){"NewSession": (*sshfake.Server).HoldOpen, "Start": (*sshfake.Server).HoldExec} {
		for _, stop := range []string{"timeout", "cancel"} {
			t.Run(name+"/"+stop, func(t *testing.T) {
				srv, s := fakeTarget(t)
				hold(srv)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: "exit 0", Timeout: 300 * time.Millisecond}
				if stop == "cancel" {
					req.Timeout = time.Minute
					time.AfterFunc(300*time.Millisecond, cancel)
				}
				var res ExecResult
				err := within(t, 10*time.Second, func() error {
					var err error
					res, err = s.Exec(ctx, req, io.Discard)
					return err
				})
				want := ExecResult{ExitCode: -1, TimedOut: stop == "timeout", Canceled: stop == "cancel"}
				if err != nil || res != want {
					t.Fatalf("exec: %+v %v, want %+v", res, err, want)
				}
				if n := len(srv.Requests()); n != 1 {
					t.Errorf("requests %v, want only prepare: nothing ran that needs a kill", srv.Requests())
				}
				for end := time.Now().Add(5 * time.Second); sessionGoroutines() > 0; time.Sleep(10 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("a goroutine of Exec is left")
					}
				}
			})
		}
	}
}

// A script that was to be stopped counts as ended only when the target says so.
func TestSSHKillNotConfirmed(t *testing.T) {
	cases := []struct {
		name        string
		kill        sshfake.Verdict
		cancel      bool
		unconfirmed bool
	}{
		{"timeout, confirmed", sshfake.Pass, false, false},
		{"cancel, confirmed", sshfake.Pass, true, false},
		{"timeout, no answer", sshfake.Hang, false, true},
		{"cancel, no answer", sshfake.Hang, true, true},
		{"timeout, connection lost", sshfake.Drop, false, true},
		{"cancel, connection lost", sshfake.Drop, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, s := fakeTarget(t)
			srv.SetHook(func(r sshfake.Request) sshfake.Verdict {
				if r.Mode == "kill" {
					return c.kill
				}
				return sshfake.Pass
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req := ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: "sleep 30", Timeout: time.Second}
			if c.cancel {
				req.Timeout = time.Minute
				time.AfterFunc(time.Second, cancel)
			}
			var res ExecResult
			err := within(t, 15*time.Second, func() error {
				var err error
				res, err = s.Exec(ctx, req, io.Discard)
				return err
			})
			if err != nil || res.TimedOut == c.cancel || res.Canceled != c.cancel || res.OK() {
				t.Fatalf("exec: %+v %v", res, err)
			}
			if res.EndUnconfirmed != c.unconfirmed {
				t.Errorf("EndUnconfirmed = %v, want %v", res.EndUnconfirmed, c.unconfirmed)
			}
		})
	}
}
