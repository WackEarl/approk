package auth

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReserveAdmitsAtMostMaxAttempts(t *testing.T) {
	l := NewLimiter(5, 15*time.Minute)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 30 {

		wg.Go(func() {
			if l.Reserve("user:a") {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 5 {
		t.Errorf("%d of 30 parallel attempts admitted, want 5", ok.Load())
	}
	if l.Allowed("user:a") {
		t.Error("key not locked after 5 attempts")
	}
	l.Reset("user:a")
	if !l.Reserve("user:a") {
		t.Error("after Reset the key is still locked")
	}
}
