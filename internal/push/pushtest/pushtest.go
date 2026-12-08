// Package pushtest is a fake browser and push service for tests. A Device
// has the keys of a push subscription and decrypts what it receives with its
// own implementation of the receiving side of RFC 8291 (aes128gcm, RFC 8188),
// independent of the sending library. A Server is a push service over TLS
// that hands every decrypted message to the test.
package pushtest

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Device is the browser side of a push subscription.
type Device struct {
	priv *ecdh.PrivateKey
	auth []byte
	Path string
}

// NewDevice creates the keys of a subscription served under path.
func NewDevice(tb testing.TB, path string) *Device {
	tb.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		tb.Fatal(err)
	}
	return &Device{priv: priv, auth: auth, Path: path}
}

// P256dh is keys.p256dh of the subscription (base64url).
func (d *Device) P256dh() string {
	return base64.RawURLEncoding.EncodeToString(d.priv.PublicKey().Bytes())
}

// Auth is keys.auth of the subscription (base64url).
func (d *Device) Auth() string { return base64.RawURLEncoding.EncodeToString(d.auth) }

// Decrypt decrypts a push message body.
func (d *Device) Decrypt(body []byte) ([]byte, error) {
	if len(body) < 16+4+1 {
		return nil, fmt.Errorf("body too short: %d", len(body))
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if len(body) < 21+idlen || len(body) > int(rs) {
		return nil, fmt.Errorf("bad header: len %d rs %d idlen %d", len(body), rs, idlen)
	}
	asPub, ciphertext := body[21:21+idlen], body[21+idlen:]
	pub, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		return nil, err
	}
	secret, err := d.priv.ECDH(pub)
	if err != nil {
		return nil, err
	}
	prkKey, err := hkdf.Extract(sha256.New, secret, d.auth)
	if err != nil {
		return nil, err
	}
	keyInfo := append(append([]byte("WebPush: info\x00"), d.priv.PublicKey().Bytes()...), asPub...)
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher([]byte(cek))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, []byte(nonce), ciphertext, nil)
	if err != nil {
		return nil, err
	}
	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		return nil, errors.New("missing padding delimiter")
	}
	return plain[:len(plain)-1], nil
}

// Received is one decrypted message.
type Received struct {
	Path    string
	Raw     []byte
	Header  http.Header
	BodyLen int
}

// Server is a push service. Devices are registered with Add.
type Server struct {
	t       testing.TB
	srv     *httptest.Server
	devices map[string]*Device
	got     chan Received
	// Hits counts every request, answered or not.
	Hits atomic.Int32
	// Status, when set, answers request number n (1-based) for path; a code
	// below 300 delivers normally.
	Status func(path string, n int) (code int, retryAfter string)
	mu     sync.Mutex
	perDev map[string]int
}

// NewServer starts a push service over TLS.
func NewServer(tb testing.TB) *Server {
	tb.Helper()
	s := &Server{t: tb, devices: map[string]*Device{}, got: make(chan Received, 50), perDev: map[string]int{}}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.handle))
	s.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.srv.StartTLS()
	tb.Cleanup(s.srv.Close)
	return s
}

// URL is the origin of the service (the aud of the VAPID token).
func (s *Server) URL() string { return s.srv.URL }

// Certificate is the certificate of the service, for a client that talks to
// several fake push services.
func (s *Server) Certificate() *x509.Certificate { return s.srv.Certificate() }

// Client trusts the certificate of the service and reaches loopback.
func (s *Server) Client() *http.Client { return s.srv.Client() }

// Add creates a device and returns it with its endpoint URL.
func (s *Server) Add(path string) (*Device, string) {
	d := NewDevice(s.t, path)
	s.mu.Lock()
	s.devices[path] = d
	s.mu.Unlock()
	return d, s.srv.URL + path
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	s.Hits.Add(1)
	s.mu.Lock()
	s.perDev[r.URL.Path]++
	n := s.perDev[r.URL.Path]
	d, ok := s.devices[r.URL.Path]
	s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if s.Status != nil {
		if code, ra := s.Status(r.URL.Path, n); code >= 300 {
			if ra != "" {
				w.Header().Set("Retry-After", ra)
			}
			w.WriteHeader(code)
			return
		}
	}
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	plain, err := d.Decrypt(body)
	if err != nil {
		s.t.Errorf("decrypt: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.got <- Received{Path: r.URL.Path, Raw: plain, Header: r.Header.Clone(), BodyLen: len(body)}
	w.WriteHeader(http.StatusCreated)
}

// Wait returns the next message or fails the test.
func (s *Server) Wait(tb testing.TB) Received {
	tb.Helper()
	select {
	case r := <-s.got:
		return r
	case <-time.After(5 * time.Second):
		tb.Fatal("no push arrived")
		return Received{}
	}
}

// ExpectNone fails the test when a message arrives within a short time.
func (s *Server) ExpectNone(tb testing.TB) {
	tb.Helper()
	select {
	case r := <-s.got:
		tb.Fatalf("unexpected push to %s: %s", r.Path, r.Raw)
	case <-time.After(150 * time.Millisecond):
	}
}
