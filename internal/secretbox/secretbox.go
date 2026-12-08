// Package secretbox seals small secrets (e.g. secret parameter values) with
// AES-256-GCM, keyed from APPROK_SECRET_KEY.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
)

// Box seals and opens data. A nil Box has no key.
type Box struct{ aead cipher.AEAD }

// New derives a key from a passphrase. An empty passphrase returns nil.
func New(passphrase string) *Box {
	if passphrase == "" {
		return nil
	}
	k := sha256.Sum256([]byte("approk-secretbox-v1:" + passphrase))
	block, _ := aes.NewCipher(k[:])
	aead, _ := cipher.NewGCM(block)
	return &Box{aead: aead}
}

// ErrNoKey is returned when no key is configured.
var ErrNoKey = errors.New("APPROK_SECRET_KEY is not set")

// Seal encrypts plaintext and returns base64 text.
func (b *Box) Seal(plain []byte) (string, error) {
	if b == nil {
		return "", ErrNoKey
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, plain, nil)), nil
}

// Open decrypts text produced by Seal.
func (b *Box) Open(sealed string) ([]byte, error) {
	if b == nil {
		return nil, ErrNoKey
	}
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < b.aead.NonceSize() {
		return nil, errors.New("invalid sealed value")
	}
	n := b.aead.NonceSize()
	return b.aead.Open(nil, raw[:n], raw[n:], nil)
}
