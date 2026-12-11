package callback

import (
	"strings"
	"testing"
	"time"
)

// A-C4: the signature header parser must never panic, must accept what Sign
// produced, and must reject a changed body, secret or header.
func FuzzVerifySignatureHeader(f *testing.F) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"event":"run_finished"}`)
	good := Sign("secret", now, body)
	for _, h := range []string{
		good,
		"v1=" + strings.Split(good, "v1=")[1] + ",t=1800000000",
		"t=1,t=2,v1=00",
		"t=+1800000000,v1=00",
		"t=0001800000000,v1=00",
		"t=99999999999999999999,v1=00",
		"T=1800000000,V1=00",
		"",
		",,,",
		"t=,v1=",
	} {
		f.Add(h, body, "secret")
	}
	f.Fuzz(func(t *testing.T, header string, b []byte, secret string) {
		maxAge := 5 * time.Minute
		_ = Verify(secret, header, b, now, maxAge)

		// Round trip: a fresh signature verifies.
		signed := Sign(secret, now, b)
		if !Verify(secret, signed, b, now, maxAge) {
			t.Fatalf("fresh signature %q did not verify", signed)
		}
		// A changed body does not verify, unless it is the same body.
		if !Verify(secret, signed, append(append([]byte{}, b...), 'x'), now, maxAge) {
			// expected
		} else {
			t.Fatalf("signature verified for a changed body")
		}
		// A different secret does not verify.
		if Verify(secret+"x", signed, b, now, maxAge) {
			t.Fatalf("signature verified with another secret")
		}
		// Outside the time window it does not verify.
		if Verify(secret, signed, b, now.Add(time.Hour), maxAge) {
			t.Fatalf("signature verified outside the time window")
		}
	})
}
