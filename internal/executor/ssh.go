package executor

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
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
}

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
	port := c.Port
	if port == 0 {
		port = 22
	}
	timeout := c.ConnectTimeout.D()
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	g := o.KillGrace
	if g <= 0 {
		g = 10 * time.Second
	}
	return &SSH{
		alias:   alias,
		addr:    net.JoinHostPort(c.Host, strconv.Itoa(port)),
		command: c.Wrapper,
		grace:   g,
		cfg: &ssh.ClientConfig{
			User:            c.User,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: hostKeys,
			Timeout:         timeout,
		},
	}, nil
}

func (s *SSH) dial(ctx context.Context) (*ssh.Client, error) {
	d := net.Dialer{Timeout: s.cfg.Timeout}
	conn, err := d.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return nil, fmt.Errorf("executor %s: %w", s.alias, err)
	}
	// ClientConfig.Timeout only covers the TCP connect. Bound the handshake
	// too, so a target that never sends an SSH banner cannot hang the run.
	if s.cfg.Timeout > 0 {
		if err := conn.SetDeadline(time.Now().Add(s.cfg.Timeout)); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("executor %s: %w", s.alias, err)
		}
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, s.addr, s.cfg)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("executor %s: %w", s.alias, err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("executor %s: %w", s.alias, err)
	}
	return ssh.NewClient(c, chans, reqs), nil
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
func call(client *ssh.Client, command string, h header, stdout io.Writer) (int, string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return 0, "", err
	}
	defer sess.Close()
	var stderr bytes.Buffer
	sess.Stdin = bytes.NewReader(h.encode())
	sess.Stdout = stdout
	sess.Stderr = &stderr
	err = sess.Run(command)
	if ee, ok := errors.AsType[*ssh.ExitError](err); ok {
		return ee.ExitStatus(), strings.TrimSpace(stderr.String()), nil
	}
	return 0, strings.TrimSpace(stderr.String()), err
}

func callOK(client *ssh.Client, command string, h header) ([]byte, error) {
	var out bytes.Buffer
	code, stderr, err := call(client, command, h, &out)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("wrapper %s failed (%d): %s", h.mode, code, stderr)
	}
	return out.Bytes(), nil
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
	out, err := callOK(client, s.command, header{mode: "prepare", run: runID})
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
	out, err := callOK(client, s.command, header{mode: "status", run: runID})
	if err != nil {
		return false, "", err
	}
	detail := strings.TrimSpace(string(out))
	return strings.HasPrefix(detail, "running:"), detail, nil
}

type sshSession struct {
	s      *SSH
	client *ssh.Client
	run    string
	wd     string
	mu     sync.Mutex
}

func (ss *sshSession) Workdir() string { return ss.wd }

func (ss *sshSession) Exec(ctx context.Context, req ExecRequest, log io.Writer) (ExecResult, error) {
	if err := checkRequest(req); err != nil {
		return ExecResult{}, err
	}
	if _, _, err := Interpreter(req.Language); err != nil {
		return ExecResult{}, err
	}
	sess, err := ss.client.NewSession()
	if err != nil {
		return ExecResult{}, err
	}
	defer sess.Close()
	h := header{mode: string(req.Mode), run: ss.run, part: req.Key(), lang: req.Language, env: req.Env, body: []byte(req.Code)}
	sess.Stdin = bytes.NewReader(h.encode())
	sess.Stdout, sess.Stderr = log, log
	if err := sess.Start(ss.s.command); err != nil {
		return ExecResult{}, err
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	var timeout <-chan time.Time
	if req.Timeout > 0 {
		t := time.NewTimer(req.Timeout)
		defer t.Stop()
		timeout = t.C
	}
	var res ExecResult
	select {
	case err = <-done:
	case <-timeout:
		res.TimedOut = true
		err = ss.kill(req.Key(), done)
	case <-ctx.Done():
		res.Canceled = true
		err = ss.kill(req.Key(), done)
	}
	var ee *ssh.ExitError
	var missing *ssh.ExitMissingError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitStatus()
	case errors.As(err, &missing):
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

// kill asks the wrapper to terminate the remote process group (SIGTERM,
// then SIGKILL after the wrapper's grace period), then waits for the exec
// session to end.
func (ss *sshSession) kill(key string, done <-chan error) error {
	_, _ = callOK(ss.client, ss.s.command, header{mode: "kill", run: ss.run, name: key})
	select {
	case err := <-done:
		return err
	case <-time.After(ss.s.grace + 5*time.Second):
		return errors.New("remote process did not stop")
	}
}

func (ss *sshSession) Put(_ context.Context, name string, data []byte) error {
	if _, _, err := SplitPath(name, "in", "files"); err != nil {
		return err
	}
	_, err := callOK(ss.client, ss.s.command, header{mode: "put", run: ss.run, name: name, body: data})
	return err
}

func (ss *sshSession) Get(_ context.Context, name string, limit int) ([]byte, error) {
	if _, _, err := SplitPath(name, "out"); err != nil {
		return nil, err
	}
	out, err := callOK(ss.client, ss.s.command, header{mode: "get", run: ss.run, name: name})
	if err != nil {
		return nil, err
	}
	if len(out) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return out, nil
}

func (ss *sshSession) Close(_ context.Context, remove bool) error {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	var err error
	if remove {
		_, err = callOK(ss.client, ss.s.command, header{mode: "cleanup", run: ss.run})
	}
	if cerr := ss.client.Close(); err == nil && cerr != nil && !errors.Is(cerr, net.ErrClosed) {
		err = cerr
	}
	return err
}
