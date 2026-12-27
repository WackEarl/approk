// Package sshfake is an SSH server for tests. It runs in the test process,
// listens on 127.0.0.1 only and passes every request to the reference wrapper
// (contrib/approk-wrapper.sh), like the forced command of a real target. A
// test can make it stop answering at a chosen step.
package sshfake

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Verdict says what the server does with a wrapper request.
type Verdict int

// Verdicts.
const (
	Pass Verdict = iota // run the wrapper
	Fail                // exit with 254, like the wrapper does on an error
	Hang                // never answer; ends with the connection
	Drop                // close the connection
)

// Request is one request to the wrapper.
type Request struct {
	Conn       int // number of the connection, from 1
	Mode, Name string
}

// Server is the fake target.
type Server struct {
	// Base is the directory with the work directories of the runs.
	Base string
	// Config is the configuration of an ssh executor for this server.
	Config config.Executor

	wrapper string
	ctx     context.Context
	wg      sync.WaitGroup

	mu       sync.Mutex
	hook     func(Request) Verdict
	holdOpen bool
	holdExec bool
	conns    []net.Conn
	reqs     []Request
}

// Start starts a server that ends with the test. wrapper is the path of
// contrib/approk-wrapper.sh.
func Start(t *testing.T, wrapper string) *Server {
	t.Helper()
	wrapper, err := filepath.Abs(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	s := &Server{Base: filepath.Join(dir, "base"), wrapper: wrapper}
	if err := os.Mkdir(s.Base, 0o700); err != nil {
		t.Fatal(err)
	}
	host, _ := newKey(t)
	client, clientPEM := newKey(t)
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().(*net.TCPAddr)
	s.Config = config.Executor{Type: "ssh", Host: "127.0.0.1", Port: addr.Port, User: "test", Wrapper: "approk-wrapper",
		KeyFile: filepath.Join(dir, "key"), KnownHosts: filepath.Join(dir, "known_hosts")}
	line := knownhosts.Line([]string{knownhosts.Normalize(addr.String())}, host.PublicKey())
	if err := errors.Join(os.WriteFile(s.Config.KeyFile, clientPEM, 0o600), os.WriteFile(s.Config.KnownHosts, []byte(line+"\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), client.PublicKey().Marshal()) {
			return nil, errors.New("unknown key")
		}
		return &ssh.Permissions{}, nil
	}}
	cfg.AddHostKey(host)
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx = ctx
	s.wg.Go(func() { s.serve(l, cfg) })
	t.Cleanup(func() {
		_ = l.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
		s.stopScripts(t)
		cancel()
		s.wg.Wait()
	})
	return s
}

// stopScripts ends the scripts a test left running. The wrapper only knows
// the scripts it started itself, below Base.
func (s *Server) stopScripts(t *testing.T) {
	t.Helper()
	pids, _ := filepath.Glob(filepath.Join(s.Base, "*", "pids", "*.pid"))
	for _, p := range pids {
		run := filepath.Base(filepath.Dir(filepath.Dir(p)))
		req := "APPROK 1\nmode kill\nrun " + run + "\nname " + strings.TrimSuffix(filepath.Base(p), ".pid") + "\nlength 0\n\n"
		if out, err := s.command(strings.NewReader(req)).CombinedOutput(); err != nil {
			t.Logf("stop %s: %v %s", p, err, out)
		}
	}
}

func newKey(t *testing.T) (ssh.Signer, []byte) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return signer, pem.EncodeToMemory(block)
}

// SetHook sets the function that decides about each request (nil: Pass).
func (s *Server) SetHook(f func(Request) Verdict) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = f
}

// HoldOpen makes the server leave new sessions unanswered.
func (s *Server) HoldOpen() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdOpen = true
}

// HoldExec makes the server accept new sessions, but leave the request to
// start the command unanswered.
func (s *Server) HoldExec() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holdExec = true
}

// Conns is the number of connections so far.
func (s *Server) Conns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

// Requests lists the requests so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.reqs...)
}

func (s *Server) serve(l net.Listener, cfg *ssh.ServerConfig) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, c)
		n := len(s.conns)
		s.mu.Unlock()
		s.wg.Go(func() { s.conn(c, n, cfg) })
	}
}

func (s *Server) conn(c net.Conn, n int, cfg *ssh.ServerConfig) {
	defer c.Close()
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	gone := make(chan struct{})
	go func() { _ = sc.Wait(); close(gone) }()
	for nc := range chans {
		s.mu.Lock()
		hold := s.holdOpen
		s.mu.Unlock()
		if hold {
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			return
		}
		s.wg.Go(func() { s.session(sc, n, ch, chReqs, gone) })
	}
}

func (s *Server) session(sc ssh.Conn, n int, ch ssh.Channel, reqs <-chan *ssh.Request, gone <-chan struct{}) {
	for r := range reqs {
		s.mu.Lock()
		hold := s.holdExec
		s.mu.Unlock()
		if hold {
			continue
		}
		_ = r.Reply(r.Type == "exec", nil)
		if r.Type == "exec" {
			go ssh.DiscardRequests(reqs)
			s.exec(sc, n, ch, gone)
			return
		}
	}
}

func (s *Server) exec(sc ssh.Conn, n int, ch ssh.Channel, gone <-chan struct{}) {
	defer ch.Close()
	in := bufio.NewReader(ch)
	var head bytes.Buffer
	r := Request{Conn: n}
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		head.WriteString(line)
		key, val, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		switch key {
		case "mode":
			r.Mode = val
		case "name", "part":
			r.Name = val
		}
		if key == "" {
			break
		}
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, r)
	hook := s.hook
	s.mu.Unlock()
	verdict := Pass
	if hook != nil {
		verdict = hook(r)
	}
	code := 254
	switch verdict {
	case Hang:
		<-gone
		return
	case Drop:
		_ = sc.Close()
		return
	case Fail:
		_, _ = io.WriteString(ch.Stderr(), "approk-wrapper: refused by the test\n")
	case Pass:
		code = s.run(io.MultiReader(&head, in), ch)
	}
	_, _ = ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, uint32(code)))
}

func (s *Server) command(in io.Reader) *exec.Cmd {
	cmd := exec.CommandContext(s.ctx, "bash", s.wrapper) //nolint:gosec // the wrapper of this repository, in a test
	cmd.Env = append(os.Environ(), "APPROK_WRAPPER_BASE="+s.Base, "APPROK_WRAPPER_KILL_GRACE=1", "APPROK_WRAPPER_MAX_SECONDS=60")
	cmd.Stdin = in
	return cmd
}

func (s *Server) run(in io.Reader, ch ssh.Channel) int {
	cmd := s.command(nil)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 254
	}
	cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
	if err := cmd.Start(); err != nil {
		return 254
	}
	go func() { _, _ = io.Copy(stdin, in); _ = stdin.Close() }()
	if err := cmd.Wait(); err != nil && cmd.ProcessState.ExitCode() < 0 {
		return 254
	}
	return cmd.ProcessState.ExitCode()
}
