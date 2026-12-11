package auth

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"
)

// The production defaults stay the strong parameters (argon2id, 64 MiB,
// 2 iterations, 2 threads, 32 byte key), and no environment variable lowers
// them: hashParams only picks cheaper parameters because this is a test
// binary.
func TestProductionPasswordParamsAreStrongDefaults(t *testing.T) {
	if argonTime != 2 || argonMemory != 64*1024 || argonThreads != 2 || argonKeyLen != 32 {
		t.Errorf("production argon2id parameters = t=%d m=%d p=%d len=%d, want t=2 m=65536 p=2 len=32",
			argonTime, argonMemory, argonThreads, argonKeyLen)
	}
	for _, name := range []string{"APPROK_ARGON_MEMORY", "APPROK_TEST_ARGON_MEMORY", "APPROK_ARGON_TIME"} {
		t.Setenv(name, "8")
	}
	if m, tm := hashParams(); m != testArgonMemory || tm != testArgonTime {
		t.Errorf("hashParams() in a test binary = m=%d t=%d, want m=%d t=%d", m, tm, testArgonMemory, testArgonTime)
	}
}

// A hash made with the production parameters is still verified, also when
// new hashes use the cheaper test parameters.
func TestCheckPasswordAcceptsProductionHashes(t *testing.T) {
	const pw = "correct horse battery"
	salt := []byte("0123456789abcdef")
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b := base64.RawStdEncoding.EncodeToString
	h := fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads,
		b(salt), b(key))
	if !CheckPassword(h, pw) {
		t.Error("a hash with the production parameters was not accepted")
	}
	if CheckPassword(h, pw+"!") {
		t.Error("a wrong password was accepted")
	}
	cheap, err := HashPassword(pw)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cheap, fmt.Sprintf("m=%d,t=%d", testArgonMemory, testArgonTime)) {
		t.Errorf("hash from a test binary = %s, want the cheaper test parameters", strings.Split(cheap, "$")[3])
	}
}
