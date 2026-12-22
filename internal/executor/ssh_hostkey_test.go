package executor

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// hostKeyServer is an in-process SSH server (no sshd needed) that owns three
// host keys, like a real host: ed25519, ecdsa P-256 and rsa 2048.
type hostKeyServer struct {
	addr    string
	host    string
	port    int
	signers map[string]ssh.Signer // by key type
}

func newHostKeyServer(t *testing.T) *hostKeyServer {
	t.Helper()
	srv := &hostKeyServer{signers: map[string]ssh.Signer{}}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	add := func(key any) {
		t.Helper()
		s, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		cfg.AddHostKey(s)
		srv.signers[s.PublicKey().Type()] = s
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	add(edKey)
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	add(ecKey)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	add(rsaKey)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer sc.Close()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(ssh.Prohibited, "no channels")
				}
			}()
		}
	}()
	srv.addr = ln.Addr().String()
	srv.host = "127.0.0.1"
	srv.port = ln.Addr().(*net.TCPAddr).Port
	return srv
}

// line is the known_hosts line of one host key of the server.
func (s *hostKeyServer) line(t *testing.T, keyType string) string {
	t.Helper()
	signer, ok := s.signers[keyType]
	if !ok {
		t.Fatalf("no host key of type %s", keyType)
	}
	return knownhosts.Line([]string{knownhosts.Normalize(s.addr)}, signer.PublicKey()) + "\n"
}

// sshExecutor builds the ssh executor for the server with the given known_hosts.
func (s *hostKeyServer) sshExecutor(t *testing.T, knownHosts string) *SSH {
	t.Helper()
	dir := t.TempDir()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "id")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	khFile := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(khFile, []byte(knownHosts), 0o600); err != nil {
		t.Fatal(err)
	}
	ex, err := New("h", config.Executor{Type: "ssh", Host: s.host, Port: s.port, User: "approk", KeyFile: keyFile, KnownHosts: khFile, Wrapper: "/usr/local/bin/approk-wrapper"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return ex.(*SSH)
}

func dialOnce(t *testing.T, ex *SSH) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := ex.dial(ctx)
	if err == nil {
		_ = c.Close()
	}
	return err
}

// The client must only offer host key types that known_hosts has for the host.
// With ed25519 alone in known_hosts and a server that owns ed25519, ecdsa and
// rsa, the Go default order picks ecdsa, and the check fails with "key
// mismatch" although the key is right.
func TestSSHHostKeyOnlyTheKnownTypeIsOffered(t *testing.T) {
	srv := newHostKeyServer(t)
	for _, keyType := range []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoRSA} {
		t.Run(keyType, func(t *testing.T) {
			ex := srv.sshExecutor(t, srv.line(t, keyType))
			if err := dialOnce(t, ex); err != nil {
				t.Fatalf("dial with only the %s key in known_hosts: %v", keyType, err)
			}
		})
	}
}

// Two lines of different types: either may be used.
func TestSSHHostKeyTwoTypesInKnownHosts(t *testing.T) {
	srv := newHostKeyServer(t)
	ex := srv.sshExecutor(t, srv.line(t, ssh.KeyAlgoED25519)+srv.line(t, ssh.KeyAlgoRSA))
	if err := dialOnce(t, ex); err != nil {
		t.Fatal(err)
	}
}

// A different key of the same type is a real mismatch. The error is still a
// *knownhosts.KeyError and says what to do.
func TestSSHHostKeyChangedKeyIsReported(t *testing.T) {
	srv := newHostKeyServer(t)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	otherPub, err := ssh.NewPublicKey(other)
	if err != nil {
		t.Fatal(err)
	}
	line := knownhosts.Line([]string{knownhosts.Normalize(srv.addr)}, otherPub) + "\n"
	err = dialOnce(t, srv.sshExecutor(t, line))
	if err == nil {
		t.Fatal("dial succeeded with a foreign host key in known_hosts")
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		t.Fatalf("error %v does not wrap *knownhosts.KeyError", err)
	}
	if len(keyErr.Want) != 1 {
		t.Errorf("len(Want) = %d, want 1", len(keyErr.Want))
	}
	msg := err.Error()
	for _, want := range []string{
		"host key mismatch for " + srv.addr,
		"the server presented a ssh-ed25519 key (SHA256:",
		"known_hosts has: ssh-ed25519",
		"ssh-keyscan -p " + strconv.Itoa(srv.port) + " " + srv.host,
		"restart approk",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not contain %q", msg, want)
		}
	}
}

// A host that is not in known_hosts at all: the default algorithms stay, and
// the message says how to add the host.
func TestSSHHostKeyUnknownHostIsReported(t *testing.T) {
	srv := newHostKeyServer(t)
	pub := srv.signers[ssh.KeyAlgoED25519].PublicKey()
	line := knownhosts.Line([]string{knownhosts.Normalize("other.example:22")}, pub) + "\n"
	ex := srv.sshExecutor(t, line)
	if got := ex.cfg.HostKeyAlgorithms; got != nil {
		t.Errorf("HostKeyAlgorithms = %v for an unknown host, want the default (nil)", got)
	}
	err := dialOnce(t, ex)
	if err == nil {
		t.Fatal("dial succeeded for a host that is not in known_hosts")
	}
	var keyErr *knownhosts.KeyError
	if !errors.As(err, &keyErr) {
		t.Fatalf("error %v does not wrap *knownhosts.KeyError", err)
	}
	if len(keyErr.Want) != 0 {
		t.Errorf("len(Want) = %d, want 0", len(keyErr.Want))
	}
	msg := err.Error()
	for _, want := range []string{"no host key for " + srv.addr + " in known_hosts", "ssh-keyscan -p " + strconv.Itoa(srv.port) + " " + srv.host, "read at start only"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not contain %q", msg, want)
		}
	}
}

// The algorithms come from the lines of known_hosts for the host, in file
// order and without duplicates; a host without a plain line gets nil.
func TestSSHHostKeyAlgorithmsFromKnownHosts(t *testing.T) {
	srv := newHostKeyServer(t)
	ed := srv.line(t, ssh.KeyAlgoED25519)
	rsaLine := srv.line(t, ssh.KeyAlgoRSA)
	ec := srv.line(t, ssh.KeyAlgoECDSA256)
	cases := []struct {
		name  string
		lines string
		want  []string
	}{
		{"ed25519", ed, []string{"ssh-ed25519"}},
		{"file order", rsaLine + ed, []string{"rsa-sha2-512", "rsa-sha2-256", "ssh-ed25519"}},
		{"duplicate line", ed + ec + ed, []string{"ssh-ed25519", "ecdsa-sha2-nistp256"}},
		{"other host only", knownhosts.Line([]string{"other.example"}, srv.signers[ssh.KeyAlgoED25519].PublicKey()) + "\n", nil},
		{"empty file", "# nothing\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "known_hosts")
			if err := os.WriteFile(p, []byte(c.lines), 0o600); err != nil {
				t.Fatal(err)
			}
			cb, err := knownhosts.New(p)
			if err != nil {
				t.Skipf("knownhosts.New: %v", err) // a file without a valid line is refused by x/crypto
			}
			if got := hostKeyAlgorithms(cb, []byte(c.lines), srv.addr); !reflect.DeepEqual(got, c.want) {
				t.Errorf("hostKeyAlgorithms = %v, want %v", got, c.want)
			}
		})
	}
}

// A @cert-authority line for the host means it may present a certificate: the
// default algorithms stay, with or without plain lines.
func TestSSHHostKeyAlgorithmsKeepDefaultsWithCertAuthority(t *testing.T) {
	srv := newHostKeyServer(t)
	pub := srv.signers[ssh.KeyAlgoED25519].PublicKey()
	ca := "@cert-authority " + knownhosts.Normalize(srv.addr) + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + "\n"
	for name, content := range map[string]string{"only the authority": ca, "authority and plain line": srv.line(t, ssh.KeyAlgoRSA) + ca} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "known_hosts")
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			cb, err := knownhosts.New(p)
			if err != nil {
				t.Fatal(err)
			}
			if got := hostKeyAlgorithms(cb, []byte(content), srv.addr); got != nil {
				t.Errorf("hostKeyAlgorithms = %v, want nil", got)
			}
		})
	}
}

func TestSSHHostKeyAlgorithmsForKeyTypes(t *testing.T) {
	cases := []struct {
		name  string
		types []string
		want  []string
	}{
		{"ssh-rsa becomes the sha2 variants, never ssh-rsa", []string{"ssh-rsa"}, []string{"rsa-sha2-512", "rsa-sha2-256"}},
		{"ed25519", []string{"ssh-ed25519"}, []string{"ssh-ed25519"}},
		{"ecdsa", []string{"ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521"}, []string{"ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521"}},
		{"order is kept", []string{"ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256"}, []string{"ssh-ed25519", "rsa-sha2-512", "rsa-sha2-256", "ecdsa-sha2-nistp256"}},
		{"duplicates", []string{"ssh-ed25519", "ssh-rsa", "ssh-ed25519", "ssh-rsa"}, []string{"ssh-ed25519", "rsa-sha2-512", "rsa-sha2-256"}},
		{"unsupported type is left out", []string{"ssh-dss", "ssh-ed25519"}, []string{"ssh-ed25519"}},
		{"certificate type is left out", []string{"ssh-ed25519-cert-v01@openssh.com", "ssh-rsa-cert-v01@openssh.com"}, nil},
		{"nothing", nil, nil},
		{"only unsupported", []string{"ssh-dss"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := algorithmsForKeyTypes(c.types); !reflect.DeepEqual(got, c.want) {
				t.Errorf("algorithmsForKeyTypes(%v) = %v, want %v", c.types, got, c.want)
			}
		})
	}
}
