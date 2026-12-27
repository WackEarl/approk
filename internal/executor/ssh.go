package executor

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func init() { Register("ssh", newSSH) }

// SSH runs code on a remote host through the forced-command wrapper
// (contrib/approk-wrapper.sh). Code travels over stdin, never through a
// shared directory.
type SSH struct {
	alias   string
	addr    string
	command string
	cfg     *ssh.ClientConfig
	grace   time.Duration
	// isolation describes where and as whom code runs; see Isolation.
	isolation string
}

// Isolation implements Isolator. It names what the code of a part runs
// against: the host and port, the user, the wrapper and a fingerprint of the
// known_hosts file (the host keys that are trusted). It is part of the
// binding hash, so changing the target after an approval makes the approval
// stale. The private key is never part of it, nor its path.
func (s *SSH) Isolation() string { return s.isolation }

func newSSH(alias string, c config.Executor, o Options) (Executor, error) {
	var missing []string
	for k, v := range map[string]string{"host": c.Host, "user": c.User, "key_file": c.KeyFile, "known_hosts": c.KnownHosts, "wrapper": c.Wrapper} {
		if v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("executor %s: missing %s", alias, strings.Join(missing, ", "))
	}
	key, err := os.ReadFile(c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("executor %s: key file: %w", alias, err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("executor %s: key file: %w", alias, err)
	}
	hostKeys, err := knownhosts.New(c.KnownHosts)
	if err != nil {
		return nil, fmt.Errorf("executor %s: known_hosts: %w", alias, err)
	}
	known, err := os.ReadFile(c.KnownHosts)
	if err != nil {
		return nil, fmt.Errorf("executor %s: known_hosts: %w", alias, err)
	}
	port := c.Port
	if port == 0 {
		port = 22
	}
	sum := sha256.Sum256(known)
	timeout := c.ConnectTimeout.D()
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	g := o.KillGrace
	if g <= 0 {
		g = 10 * time.Second
	}
	return &SSH{
		alias:     alias,
		addr:      net.JoinHostPort(c.Host, strconv.Itoa(port)),
		command:   c.Wrapper,
		grace:     g,
		isolation: fmt.Sprintf("ssh as %s@%s, wrapper %s, known_hosts %s", c.User, net.JoinHostPort(c.Host, strconv.Itoa(port)), c.Wrapper, hex.EncodeToString(sum[:6])),
		cfg: &ssh.ClientConfig{
			User:            c.User,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: explainHostKey(hostKeys),
			// Offer only the host key types that known_hosts has for this
			// host (like OpenSSH). Otherwise the server may pick a type that
			// is not in the file, and the check fails with "key mismatch".
			HostKeyAlgorithms: hostKeyAlgorithms(hostKeys, known, net.JoinHostPort(c.Host, strconv.Itoa(port))),
			Timeout:           timeout,
		},
	}, nil
}

// hostKeyAlgorithms returns the host key algorithms to offer for addr
// (host:port), derived from the lines of known_hosts that match it, in file
// order. x/crypto has no public way to list them, so the callback is asked
// once with a throw-away key: for a host with lines it answers with a
// *knownhosts.KeyError whose Want lists them all (the throw-away key is never
// among them, so it is never accepted). The result is nil when there is
// nothing usable (unknown host, only unsupported types), and also when a
// @cert-authority line matches the host: Want lists those lines too (the
// public API does not say which they are, so known, the file content, is
// read for the line numbers in Want), and a host that may present a
// certificate needs the certificate algorithms in the default list.
func hostKeyAlgorithms(cb ssh.HostKeyCallback, known []byte, addr string) []string {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}
	probe, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil
	}
	// The remote address only matters when addr is empty.
	err = cb(addr, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22}, probe.PublicKey())
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		return nil
	}
	lines := strings.Split(string(known), "\n")
	types := make([]string, 0, len(keyErr.Want))
	for _, k := range keyErr.Want {
		if k.Line >= 1 && k.Line <= len(lines) && strings.HasPrefix(strings.TrimSpace(lines[k.Line-1]), "@cert-authority") {
			return nil
		}
		types = append(types, k.Key.Type())
	}
	return algorithmsForKeyTypes(types)
}

// algorithmsForKeyTypes maps known_hosts key types to the algorithms a client
// offers for them: ssh-rsa keys sign with rsa-sha2-512/256 (never the SHA-1
// ssh-rsa), the other types use their own name. Certificate types and
// anything the library does not support are left out. Order is kept, no
// duplicates; nil when nothing is left.
func algorithmsForKeyTypes(types []string) []string {
	supported := map[string]bool{}
	for _, a := range ssh.SupportedAlgorithms().HostKeys {
		supported[a] = true
	}
	var out []string
	seen := map[string]bool{}
	add := func(a string) {
		if supported[a] && !seen[a] && !strings.Contains(a, "-cert-") {
			seen[a] = true
			out = append(out, a)
		}
	}
	for _, t := range types {
		if t == ssh.KeyAlgoRSA {
			add(ssh.KeyAlgoRSASHA512)
			add(ssh.KeyAlgoRSASHA256)
			continue
		}
		add(t)
	}
	return out
}

// hostKeyError is the error of a host key that known_hosts does not accept.
// It says what to do and wraps the *knownhosts.KeyError, so errors.As still
// finds it.
type hostKeyError struct {
	msg string
	err *knownhosts.KeyError
}

func (e *hostKeyError) Error() string { return e.msg }
func (e *hostKeyError) Unwrap() error { return e.err }

// explainHostKey wraps a known_hosts callback so that a key error reads as an
// instruction. Only the type and the SHA256 fingerprint of the presented key
// appear in the message.
func explainHostKey(cb ssh.HostKeyCallback) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := cb(hostname, remote, key)
		var keyErr *knownhosts.KeyError
		if err == nil || !errors.As(err, &keyErr) {
			return err
		}
		host, port := hostname, "22"
		if h, p, splitErr := net.SplitHostPort(hostname); splitErr == nil {
			host, port = h, p
		}
		keyscan := "ssh-keyscan -p " + port + " " + host
		if len(keyErr.Want) == 0 {
			return &hostKeyError{err: keyErr, msg: fmt.Sprintf("no host key for %s in known_hosts; add it with %s and restart approk (known_hosts is read at start only).", hostname, keyscan)}
		}
		var have []string
		seen := map[string]bool{}
		for _, k := range keyErr.Want {
			if t := k.Key.Type(); !seen[t] {
				seen[t] = true
				have = append(have, t)
			}
		}
		return &hostKeyError{err: keyErr, msg: fmt.Sprintf("host key mismatch for %s: the server presented a %s key (%s) that is not in known_hosts (known_hosts has: %s). If the host key really changed, replace the entry (%s), then restart approk; otherwise this may be an attack.", hostname, key.Type(), ssh.FingerprintSHA256(key), strings.Join(have, ", "), keyscan)}
	}
}

// sshClient is a client that knows whether its connection is closed.
type sshClient struct {
	*ssh.Client
	closed atomic.Bool
}

func newSSHClient(c *ssh.Client) *sshClient {
	sc := &sshClient{Client: c}
	go func() { // ends with the connection
		_ = c.Wait()
		sc.closed.Store(true)
	}()
	return sc
}

// Close closes the connection. closed is set first, so that whoever saw a
// request fail because of this Close also sees the client as closed.
func (c *sshClient) Close() error {
	c.closed.Store(true)
	return c.Client.Close()
}

func (s *SSH) dial(ctx context.Context) (*sshClient, error) {
	d := net.Dialer{Timeout: s.cfg.Timeout}
	conn, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, fmt.Errorf("executor %s: %w", s.alias, err)
	}
	// ClientConfig.Timeout only covers the TCP connect. Bound the handshake
	// too, so a target that never sends an SSH banner cannot hang the run.
	// A context that ends first, by cancel or by its deadline, closes the
	// connection: that is the only way to interrupt the handshake. The
	// deadline stays the connect timeout, so a socket timeout is never
	// reported before the context itself is done.
	if s.cfg.Timeout > 0 {
		if err := conn.SetDeadline(time.Now().Add(s.cfg.Timeout)); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("executor %s: %w", s.alias, err)
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(conn, s.addr, s.cfg)
	if !stop() && ctx.Err() != nil {
		if err == nil {
			_ = c.Close()
		} else {
			_ = conn.Close()
		}
		return nil, fmt.Errorf("executor %s: handshake: %w", s.alias, context.Cause(ctx))
	}
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("executor %s: %w", s.alias, err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("executor %s: %w", s.alias, err)
	}
	return newSSHClient(ssh.NewClient(c, chans, reqs)), nil
}

// header is one wrapper request.
type header struct {
	mode, run, part, lang, name string
	env                         map[string]string
	body                        []byte
}

func (h header) encode() []byte {
	var b bytes.Buffer
	b.WriteString("APPROK 1\n")
	fmt.Fprintf(&b, "mode %s\nrun %s\n", h.mode, h.run)
	if h.part != "" {
		fmt.Fprintf(&b, "part %s\n", h.part)
	}
	if h.lang != "" {
		fmt.Fprintf(&b, "lang %s\n", h.lang)
	}
	if h.name != "" {
		fmt.Fprintf(&b, "name %s\n", h.name)
	}
	keys := make([]string, 0, len(h.env))
	for k := range h.env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "env %s %s\n", k, base64.StdEncoding.EncodeToString([]byte(h.env[k])))
	}
	fmt.Fprintf(&b, "length %d\n\n", len(h.body))
	b.Write(h.body)
	return b.Bytes()
}

// call runs one wrapper request and returns stdout and the exit status.
// When ctx ends first, the client connection is closed: that is the only way
// to stop a request to a target that no longer answers (there is no
// deadline on the connection after the handshake). The client is unusable
// afterwards and the error wraps the context's error.
func call(ctx context.Context, client *sshClient, command string, h header, stdout *limitWriter) (int, string, error) {
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	canceled := func(err error) error {
		if !stop() && ctx.Err() != nil {
			_ = client.Close() // the AfterFunc may not have come to it yet
			return fmt.Errorf("wrapper %s: %w", h.mode, context.Cause(ctx))
		}
		return err
	}
	sess, err := client.NewSession()
	if err != nil {
		_ = client.Close() // lost, or of no use
		return 0, "", canceled(err)
	}
	defer sess.Close()
	var stderr bytes.Buffer
	sess.Stdin = bytes.NewReader(h.encode())
	stdout.onLimit = func() { _ = sess.Close() }
	sess.Stdout = stdout
	sess.Stderr = &limitWriter{max: 64 << 10, discard: true, w: &stderr}
	err = sess.Run(command)
	if err := canceled(nil); err != nil {
		return 0, "", err
	}
	if ee, ok := errors.AsType[*ssh.ExitError](err); ok {
		return ee.ExitStatus(), strings.TrimSpace(stderr.String()), nil
	}
	if err != nil && !stdout.over {
		_ = client.Close() // no exit status: the connection was lost
	}
	return 0, strings.TrimSpace(stderr.String()), err
}

// answerLimit caps the stdout of wrapper requests other than get, which
// answer with a path, a status line or nothing.
const answerLimit = 64 << 10

// wrapperError is the answer of the wrapper to a request that failed.
type wrapperError struct {
	mode   string
	code   int
	stderr string
}

func (e *wrapperError) Error() string {
	return fmt.Sprintf("wrapper %s failed (%d): %s", e.mode, e.code, e.stderr)
}

// noOutput reports whether the wrapper answered a get request with one of its
// messages for an output that is not there for good. When it cannot read the
// size of the file, it says "output too large" as well, after the error
// message of its test command "[": that is not such an answer.
func (e *wrapperError) noOutput() bool {
	if e.code != 254 || strings.Contains(e.stderr, " [: ") {
		return false
	}
	for line := range strings.Lines(e.stderr) {
		msg, ok := strings.CutPrefix(strings.TrimSpace(line), "approk-wrapper: ")
		if ok && (msg == "missing output" || msg == "output too large" || strings.HasPrefix(msg, "symlink refused: ")) {
			return true
		}
	}
	return false
}

// callOK runs a wrapper request that must succeed and returns its stdout.
// stdout is capped while it is read: at limit+1 bytes the request is ended
// and errLimit returned.
func callOK(ctx context.Context, client *sshClient, command string, h header, limit int) ([]byte, error) {
	var out bytes.Buffer
	lw := &limitWriter{w: &out, max: max(limit, 0)}
	code, stderr, err := call(ctx, client, command, h, lw)
	if lw.over {
		return nil, errLimit
	}
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, &wrapperError{mode: h.mode, code: code, stderr: stderr}
	}
	return out.Bytes(), nil
}

var errLimit = errors.New("output over the limit")

// limitWriter passes at most max bytes to w. On the first byte over the
// limit it sets over and calls onLimit (which ends the ssh session), or,
// with discard, silently drops the rest.
type limitWriter struct {
	w       io.Writer
	max     int
	n       int
	over    bool
	discard bool
	onLimit func()
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.over {
		return len(p), nil
	}
	if l.n+len(p) > l.max {
		keep := l.max - l.n
		l.n = l.max
		if l.discard {
			_, err := l.w.Write(p[:keep])
			l.over = true
			return len(p), err
		}
		l.over = true
		if l.onLimit != nil {
			l.onLimit()
		}
		return 0, errLimit
	}
	l.n += len(p)
	return l.w.Write(p)
}

// Prepare implements Executor.
func (s *SSH) Prepare(ctx context.Context, runID string) (Session, error) {
	if !ValidName(runID) {
		return nil, errors.New("invalid run id")
	}
	client, err := s.dial(ctx)
	if err != nil {
		return nil, err
	}
	out, err := callOK(ctx, client, s.command, header{mode: "prepare", run: runID}, answerLimit)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("executor %s: %w", s.alias, err)
	}
	return &sshSession{s: s, client: client, run: runID, wd: strings.TrimSpace(string(out))}, nil
}

// Status implements Executor.
func (s *SSH) Status(ctx context.Context, runID string) (bool, string, error) {
	if !ValidName(runID) {
		return false, "", errors.New("invalid run id")
	}
	client, err := s.dial(ctx)
	if err != nil {
		return false, "", err
	}
	defer client.Close()
	out, err := callOK(ctx, client, s.command, header{mode: "status", run: runID}, answerLimit)
	if err != nil {
		return false, "", err
	}
	detail := strings.TrimSpace(string(out))
	return strings.HasPrefix(detail, "running:"), detail, nil
}

type sshSession struct {
	s      *SSH
	client *sshClient
	run    string
	wd     string
	mu     sync.Mutex
}

// CanRestartApprok implements SelfRestarter: the wrapper runs the code in its
// own session, so it survives approk.
func (*SSH) CanRestartApprok() bool { return true }

func (ss *sshSession) Workdir() string { return ss.wd }

// Disconnected implements Disconnecter.
func (ss *sshSession) Disconnected() bool { return ss.client.closed.Load() }

func (ss *sshSession) Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error) {
	if err := checkRequest(req); err != nil {
		return ExecResult{}, err
	}
	if _, _, err := Interpreter(req.Language); err != nil {
		return ExecResult{}, err
	}
	// One deadline for the whole step, also for opening the session.
	var timeout <-chan time.Time
	if req.Timeout > 0 {
		t := time.NewTimer(req.Timeout)
		defer t.Stop()
		timeout = t.C
	}
	h := header{mode: string(req.Mode), run: ss.run, part: req.Key(), lang: req.Language, env: req.Env, body: []byte(req.Code)}
	sess, res, err := ss.start(ctx, h, log, timeout)
	if sess == nil {
		return res, err
	}
	defer sess.Close()
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	if !res.TimedOut && !res.Canceled {
		select {
		case err = <-done:
		case <-timeout:
			res.TimedOut = true
		case <-ctx.Done():
			res.Canceled = true
		}
	}
	if res.Canceled && req.Restarts && errors.Is(context.Cause(ctx), ErrShutdown) {
		// The code restarts approk, which is what stops it now: it runs
		// on in its own session on the target (the wrapper keeps its
		// output in a file) and must not be killed. The deferred
		// sess.Close ends only the connection.
		res.Detached = true
		res.ExitCode = -1
		return res, nil
	}
	if res.TimedOut || res.Canceled {
		var ended bool
		ended, err = ss.kill(req.Key(), done)
		res.EndUnconfirmed = !ended
	}
	var ee *ssh.ExitError
	var missing *ssh.ExitMissingError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitStatus()
	case errors.As(err, &missing):
		_ = ss.client.Close() // the connection was lost
		res.ExitCode = -1
	default:
		if !res.TimedOut && !res.Canceled {
			return res, err
		}
	}
	if (res.TimedOut || res.Canceled) && res.ExitCode == 0 {
		res.ExitCode = -1
	}
	return res, nil
}

// start opens a session and starts the wrapper in it, which then reads h.
// x/crypto takes no context for either step, so they run in a goroutine. When
// the timeout or ctx ends first, res says so, and the connection is closed to
// end the goroutine; the session is nil then. It is only not nil together with
// TimedOut or Canceled when the start won the race: the script has to be
// killed then.
func (ss *sshSession) start(ctx context.Context, h header, log io.Writer, timeout <-chan time.Time) (sess *ssh.Session, res ExecResult, err error) {
	type started struct {
		sess *ssh.Session
		err  error
	}
	ch := make(chan started, 1)
	go func() {
		sess, err := ss.client.NewSession()
		if err != nil {
			ch <- started{nil, err}
			return
		}
		sess.Stdin = bytes.NewReader(h.encode())
		sess.Stdout, sess.Stderr = log, log
		if err := sess.Start(ss.s.command); err != nil {
			_ = sess.Close()
			ch <- started{nil, err}
			return
		}
		ch <- started{sess, nil}
	}()
	select {
	case st := <-ch:
		if st.err != nil {
			_ = ss.client.Close() // lost, or of no use
		}
		return st.sess, res, st.err
	case <-timeout:
		res.TimedOut = true
	case <-ctx.Done():
		res.Canceled = true
	}
	res.ExitCode = -1
	select {
	case st := <-ch:
		if st.sess != nil {
			res.ExitCode = 0 // not known yet
			return st.sess, res, nil
		}
	default:
		_ = ss.client.Close()
		if st := <-ch; st.sess != nil {
			// Started while the connection was closed: the target may have
			// the script, and there is no way left to kill it.
			_ = st.sess.Close()
			res.EndUnconfirmed = true
		}
	}
	return nil, res, nil
}

// kill asks the wrapper to terminate the remote process group (SIGTERM,
// then SIGKILL after the wrapper's grace period), then waits for the exec
// session to end. Both steps together take at most the grace period plus
// 5 s; when the target does not answer in time, the connection is closed,
// which also ends the exec session. ended reports whether the target
// confirmed the end: by the exit status of the exec session, or by its answer
// to the kill. Without that the script may still run, for example when the
// connection was lost.
func (ss *sshSession) kill(key string, done <-chan error) (ended bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), ss.s.grace+5*time.Second)
	defer cancel()
	_, killErr := callOK(ctx, ss.client, ss.s.command, header{mode: "kill", run: ss.run, name: key}, answerLimit)
	select {
	case err = <-done:
		_, exited := errors.AsType[*ssh.ExitError](err)
		return err == nil || exited || killErr == nil, err
	case <-ctx.Done():
		_ = ss.client.Close()
		return false, errors.New("remote process did not stop")
	}
}

func (ss *sshSession) Put(ctx context.Context, name string, data []byte) error {
	if _, _, err := SplitPath(name, "in", "files"); err != nil {
		return err
	}
	_, err := callOK(ctx, ss.client, ss.s.command, header{mode: "put", run: ss.run, name: name, body: data}, answerLimit)
	return err
}

// Get reads an output file. The size limit applies while reading: at
// limit+1 bytes the request is ended.
func (ss *sshSession) Get(ctx context.Context, name string, limit int) ([]byte, error) {
	if _, _, err := SplitPath(name, "out"); err != nil {
		return nil, err
	}
	out, err := callOK(ctx, ss.client, ss.s.command, header{mode: "get", run: ss.run, name: name}, limit)
	if errors.Is(err, errLimit) {
		return nil, &unavailableError{fmt.Errorf("%s exceeds %d bytes", name, limit)}
	}
	if we, ok := errors.AsType[*wrapperError](err); ok && we.noOutput() {
		return nil, &unavailableError{err}
	}
	return out, err
}

func (ss *sshSession) Close(ctx context.Context, remove bool) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	var err error
	if remove {
		_, err = callOK(ctx, ss.client, ss.s.command, header{mode: "cleanup", run: ss.run}, answerLimit)
	}
	if cerr := ss.client.Close(); err == nil && cerr != nil && !errors.Is(cerr, net.ErrClosed) {
		err = cerr
	}
	if remove && err != nil && ctx.Err() == nil {
		// An earlier request that ended with its context closed the
		// connection. Remove the remote work directory over a new one.
		err = ss.cleanupAgain(ctx, err)
	}
	return err
}

// cleanupAgain removes the remote work directory over a new connection.
// When that fails too, the error is earlier, wrapped in
// ErrWorkdirNotRemoved so the caller can schedule a later cleanup.
func (ss *sshSession) cleanupAgain(ctx context.Context, earlier error) error {
	client, err := ss.s.dial(ctx)
	if err == nil {
		defer client.Close()
		_, err = callOK(ctx, client, ss.s.command, header{mode: "cleanup", run: ss.run}, answerLimit)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWorkdirNotRemoved, earlier)
	}
	return nil
}
