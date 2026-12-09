// Package secretbox seals small secrets (e.g. secret parameter values) with
// AES-256-GCM, keyed from APPROK_SECRET_KEY.
//
// The key comes from an operator-supplied string that may be a human
// passphrase, so it is stretched with Argon2id. Sealed values carry a version
// prefix ("v2:"); values written by earlier releases have none and are still
// opened with the key they were sealed with (a plain SHA-256 of the string).
// They are never written that way again.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// Box seals and opens data. A nil Box has no key.
type Box struct{ aead, legacy cipher.AEAD }

// Argon2id parameters (RFC 9106 second recommendation scaled down to a
// server that derives the key once at start): 1 pass, 64 MiB, 4 lanes. The
// salt is fixed because there is no per-installation place to keep one; it
// separates this use from any other use of the same string.
const (
	argonTime    = 1
	argonMemory  = 64 * 1024
	argonThreads = 4
	keyLen       = 32
	v2Prefix     = "v2:"
)

var argonSalt = []byte("approk-secretbox-v2 argon2id salt")

func newGCM(key []byte) cipher.AEAD {
	block, _ := aes.NewCipher(key)
	aead, _ := cipher.NewGCM(block)
	return aead
}

// derived caches the most recent derivation: deriving costs tens of
// milliseconds and a process uses one key.
var derived struct {
	mu   sync.Mutex
	in   string
	aead cipher.AEAD
}

func deriveV2(keyMaterial string) cipher.AEAD {
	derived.mu.Lock()
	defer derived.mu.Unlock()
	if derived.aead != nil && derived.in == keyMaterial {
		return derived.aead
	}
	k := argon2.IDKey([]byte(keyMaterial), argonSalt, argonTime, argonMemory, argonThreads, keyLen)
	derived.in, derived.aead = keyMaterial, newGCM(k)
	return derived.aead
}

// New derives a key from APPROK_SECRET_KEY's value. An empty value returns nil.
func New(keyMaterial string) *Box {
	if keyMaterial == "" {
		return nil
	}
	// Only used to open values sealed before v2; see the package comment.
	old := sha256.Sum256([]byte("approk-secretbox-v1:" + keyMaterial))
	return &Box{aead: deriveV2(keyMaterial), legacy: newGCM(old[:])}
}

// ErrNoKey is returned when no key is configured.
var ErrNoKey = errors.New("APPROK_SECRET_KEY is not set")

// Seal encrypts plaintext and returns versioned base64 text.
func (b *Box) Seal(plain []byte) (string, error) {
	if b == nil {
		return "", ErrNoKey
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return v2Prefix + base64.StdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, plain, nil)), nil
}

// Open decrypts text produced by Seal, in the current or the legacy format.
func (b *Box) Open(sealed string) ([]byte, error) {
	if b == nil {
		return nil, ErrNoKey
	}
	aead := b.legacy
	if rest, ok := strings.CutPrefix(sealed, v2Prefix); ok {
		aead, sealed = b.aead, rest
	}
	raw, err := base64.StdEncoding.DecodeString(sealed)
	n := aead.NonceSize()
	if err != nil || len(raw) < n {
		return nil, errors.New("invalid sealed value")
	}
	return aead.Open(nil, raw[:n], raw[n:], nil)
}
