package push

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Keys is the VAPID key pair of the server (RFC 8292). The private half
// never leaves this struct except into the signing library; String and
// GoString hide it so it cannot end up in a log line by accident.
type Keys struct {
	private string // base64url, raw 32 bytes
	public  string // base64url, uncompressed point (the applicationServerKey)
}

// PublicKey returns the public key in the form the browser's
// pushManager.subscribe expects (applicationServerKey, base64url).
func (k *Keys) PublicKey() string { return k.public }

// String never shows key material.
func (k *Keys) String() string { return "push.Keys{public: " + k.public + ", private: hidden}" }

// GoString never shows key material.
func (k *Keys) GoString() string { return k.String() }

// newKeys derives the encodings the push library wants from an ECDSA key.
func newKeys(priv *ecdsa.PrivateKey) (*Keys, error) {
	if priv.Curve != elliptic.P256() {
		return nil, errors.New("the VAPID key must be an ECDSA P-256 key (prime256v1)")
	}
	raw, err := priv.Bytes()
	if err != nil {
		return nil, err
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, err
	}
	return &Keys{
		private: base64.RawURLEncoding.EncodeToString(raw),
		public:  base64.RawURLEncoding.EncodeToString(pub),
	}, nil
}

// ParseKey reads a PEM encoded P-256 private key, PKCS#8 ("PRIVATE KEY") or
// SEC 1 ("EC PRIVATE KEY", what `openssl ecparam -genkey` writes).
func ParseKey(data []byte) (*Keys, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("no PEM block found")
	}
	var priv *ecdsa.PrivateKey
	switch block.Type {
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("cannot parse the PKCS#8 key")
		}
		var ok bool
		if priv, ok = k.(*ecdsa.PrivateKey); !ok {
			return nil, errors.New("the VAPID key must be an ECDSA P-256 key (prime256v1)")
		}
	case "EC PRIVATE KEY":
		k, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("cannot parse the EC key")
		}
		priv = k
	default:
		return nil, fmt.Errorf("unsupported PEM block %q (want PRIVATE KEY or EC PRIVATE KEY)", block.Type)
	}
	return newKeys(priv)
}

// LoadKey reads the key file at path. loose reports a file that other
// users can read (mode & 077 != 0); the caller decides what to do.
func LoadKey(path string) (k *Keys, loose bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	k, err = ParseKey(data)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, false, err
	}
	return k, fi.Mode().Perm()&0o077 != 0, nil
}

// LoadOrCreateKey loads the key at path, or generates one and writes it
// there with mode 0600 when the file does not exist. created reports a new
// key. A key file with looser permissions (our own file) is tightened.
// The file is created atomically: a concurrent start sees either no file
// or the complete key, and never overwrites one.
func LoadOrCreateKey(path string) (k *Keys, created bool, err error) {
	k, loose, err := LoadKey(path)
	switch {
	case err == nil:
		if loose {
			if err := os.Chmod(path, 0o600); err != nil {
				return nil, false, fmt.Errorf("tighten permissions of %s: %w", path, err)
			}
		}
		return k, false, nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, false, err
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, false, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, false, err
	}
	pemData := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := writeNew(path, pemData); err != nil {
		if errors.Is(err, os.ErrExist) { // another start won the race
			k, _, err := LoadKey(path)
			return k, false, err
		}
		return nil, false, err
	}
	k, err = newKeys(priv)
	return k, true, err
}

// writeNew writes data to a new file with mode 0600 without ever exposing a
// partial file at path: it writes a temporary file and links it into place,
// which fails when path exists.
func writeNew(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".vapid-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Link(tmp, path)
}

// ValidateSubscription checks what a browser sends when it subscribes: an
// https endpoint (no credentials, no fragment) and its keys, the P-256
// public key (65 bytes, a point on the curve) and the 16 byte auth secret.
// It returns the keys without base64 padding.
func ValidateSubscription(endpoint, p256dh, auth string) (cleanP256dh, cleanAuth string, err error) {
	u, err := url.Parse(endpoint)
	switch {
	case err != nil || u.Scheme != "https" || u.Hostname() == "":
		return "", "", errors.New("endpoint must be an https:// URL")
	case len(endpoint) > 2048:
		return "", "", errors.New("endpoint is too long")
	case u.User != nil || u.Fragment != "":
		return "", "", errors.New("endpoint must not contain credentials or a fragment")
	}
	cleanP256dh, cleanAuth = strings.TrimRight(p256dh, "="), strings.TrimRight(auth, "=")
	pub, err := base64.RawURLEncoding.DecodeString(cleanP256dh)
	if err != nil {
		return "", "", errors.New("keys.p256dh is not base64url")
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil {
		return "", "", errors.New("keys.p256dh is not a P-256 public key")
	}
	a, err := base64.RawURLEncoding.DecodeString(cleanAuth)
	if err != nil || len(a) != 16 {
		return "", "", errors.New("keys.auth must be 16 bytes, base64url")
	}
	return cleanP256dh, cleanAuth, nil
}
