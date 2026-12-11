package auth

import (
	"strings"
	"testing"
	"time"
)

func TestHashPasswordRefusesOverlongPasswords(t *testing.T) {
	if _, err := HashPassword(strings.Repeat("a", MaxPasswordLen+1)); err == nil {
		t.Error("a password longer than MaxPasswordLen was hashed")
	}
	if _, err := HashPassword(strings.Repeat("a", MaxPasswordLen)); err != nil {
		t.Errorf("a password of MaxPasswordLen bytes was refused: %v", err)
	}
}

// While all slots are taken, another password check waits.
func TestPasswordCheckWaitsForASlot(t *testing.T) {
	for range PasswordSlots {
		acquirePasswordSlot()
	}
	done := make(chan struct{})
	go func() {
		DummyCheck("x")
		close(done)
	}()
	select {
	case <-done:
		t.Error("a password check ran although every slot was taken")
	case <-time.After(300 * time.Millisecond):
	}
	for range PasswordSlots {
		releasePasswordSlot()
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Error("the waiting password check did not run after a slot was freed")
	}
}
