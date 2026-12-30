package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

// confineArg selects the second stage of the helper: the process that
// confines itself and executes the interpreter.
const confineArg = "confine"

const (
	prSetDumpable       = 4
	prSetNoNewPrivs     = 38
	prSetChildSubreaper = 36
)

// supervise is the first stage of the helper. It runs as the user that
// started the helper (approk's own user, root in the container) and stays
// outside the Landlock domain. It becomes a child subreaper and starts the
// second stage as the script user, so the script cannot signal the
// supervisor whatever the Landlock ABI is (Landlock scopes signals only
// from ABI 6).
// Processes that leave the process group (setsid, double fork) are
// reparented to it, so when the script ends or approk sends SIGTERM it can
// find and stop every descendant: SIGTERM, then SIGKILL after the grace
// period. It must not exec the script itself: the subreaper flag survives
// execve and would then belong to the script.
func supervise(args []string, report func(Status)) int {
	spec, _, err := ParseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "approk sandbox-exec:", err)
		report(Status{Error: err.Error()})
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "approk sandbox-exec:", err)
		report(Status{Error: err.Error()})
		return ExitRefused
	}
	// Resolve the binary before giving up dumpability: /proc/self/exe is
	// not readable by a non-dumpable process that is not root.
	exe, err := os.Executable()
	if err != nil {
		return fail(err)
	}
	if err := prctl(prSetChildSubreaper, 1); err != nil {
		return fail(fmt.Errorf("child subreaper: %w", err))
	}
	// Not dumpable: a script running as the same user cannot ptrace the
	// supervisor or read its memory.
	if err := prctl(prSetDumpable, 0); err != nil {
		fmt.Fprintln(os.Stderr, "approk sandbox-exec: warning: cannot make the supervisor non-dumpable:", err)
	}
	// Without a separate script user the script runs as the supervisor's
	// user. Only Landlock scopes signals (ABI 6), so below that the script
	// can kill the supervisor and leave processes behind. sandbox.required
	// refuses that; otherwise approk doctor warns and approk fails the run
	// if the supervisor ends without reporting.
	// Only the signal reason is refused here; the second stage refuses the
	// others and reports its full status with them. The run shows the same
	// line as the preview, so report the expected status, not just the error.
	abi := ABI()
	if err := Refusal(spec, abi); errors.Is(err, ErrSignalsUnscoped) {
		fmt.Fprintln(os.Stderr, "approk sandbox-exec:", err)
		report(expected(spec, abi))
		return ExitRefused
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	// SIGUSR1 means "no more grace": approk is shutting down and sends it
	// when the script did not stop after SIGTERM.
	hurry := make(chan os.Signal, 1)
	signal.Notify(hurry, syscall.SIGUSR1)

	files := []*os.File{os.Stdin, os.Stdout, os.Stderr}
	status := os.NewFile(StatusFD, "status")
	if status != nil {
		if _, err := status.Stat(); err == nil {
			files = append(files, status)
		} else {
			status = nil
		}
	}
	attr := &os.ProcAttr{Env: os.Environ(), Files: files}
	if spec.RunAs.Set {
		// Drop to the script user (no supplementary groups) before the
		// second stage executes, so Landlock and the limits apply to it.
		attr.Sys = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: spec.RunAs.UID, Gid: spec.RunAs.GID, Groups: []uint32{}}}
	}
	p, err := os.StartProcess(exe, append([]string{exe, "sandbox-exec", confineArg}, args...), attr) //nolint:gosec // G702: exe is approk's own binary (os.Executable), the supervisor re-executes itself as the second stage
	if err != nil {
		if spec.RunAs.Set && errors.Is(err, os.ErrPermission) {
			return fail(fmt.Errorf("the script user %s cannot execute %s or enter the work directory: %w", spec.RunAs, exe, err))
		}
		return fail(err)
	}
	// The supervisor keeps the status pipe: after stage 2 reported and
	// closed its copy, the supervisor reports the exit of the script itself
	// before it cleans up leftovers, so approk can stop the part deadline.
	reportExit := func(ws syscall.WaitStatus) {
		if status == nil {
			return
		}
		code := ExitRefused
		switch {
		case ws.Exited():
			code = ws.ExitStatus()
		case ws.Signaled():
			code = 128 + int(ws.Signal())
		}
		_ = json.NewEncoder(status).Encode(ExitReport{Exited: true, Code: code})
	}

	exited := make(chan syscall.WaitStatus, 1)
	stop := make(chan struct{})
	go reap(p.Pid, exited, stop)
	var ws syscall.WaitStatus
	select {
	case ws = <-exited:
		// The script is done: leftovers get no grace.
		reportExit(ws)
		terminate(0, nil)
	case <-sigs:
		terminate(spec.Grace, hurry)
		ws = <-exited
	case <-hurry:
		terminate(0, nil)
		ws = <-exited
	}
	close(stop)
	if status != nil {
		status.Close()
	}
	switch {
	case ws.Exited():
		return ws.ExitStatus()
	case ws.Signaled():
		return 128 + int(ws.Signal())
	}
	return ExitRefused
}

// reap collects every child of the subreaper and reports the exit status
// of main.
func reap(main int, exited chan<- syscall.WaitStatus, stop <-chan struct{}) {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil: // ECHILD: orphans may still be reparented later
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			continue
		}
		if pid == main {
			exited <- ws
		}
	}
}

// terminate stops every descendant of this process: SIGTERM, then
// SIGKILL once grace has passed or hurry fires, until none is left.
func terminate(grace time.Duration, hurry <-chan os.Signal) {
	self := os.Getpid()
	d := Descendants(self)
	if len(d) == 0 {
		return
	}
	for _, pid := range d {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(grace)
wait:
	for time.Now().Before(deadline) {
		select {
		case <-hurry:
			break wait
		case <-time.After(20 * time.Millisecond):
		}
		if len(Descendants(self)) == 0 {
			return
		}
	}
	for range 1000 {
		d := Descendants(self)
		if len(d) == 0 {
			return
		}
		for _, pid := range d {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Descendants returns the live (non-zombie) descendants of pid, read from
// /proc.
func Descendants(pid int) []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	children := map[int][]int{}
	for _, e := range ents {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// "pid (comm) state ppid ..."; comm may contain spaces and ")".
		_, rest, ok := bytes.CutLast(b, []byte(")"))
		if !ok {
			continue
		}
		f := bytes.Fields(rest)
		if len(f) < 2 || string(f[0]) == "Z" || string(f[0]) == "X" {
			continue
		}
		pp, err := strconv.Atoi(string(f[1]))
		if err != nil {
			continue
		}
		children[pp] = append(children[pp], p)
	}
	var out []int
	queue := []int{pid}
	for len(queue) > 0 {
		c := children[queue[0]]
		queue = queue[1:]
		out = append(out, c...)
		queue = append(queue, c...)
	}
	return out
}

func prctl(option, arg uintptr) error {
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, option, arg, 0); e != 0 {
		return e
	}
	return nil
}
