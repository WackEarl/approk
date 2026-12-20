package auth

import (
	"errors"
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

// Release gives back one reserved attempt and nothing more: the failures of
// other attempts stay, and a locked key stays locked.
func TestLimiterRelease(t *testing.T) {
	l := NewLimiter(3, time.Minute)
	now := time.Now()
	l.now = func() time.Time { return now }
	l.Release("none") // unknown key: nothing happens
	l.Reserve("k")
	l.Reserve("k")
	l.Release("k")
	// One attempt is still counted: two more reach the limit of 3.
	if !l.Reserve("k") || !l.Allowed("k") {
		t.Fatal("locked after 2 counted attempts")
	}
	if l.Reserve("k"); l.Allowed("k") {
		t.Fatal("the failure that was not released is gone")
	}
	// A locked key is not unlocked by a release of an attempt that was
	// counted before the lock.
	l.Release("k")
	if l.Allowed("k") {
		t.Fatal("Release unlocked a locked key")
	}
	l.Reserve("only")
	l.Release("only")
	if _, ok := l.failures["only"]; ok {
		t.Fatal("an emptied entry stays in the limiter")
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

func TestValidatePassword(t *testing.T) {
	long := strings.Repeat("x", MaxPasswordLen+1)
	tests := []struct {
		name, pw, want string
	}{
		{"ok", "twelve chars", ""},
		{"too short", "eleven char", "at least"},
		{"empty", "", "at least"},
		{"multibyte counts runes", "äöüäöüäöüäöü", ""},
		{"limit", strings.Repeat("x", MaxPasswordLen), ""},
		{"too long", long, "at most"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePassword(tc.pw)
			if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if err != nil && tc.pw != "" && strings.Contains(err.Error(), tc.pw) {
				t.Error("the error contains the password")
			}
		})
	}
}

func TestParseToken(t *testing.T) {
	tok, prefix, hash := NewToken()
	gp, gh, err := ParseToken(tok)
	if err != nil || gp != prefix || gh != hash {
		t.Fatalf("a token from NewToken is refused or differs: %q %q %v", gp, gh, err)
	}
	hex48 := strings.Repeat("ab12", 12)
	if _, _, err := ParseToken("apk_01234567_" + hex48); err != nil {
		t.Fatalf("a well-formed token is refused: %v", err)
	}
	for name, bad := range map[string]string{
		"empty":          "",
		"no prefix":      "01234567_" + hex48,
		"wrong tag":      "xyz_01234567_" + hex48,
		"short prefix":   "apk_0123456_" + hex48,
		"short secret":   "apk_01234567_" + hex48[1:],
		"long secret":    "apk_01234567_" + hex48 + "a",
		"upper case":     "apk_01234567_" + strings.ToUpper(hex48),
		"not hex":        "apk_01234567_" + strings.Repeat("g", 48),
		"prefix not hex": "apk_0123456z_" + hex48,
		"trailing line":  "apk_01234567_" + hex48 + "\n",
		"extra part":     "apk_01234567_" + hex48 + "_x",
	} {
		if _, _, err := ParseToken(bad); !errors.Is(err, ErrBadToken) {
			t.Errorf("%s: err = %v, want ErrBadToken", name, err)
		}
	}
}
