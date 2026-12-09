package executor

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// hangWrapper is a forced command that answers prepare, floods on get and
// never answers anything else, like a wrapper stuck on a full disk.
const hangWrapper = `#!/bin/sh
read -r _
read -r m
case "${m#mode }" in
prepare) echo /nonexistent/wd ;;
cleanup) exit 0 ;;
get) exec yes 0123456789abcdef ;;
*) exec sleep 20 ;;
esac
`

func startHangingSSH(t *testing.T) Executor {
	t.Helper()
	h := startSSHD(t, func(base string) string {
		p := filepath.Join(base, "hang.sh")
		if err := os.WriteFile(p, []byte(hangWrapper), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	})
	if h == nil {
		return nil
	}
	return h.executor(t, h.port, 100*time.Millisecond)
}

// within runs f and fails the test when it does not return within d.
func within(t *testing.T, d time.Duration, f func() error) error {
	t.Helper()
	ch := make(chan error, 1)
	go func() { ch <- f() }()
	select {
	case err := <-ch:
		return err
	case <-time.After(d):
		t.Fatalf("call did not return within %s", d)
		return nil
	}
}

// Put, Get, Status and Close end when their context ends, even though the
// wrapper on the target never answers.
func TestSSHHangingWrapperHonoursContext(t *testing.T) {
	ex := startHangingSSH(t)
	if ex == nil {
		return
	}
	s, err := ex.Prepare(t.Context(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background(), false) })
	short := func() context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	err = within(t, 5*time.Second, func() error { return s.Put(short(), "files/a.txt", []byte("x")) })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("put: %v, want the context deadline", err)
	}
	err = within(t, 5*time.Second, func() error { _, _, err := ex.Status(short(), "run1"); return err })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("status: %v, want the context deadline", err)
	}
}

// Get enforces its size limit while reading: a target that sends endless
// output is cut off at the limit instead of filling memory.
func TestSSHGetLimitWhileReading(t *testing.T) {
	ex := startHangingSSH(t)
	if ex == nil {
		return
	}
	s, err := ex.Prepare(t.Context(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background(), false) })
	var out []byte
	err = within(t, 5*time.Second, func() error {
		var err error
		out, err = s.Get(t.Context(), "out/x", 4096)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds 4096 bytes") || out != nil {
		t.Fatalf("get of endless output: %d bytes, %v", len(out), err)
	}
}

// A canceled run whose kill request never gets an answer still ends: the
// kill is bounded by the kill grace plus a margin.
func TestSSHCancelWithHangingKill(t *testing.T) {
	ex := startHangingSSH(t)
	if ex == nil {
		return
	}
	s, err := ex.Prepare(t.Context(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background(), false) })
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	var res ExecResult
	err = within(t, 10*time.Second, func() error {
		var err error
		res, err = s.Exec(ctx, ExecRequest{Mode: ModeRun, Part: "p", Language: "bash", Code: "sleep 60"}, io.Discard)
		return err
	})
	if err != nil || !res.Canceled {
		t.Fatalf("exec: %+v %v", res, err)
	}
}

// freezeProxy forwards TCP to target until frozen; then it swallows all
// traffic, like a network path that turned into a black hole.
type freezeProxy struct {
	l      net.Listener
	target string
	frozen atomic.Bool
	done   chan struct{}
	mu     sync.Mutex
	conns  []net.Conn
}

func newFreezeProxy(t *testing.T, target string) *freezeProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &freezeProxy{l: l, target: target, done: make(chan struct{})}
	go p.serve()
	t.Cleanup(func() {
		close(p.done)
		l.Close()
		p.mu.Lock()
		for _, c := range p.conns {
			c.Close()
		}
		p.mu.Unlock()
	})
	return p
}

func (p *freezeProxy) port() int { return p.l.Addr().(*net.TCPAddr).Port }

func (p *freezeProxy) serve() {
	for {
		c, err := p.l.Accept()
		if err != nil {
			return
		}
		u, err := net.Dial("tcp", p.target)
		if err != nil {
			c.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, c, u)
		p.mu.Unlock()
		go p.pipe(u, c)
		go p.pipe(c, u)
	}
}

func (p *freezeProxy) pipe(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if err != nil {
			dst.Close()
			return
		}
		if p.frozen.Load() {
			<-p.done
			return
		}
		if _, err := dst.Write(buf[:n]); err != nil {
			return
		}
	}
}

// After the handshake there is no deadline on the connection, so a target
// that stops answering at the TCP level used to block Put forever. The
// context now ends it.
func TestSSHBlackholedConnectionHonoursContext(t *testing.T) {
	wrapper, _ := filepath.Abs("../../contrib/approk-wrapper.sh")
	h := startSSHD(t, func(base string) string {
		return "APPROK_WRAPPER_BASE=" + base + " APPROK_WRAPPER_KILL_GRACE=1 " + wrapper
	})
	if h == nil {
		return
	}
	p := newFreezeProxy(t, h.addr(h.port))
	ex := h.executor(t, p.port(), 100*time.Millisecond)
	s, err := ex.Prepare(t.Context(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background(), false) })
	p.frozen.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err = within(t, 5*time.Second, func() error { return s.Put(ctx, "files/a.txt", []byte("x")) })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("put over a dead connection: %v, want the context deadline", err)
	}
}

// A target that accepts the TCP connection but never sends an SSH banner
// used to hold Prepare until the connect timeout, even when the caller's
// context ended before. The handshake now ends with the context.
func TestSSHStalledHandshakeHonoursContext(t *testing.T) {
	wrapper, _ := filepath.Abs("../../contrib/approk-wrapper.sh")
	h := startSSHD(t, func(base string) string {
		return "APPROK_WRAPPER_BASE=" + base + " " + wrapper
	})
	if h == nil {
		return
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() }) // hold the connection open, send nothing
		}
	}()
	ex := h.executor(t, l.Addr().(*net.TCPAddr).Port, time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err = within(t, 5*time.Second, func() error { _, err := ex.Prepare(ctx, "run1"); return err })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("prepare with a stalled handshake: %v, want the context deadline", err)
	}

	// A cancel without a deadline ends the handshake too.
	ctx2, cancel2 := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, cancel2)
	err = within(t, 5*time.Second, func() error { _, err := ex.Prepare(ctx2, "run1"); return err })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("prepare with a stalled handshake: %v, want context canceled", err)
	}
}

// A request that ended with its context closed the connection, so the
// cleanup at Close used to fail and leave the remote work directory behind.
// Close now removes it over a new connection.
func TestSSHCloseRemovesWorkdirAfterCancelledRequest(t *testing.T) {
	ex := startSSH(t)
	if ex == nil {
		return
	}
	s, err := ex.Prepare(t.Context(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	wd := s.Workdir()
	if _, err := os.Stat(wd); err != nil {
		t.Fatal(err)
	}
	// End the connection the way a canceled request does.
	s.(*sshSession).client.Close()
	if err := s.Close(context.Background(), true); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(wd); !os.IsNotExist(err) {
		t.Fatalf("work directory still there after close: %v", err)
	}
}
