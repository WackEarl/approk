package auth

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPassword(t *testing.T) {
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$") || !CheckPassword(h, "correct horse battery") || CheckPassword(h, "wrong horse battery") {
		t.Fatal("check")
	}
	if CheckPassword("garbage", "x") {
		t.Fatal("garbage hash accepted")
	}
}

func TestTokens(t *testing.T) {
	tok, prefix, hash := NewToken()
	p, err := TokenPrefix(tok)
	if err != nil || p != prefix || !TokenMatches(tok, hash) || TokenMatches(tok+"x", hash) {
		t.Fatal("token roundtrip")
	}
	for _, bad := range []string{"", "apk_x_y", "bearer_" + prefix + "_" + strings.Repeat("a", 48)} {
		if _, err := TokenPrefix(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	now := time.Now()
	l.now = func() time.Time { return now }
	for range 2 {
		if l.Fail("k") {
			t.Fatal("locked too early")
		}
	}
	if !l.Fail("k") || l.Allowed("k") {
		t.Fatal("not locked after 3 failures")
	}
	if !l.Allowed("other") {
		t.Fatal("other key locked")
	}
	now = now.Add(2 * time.Minute)
	if !l.Allowed("k") {
		t.Fatal("still locked after lockout")
	}
	l.Reset("k")
	if !l.Allowed("k") {
		t.Fatal("reset")
	}
}

// The limiter keeps at most maxKeys entries, so failures for many distinct
// keys (random usernames) cannot grow it without bound. Locked keys are
// evicted last.
func TestLimiterIsBounded(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	l.maxKeys = 100
	now := time.Now()
	l.now = func() time.Time { return now }
	for range 3 {
		l.Fail("locked")
	}
	for i := range 1000 {
		now = now.Add(time.Millisecond)
		l.Fail(fmt.Sprintf("spray%d", i))
	}
	if n := len(l.failures); n > 100 {
		t.Fatalf("%d entries, want at most 100", n)
	}
	if l.Allowed("locked") {
		t.Fatal("locked key evicted by unlocked ones")
	}
}

// Entries without a failure for 24 hours are dropped.
func TestLimiterDropsStaleEntries(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := range 50 {
		l.Fail(fmt.Sprintf("old%d", i))
	}
	now = now.Add(25 * time.Hour)
	l.Fail("new")
	if n := len(l.failures); n != 1 {
		t.Fatalf("%d entries after a day, want only the new one", n)
	}
}

// When every entry is locked, a new key evicts the locked entry whose
// lockout ends first.
func TestLimiterEvictsEarliestLockoutWhenAllLocked(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	l.maxKeys = 2
	now := time.Now()
	l.now = func() time.Time { return now }
	l.Fail("first") // locked until now+1m
	now = now.Add(10 * time.Second)
	l.Fail("second") // locked until now+1m, later than first
	now = now.Add(time.Second)
	l.Fail("third") // full: evicts first
	if n := len(l.failures); n != 2 {
		t.Fatalf("%d entries, want 2", n)
	}
	if _, ok := l.failures["first"]; ok {
		t.Fatal("the lockout that ends first was kept")
	}
	if l.Allowed("second") || l.Allowed("third") {
		t.Fatal("second and third must stay locked")
	}
}
