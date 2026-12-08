package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

func TestTOTP(t *testing.T) {
	secret, uri, qr, err := NewTOTP("approk", "alice")
	if err != nil || !strings.HasPrefix(uri, "otpauth://totp/") || !strings.HasPrefix(qr, "data:image/png;base64,") {
		t.Fatal(err, uri)
	}
	now := time.Unix(1_800_000_000, 0)
	code := func(at time.Time) string {
		c, _ := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		return c
	}
	step, ok := CheckTOTP(secret, code(now), now)
	if !ok || step != now.Unix()/30 {
		t.Fatal("valid code rejected")
	}
	if _, ok := CheckTOTP(secret, code(now.Add(-30*time.Second)), now); !ok {
		t.Fatal("one step drift rejected")
	}
	if _, ok := CheckTOTP(secret, code(now.Add(-90*time.Second)), now); ok {
		t.Fatal("old code accepted")
	}
	for _, bad := range []string{"", "12345", "abcdef", "1234567"} {
		if _, ok := CheckTOTP(secret, bad, now); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes, hashes := NewRecoveryCodes(10)
	if len(codes) != 10 || len(hashes) != 10 {
		t.Fatal(len(codes))
	}
	seen := map[string]bool{}
	for i, c := range codes {
		if seen[c] || len(c) != 19 {
			t.Fatalf("code %q", c)
		}
		seen[c] = true
		if RecoveryHash(strings.ToUpper(strings.ReplaceAll(c, "-", " "))) != hashes[i] {
			t.Fatal("normalization differs")
		}
	}
}
