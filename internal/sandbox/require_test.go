package sandbox

import (
	"fmt"
	"strings"
	"testing"
)

// fakeT records what requireLandlockABI decides.
type fakeT struct{ skipped, failed string }

func (*fakeT) Helper() {}

func (f *fakeT) Skipf(format string, args ...any) { f.skipped = fmt.Sprintf(format, args...) }

func (f *fakeT) Fatalf(format string, args ...any) { f.failed = fmt.Sprintf(format, args...) }

func env(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

// #413: without Landlock the sandbox tests skip on a developer machine and
// fail where Landlock is mandatory, so CI can never skip them silently.
func TestRequireLandlockSkipsOrFails(t *testing.T) {
	for _, tc := range []struct {
		name      string
		abi, need int
		getenv    func(string) string
		want      string // "pass", "skip" or "fail"
	}{
		{"enough ABI passes", 4, 1, env(), "pass"},
		{"enough ABI passes in CI", 4, 4, env("CI", "true"), "pass"},
		{"no Landlock skips locally", 0, 1, env(), "skip"},
		{"too old ABI skips locally", 4, 6, env(), "skip"},
		{"no Landlock fails in CI", 0, 1, env("CI", "true"), "fail"},
		{"no Landlock fails on GitHub Actions", 0, 1, env("GITHUB_ACTIONS", "true"), "fail"},
		{"too old ABI fails in CI", 4, 6, env("CI", "true"), "fail"},
		{"no Landlock fails when required", 0, 1, env(RequireLandlockEnv, "1"), "fail"},
		{"any value of the variable requires it", 0, 1, env(RequireLandlockEnv, "yes"), "fail"},
		{"0 does not require it", 0, 1, env(RequireLandlockEnv, "0"), "skip"},
		{"CI=false is not CI", 0, 1, env("CI", "false"), "skip"},
		{"empty variables are not set", 0, 1, env("CI", "", RequireLandlockEnv, ""), "skip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f fakeT
			requireLandlockABI(&f, tc.abi, tc.need, tc.getenv)
			got := "pass"
			switch {
			case f.failed != "" && f.skipped != "":
				t.Fatalf("both failed (%q) and skipped (%q)", f.failed, f.skipped)
			case f.failed != "":
				got = "fail"
			case f.skipped != "":
				got = "skip"
			}
			if got != tc.want {
				t.Fatalf("abi %d, need %d: %s (skip %q, fail %q), want %s", tc.abi, tc.need, got, f.skipped, f.failed, tc.want)
			}
		})
	}
}

// The messages say what is missing and what to do about it.
func TestRequireLandlockMessages(t *testing.T) {
	var f fakeT
	requireLandlockABI(&f, 0, 6, env())
	for _, want := range []string{"ABI is 0", "needs 6", "no Landlock", RequireLandlockEnv} {
		if !strings.Contains(f.skipped, want) {
			t.Errorf("skip message %q lacks %q", f.skipped, want)
		}
	}
	f = fakeT{}
	requireLandlockABI(&f, 0, 6, env("CI", "true"))
	for _, want := range []string{"mandatory", "ABI is 0", "needs 6"} {
		if !strings.Contains(f.failed, want) {
			t.Errorf("failure message %q lacks %q", f.failed, want)
		}
	}
}

// The exported helpers read the real kernel and the real environment: on a
// kernel with Landlock they let the test go on; without it they skip, or
// fail where Landlock is mandatory (CI), never pass.
func TestRequireLandlockOnThisKernel(t *testing.T) {
	RequireLandlock(t)
	if got := RequireLandlockABI(t, 1); got != ABI() {
		t.Errorf("RequireLandlockABI returned %d, want %d", got, ABI())
	}
}
