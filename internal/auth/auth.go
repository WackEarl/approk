// Package auth provides password hashing (argon2id), API tokens, session
// tokens and a login rate limiter.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"
)

// Roles.
const (
	RoleAdmin    = "admin"
	RoleApprover = "approver"
	RoleViewer   = "viewer"
)

// ValidRole reports whether r is a known role.
func ValidRole(r string) bool { return r == RoleAdmin || r == RoleApprover || r == RoleViewer }

// CanApprove reports whether a role may approve runs.
func CanApprove(role string) bool { return role == RoleAdmin || role == RoleApprover }

const (
	argonTime    = 2
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
)

// MinPasswordLen is the minimum password length.
const MinPasswordLen = 12

// ValidatePassword checks the length of a password. The error does not
// contain the password.
func ValidatePassword(pw string) error {
	if len([]rune(pw)) < MinPasswordLen {
		return fmt.Errorf("password must have at least %d characters", MinPasswordLen)
	}
	if len(pw) > MaxPasswordLen {
		return fmt.Errorf("password must have at most %d bytes", MaxPasswordLen)
	}
	return nil
}

// testArgonMemory and testArgonTime are the argon2id parameters of test
// binaries. Password hashing dominates the runtime of the tests with the
// race detector, and test binaries never guard real passwords. Verification
// reads the parameters from the stored hash, so hashes of either kind work.
const (
	testArgonMemory = 8 * 1024
	testArgonTime   = 1
)

// hashParams returns the argon2id parameters for new hashes and for the
// dummy check: the production defaults, or cheaper ones in test binaries. A
// production binary never uses the cheaper ones, and no environment
// variable or configuration lowers them.
func hashParams() (memory, iterations uint32) {
	if testing.Testing() {
		return testArgonMemory, testArgonTime
	}
	return argonMemory, argonTime
}

// HashPassword returns an argon2id hash in PHC format.
func HashPassword(pw string) (string, error) {
	if err := ValidatePassword(pw); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	memory, iterations := hashParams()
	acquirePasswordSlot()
	key := argon2.IDKey([]byte(pw), salt, iterations, memory, argonThreads, argonKeyLen)
	releasePasswordSlot()
	b := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, memory, iterations, argonThreads,
		b.EncodeToString(salt), b.EncodeToString(key)), nil
}

// CheckPassword verifies a password against a PHC argon2id hash.
func CheckPassword(hash, pw string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	b := base64.RawStdEncoding
	salt, err1 := b.DecodeString(parts[4])
	want, err2 := b.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	acquirePasswordSlot()
	got := argon2.IDKey([]byte(pw), salt, t, m, p, uint32(len(want))) //nolint:gosec // G115: length of a decoded argon2 hash, bounded by the stored format
	releasePasswordSlot()
	return subtle.ConstantTimeCompare(got, want) == 1
}

// MaxPasswordLen is the longest password that is hashed or checked, in
// bytes. A longer one is refused before Argon2 runs.
const MaxPasswordLen = 1024

// PasswordSlots bounds how many Argon2 hashes run at the same time. Each
// one needs argonMemory KiB, so without a bound parallel logins can use
// gigabytes.
const PasswordSlots = 4

var passwordSem = make(chan struct{}, PasswordSlots)

func acquirePasswordSlot() { passwordSem <- struct{}{} }
func releasePasswordSlot() { <-passwordSem }

// DummyCheck spends the same time as a real check (unknown users).
func DummyCheck(pw string) {
	memory, iterations := hashParams()
	acquirePasswordSlot()
	defer releasePasswordSlot()
	argon2.IDKey([]byte(pw), make([]byte, 16), iterations, memory, argonThreads, argonKeyLen)
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails since Go 1.24
	return hex.EncodeToString(b)
}

// SHA256 returns the hex SHA-256 of s.
func SHA256(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// NewToken returns a client token "apk_<prefix>_<secret>", its prefix and
// the hash to store. The plain token is only shown once.
func NewToken() (token, prefix, hash string) {
	prefix = randomHex(4)
	token = "apk_" + prefix + "_" + randomHex(24)
	return token, prefix, SHA256(token)
}

// ErrBadToken is returned for malformed tokens.
var ErrBadToken = errors.New("invalid token")

// TokenPrefix extracts the prefix of a client token.
func TokenPrefix(token string) (string, error) {
	parts := strings.Split(token, "_")
	if len(parts) != 3 || parts[0] != "apk" || len(parts[1]) != 8 || len(parts[2]) != 48 {
		return "", ErrBadToken
	}
	return parts[1], nil
}

// ParseToken checks a token that was made outside approk (for example
// "apk_" + 8 + "_" + 48 lowercase hex characters from openssl) and returns
// the values to store, like NewToken. The error does not contain the token.
func ParseToken(token string) (prefix, hash string, err error) {
	prefix, err = TokenPrefix(token)
	if err != nil {
		return "", "", err
	}
	for part := range strings.SplitSeq(token[len("apk_"):], "_") {
		for _, r := range part {
			if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
				return "", "", ErrBadToken
			}
		}
	}
	return prefix, SHA256(token), nil
}

// TokenMatches compares a token with a stored hash in constant time.
func TokenMatches(token, hash string) bool {
	return subtle.ConstantTimeCompare([]byte(SHA256(token)), []byte(hash)) == 1
}

// NewSessionToken returns a random session token and a CSRF token.
func NewSessionToken() (token, csrf string) { return randomHex(32), randomHex(32) }

const (
	limiterMaxKeys    = 10000
	limiterStaleAfter = 24 * time.Hour
	limiterSweepEvery = time.Minute
)

// Limiter blocks logins after repeated failures per key (user and IP).
type Limiter struct {
	mu       sync.Mutex
	max      int
	lockout  time.Duration
	failures map[string]*failure
	now      func() time.Time
	maxKeys  int       // most entries kept
	swept    time.Time // last removal of stale entries
}

type failure struct {
	count int
	until time.Time
	last  time.Time
}

// NewLimiter allows maxFailures failures before locking a key for lockout.
func NewLimiter(maxFailures int, lockout time.Duration) *Limiter {
	return &Limiter{max: maxFailures, lockout: lockout, failures: map[string]*failure{}, now: time.Now, maxKeys: limiterMaxKeys}
}

// Allowed reports whether a login attempt for key may proceed.
func (l *Limiter) Allowed(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.failures[key]
	return f == nil || l.now().After(f.until)
}

// Reserve counts a login attempt before the password is checked and
// reports whether it may proceed. Counting first means that parallel
// attempts cannot all pass a check that only looks at earlier failures.
// The attempt that reaches the limit is still checked; later ones are
// refused until the lockout ends or Reset. A successful login calls Reset.
func (l *Limiter) Reserve(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	f := l.failures[key]
	if f != nil && !t.After(f.until) && f.count >= l.max && !f.until.IsZero() {
		return false
	}
	if t.Sub(l.swept) > limiterSweepEvery {
		l.sweep(t)
	}
	f = l.failures[key]
	if f == nil && len(l.failures) >= l.maxKeys {
		l.evict(t)
		f = l.failures[key]
	}
	if f == nil || (t.After(f.until) && f.count >= l.max) {
		f = &failure{}
		l.failures[key] = f
	}
	f.count++
	f.last = t
	if f.count >= l.max {
		f.until = t.Add(l.lockout)
	}
	return true
}

// Fail records a failure; it returns true if the key is now locked. Stale
// entries are removed at most once a minute, so a failure costs O(1) as
// long as the limiter is not full; a new key at maxKeys entries evicts one
// entry (unlocked ones first, one pass over at most maxKeys entries), which
// bounds both memory and the work per call.
func (l *Limiter) Fail(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	if t.Sub(l.swept) > limiterSweepEvery {
		l.sweep(t)
	}
	f := l.failures[key]
	if f == nil && len(l.failures) >= l.maxKeys {
		l.evict(t)
	}
	if f == nil || (t.After(f.until) && f.count >= l.max) {
		f = &failure{}
		l.failures[key] = f
	}
	f.count++
	f.last = t
	if f.count >= l.max {
		f.until = t.Add(l.lockout)
		return true
	}
	return false
}

// sweep drops entries without a failure for limiterStaleAfter.
func (l *Limiter) sweep(t time.Time) {
	l.swept = t
	for k, f := range l.failures {
		if t.Sub(f.last) > limiterStaleAfter {
			delete(l.failures, k)
		}
	}
}

// evict drops the unlocked entry with the oldest failure, or, when every
// entry is locked, the one whose lockout ends first.
func (l *Limiter) evict(t time.Time) {
	var victim string
	var vf *failure
	for k, f := range l.failures {
		locked, vlocked := t.Before(f.until), vf != nil && t.Before(vf.until)
		switch {
		case vf == nil,
			!locked && vlocked,
			!locked && !vlocked && f.last.Before(vf.last),
			locked && vlocked && f.until.Before(vf.until):
			victim, vf = k, f
		}
	}
	delete(l.failures, victim)
}

// Release takes back one Reserve of the same attempt, for an attempt that
// turned out not to be a failure (the login succeeded, or only the second
// factor is missing). It returns only what that attempt counted itself: the
// failures of other attempts stay, so a successful login cannot be used to
// clear the count that guesses built up. A key that is locked stays locked,
// because the lockout may stem from other attempts that are still running.
func (l *Limiter) Release(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.failures[key]
	if f == nil || f.count >= l.max {
		return
	}
	if f.count--; f.count <= 0 {
		delete(l.failures, key)
	}
}

// Reset clears failures after a successful login.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, key)
}
