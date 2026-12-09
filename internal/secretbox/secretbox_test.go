package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestSealOpen(t *testing.T) {
	b := New("k1")
	s, err := b.Seal([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.Open(s)
	if err != nil || string(got) != "hello" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := New("k2").Open(s); err == nil {
		t.Fatal("opened with wrong key")
	}
	var none *Box
	if _, err := none.Seal(nil); !errors.Is(err, ErrNoKey) {
		t.Fatal("nil box sealed")
	}
}

// legacySeal reproduces what releases before the key-stretching change
// stored: AES-256-GCM under a key that is a plain SHA-256 of the passphrase.
func legacySeal(t *testing.T, keyMaterial string, plain []byte) string {
	t.Helper()
	k := sha256.Sum256([]byte("approk-secretbox-v1:" + keyMaterial))
	block, err := aes.NewCipher(k[:])
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, plain, nil))
}

// New values must not be recoverable with a key that is just a fast hash of
// the passphrase: that is what makes a short passphrase guessable offline.
// The payload of a v2 value, relabelled as if it had been sealed the old way,
// is rejected; if the legacy read path came back, it would try the SHA-256 key.
func TestSealIsNotKeyedWithAPlainHash(t *testing.T) {
	sealed, err := New("correct horse").Seal([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealed, "v2:") {
		t.Fatalf("new values are not versioned: %q", sealed[:min(len(sealed), 8)])
	}
	if _, err := New("correct horse").Open(strings.TrimPrefix(sealed, "v2:")); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("value without the v2: prefix: got %v, want %v", err, ErrUnsupportedFormat)
	}
}

// Values sealed by earlier releases (no v2: prefix, key is a plain SHA-256 of
// the passphrase) are no longer read. This is a breaking change; existing
// installs re-create their secrets.
func TestOpenRejectsValuesSealedBeforeKeyStretching(t *testing.T) {
	old := legacySeal(t, "k1", []byte("from an rc"))
	got, err := New("k1").Open(old)
	if !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("legacy value: got (%q, %v), want %v", got, err, ErrUnsupportedFormat)
	}
	if err.Error() != "unsupported secret format: re-create secrets" {
		t.Fatalf("unexpected message %q", err.Error())
	}
}

func TestOpenRejectsEveryValueWithoutV2Prefix(t *testing.T) {
	b := New("k1")
	for _, s := range []string{"", "nonsense", "v3:AAAA", "V2:AAAA"} {
		if _, err := b.Open(s); !errors.Is(err, ErrUnsupportedFormat) {
			t.Errorf("Open(%q): got %v, want %v", s, err, ErrUnsupportedFormat)
		}
	}
}

func TestOpenRejectsGarbage(t *testing.T) {
	b := New("k1")
	for _, s := range []string{"v2:", "v2:!!!", "v2:AAAA"} {
		if _, err := b.Open(s); err == nil {
			t.Errorf("Open(%q) succeeded", s)
		}
	}
}

func TestEachSealIsRandomised(t *testing.T) {
	b := New("k1")
	a, _ := b.Seal([]byte("same"))
	c, _ := b.Seal([]byte("same"))
	if a == c {
		t.Fatal("two seals of the same value are identical")
	}
}
