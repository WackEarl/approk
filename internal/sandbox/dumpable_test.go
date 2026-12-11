package sandbox

import (
	"strings"
	"syscall"
	"testing"
)

const prGetDumpable = 3

func dumpable(t *testing.T) uintptr {
	t.Helper()
	r, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prGetDumpable, 0, 0)
	if e != 0 {
		t.Fatal(e)
	}
	return r
}

// A-SBX-NONE: approk makes itself non-dumpable, so a script of the same user
// cannot read /proc/<pid>/environ or the memory.
func TestProtectProcessMakesTheProcessNonDumpable(t *testing.T) {
	t.Cleanup(func() { _ = prctl(prSetDumpable, 1) })
	if err := prctl(prSetDumpable, 1); err != nil {
		t.Fatal(err)
	}
	if dumpable(t) != 1 {
		t.Fatal("cannot make the test process dumpable")
	}
	if err := ProtectProcess(); err != nil {
		t.Fatal(err)
	}
	if got := dumpable(t); got != 0 {
		t.Errorf("dumpable = %d after ProtectProcess, want 0", got)
	}
}

// The approval view shows the refusal of an unconfined none profile before
// the run, and not for a separate user or with the opt-in.
func TestExpectedRefusesNoneWithoutSeparateUser(t *testing.T) {
	if st := Expected(Spec{Profile: None}); st.Error == "" || !strings.Contains(st.Error, "none") {
		t.Errorf("none without run_as: error %q, want a refusal", st.Error)
	}
	if st := Expected(Spec{Profile: None, AllowUnconfined: true}); st.Error != "" {
		t.Errorf("none with allow_unconfined: error %q, want none", st.Error)
	}
	if st := Expected(Spec{Profile: None, RunAs: RunAs{UID: 10001, GID: 10001, Set: true}}); st.Error != "" {
		t.Errorf("none with a separate user: error %q, want none", st.Error)
	}
}
