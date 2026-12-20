package sandbox

import (
	"os"
	"testing"
)

// RequireLandlockEnv makes the tests that need Landlock fail instead of
// skip when the kernel has none. CI sets it (and CI=true does the same).
const RequireLandlockEnv = "APPROK_REQUIRE_LANDLOCK"

// RequireLandlock is for tests that run a script under the sandbox, or
// check what Landlock enforces: without Landlock (and without a separate
// script user, which tests do not have) approk refuses to run scripts at
// all. It skips the test on a kernel without Landlock, for example in a
// container on a host that does not enable it, and fails the test where
// Landlock is mandatory (see RequireLandlockABI).
func RequireLandlock(tb testing.TB) {
	tb.Helper()
	requireLandlockABI(tb, ABI(), 1, os.Getenv)
}

// RequireLandlockABI is RequireLandlock for a test that needs at least the
// given ABI. It returns the ABI of this kernel (capped by TestABIEnv).
//
// A kernel that falls short skips the test, with a message that says why.
// Where Landlock is mandatory, it fails instead, so that a CI runner
// without Landlock can never turn the sandbox tests into silent skips:
// that is the case when APPROK_REQUIRE_LANDLOCK is set (and not 0) or when
// CI=true or GITHUB_ACTIONS=true (set by GitHub Actions).
func RequireLandlockABI(tb testing.TB, minABI int) int {
	tb.Helper()
	abi := ABI()
	requireLandlockABI(tb, abi, minABI, os.Getenv)
	return abi
}

// verdict is what requireLandlockABI needs from a test; *testing.T and the
// fake in the tests have it.
type verdict interface {
	Helper()
	Skipf(format string, args ...any)
	Fatalf(format string, args ...any)
}

func requireLandlockABI(t verdict, abi, minABI int, getenv func(string) string) {
	t.Helper()
	if abi >= minABI {
		return
	}
	const why = "the kernel has no Landlock or does not enable it at boot"
	if landlockMandatory(getenv) {
		t.Fatalf("Landlock is mandatory here (%s is set or this is CI) but the kernel Landlock ABI is %d and this test needs %d (%s)", RequireLandlockEnv, abi, minABI, why)
		return
	}
	t.Skipf("kernel Landlock ABI is %d, this test needs %d (%s); CI and %s=1 fail instead of skipping", abi, minABI, why, RequireLandlockEnv)
}

// landlockMandatory reports whether a missing Landlock is a failure.
func landlockMandatory(getenv func(string) string) bool {
	if v := getenv(RequireLandlockEnv); v != "" && v != "0" {
		return true
	}
	return getenv("CI") == "true" || getenv("GITHUB_ACTIONS") == "true"
}
