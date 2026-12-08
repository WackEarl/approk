package auth

import (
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
	for i := 0; i < 2; i++ {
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
