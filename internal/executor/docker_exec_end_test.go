package executor

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/dockerfake"
)

// ExecMayRunIn names the container exactly when the start of an exec was sent
// and its end is not known (Vikunja 566).
func TestExecMayStillRun(t *testing.T) {
	hang := dockerfake.Result{Stdout: "working\n", Hang: true}
	tests := []struct {
		name, code string
		// set prepares the fake; cancel ends the context of the exec.
		set      func(f *dockerfake.Server, cancel context.CancelCauseFunc)
		restarts bool
		want     string
		check    func(res ExecResult, err error) bool
	}{
		{"timeout", "exec reload", func(f *dockerfake.Server, _ context.CancelCauseFunc) {
			f.Exec = func([]string) dockerfake.Result { return hang }
		}, false, "web", func(r ExecResult, err error) bool { return err == nil && r.TimedOut }},
		{"cancel", "exec reload", func(f *dockerfake.Server, cancel context.CancelCauseFunc) {
			f.Exec = func([]string) dockerfake.Result {
				time.AfterFunc(50*time.Millisecond, func() { cancel(context.Canceled) })
				return hang
			}
		}, false, "web", func(r ExecResult, err error) bool { return err == nil && r.Canceled }},
		{"output stream breaks", "exec reload", func(f *dockerfake.Server, _ context.CancelCauseFunc) {
			f.Exec = func([]string) dockerfake.Result {
				time.AfterFunc(50*time.Millisecond, f.CloseClientConnections)
				return hang
			}
		}, false, "web", func(_ ExecResult, err error) bool { return err != nil }},
		{"no answer to the start", "exec reload", func(f *dockerfake.Server, _ context.CancelCauseFunc) {
			f.Exec = func([]string) dockerfake.Result { panic(http.ErrAbortHandler) }
		}, false, "web", func(_ ExecResult, err error) bool { return err != nil }},
		{"start refused", "exec reload", func(f *dockerfake.Server, _ context.CancelCauseFunc) { f.StartStatus = 409 },
			false, "", func(_ ExecResult, err error) bool { return err != nil }},
		{"create refused", "exec reload", func(f *dockerfake.Server, _ context.CancelCauseFunc) {
			f.Status = map[string]int{"POST /containers/" + f.Get("web").ID + "/exec": 403}
		}, false, "", func(_ ExecResult, err error) bool { return err != nil }},
		{"cancel before the start", "exec reload", func(f *dockerfake.Server, cancel context.CancelCauseFunc) {
			f.AfterInspect = func() { cancel(context.Canceled) }
		}, false, "", func(r ExecResult, err error) bool { return err == nil && r.Canceled }},
		{"exit code", "exec fail", func(f *dockerfake.Server, _ context.CancelCauseFunc) {
			f.Exec = func([]string) dockerfake.Result { return dockerfake.Result{Exit: 3} }
		}, false, "", func(r ExecResult, err error) bool { return err == nil && r.ExitCode == 3 }},
		{"cancel in another operation", "restart web", func(f *dockerfake.Server, cancel context.CancelCauseFunc) {
			f.AfterInspect = func() { cancel(context.Canceled) }
		}, false, "", func(r ExecResult, err error) bool { return err == nil && r.Canceled }},
		{"restarts approk", "exec reload", func(f *dockerfake.Server, cancel context.CancelCauseFunc) {
			f.Exec = func([]string) dockerfake.Result {
				cancel(ErrShutdown)
				time.AfterFunc(50*time.Millisecond, f.CloseClientConnections)
				return hang
			}
		}, true, "", func(r ExecResult, err error) bool { return err == nil && r.Detached }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, d := newDockerFake(t)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			tc.set(f, cancel)
			s, err := d.Prepare(t.Context(), "run1")
			if err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			res, err := s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: DockerLanguage, Code: tc.code, Timeout: time.Second, Restarts: tc.restarts}, &log)
			if !tc.check(res, err) {
				t.Errorf("unexpected result %+v, %v", res, err)
			}
			if res.ExecMayRunIn != tc.want {
				t.Errorf("ExecMayRunIn = %q, want %q", res.ExecMayRunIn, tc.want)
			}
			if said := strings.Contains(log.String(), "may still run"); said != (tc.want != "") {
				t.Errorf("log %q", log.String())
			}
		})
	}
}
