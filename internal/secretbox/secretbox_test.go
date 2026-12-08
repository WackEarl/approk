package secretbox

import (
	"errors"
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
