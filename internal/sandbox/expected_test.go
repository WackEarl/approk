package sandbox

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// rc2 F2: Expected predicts the Landlock part of the status the helper
// reports, without applying rules.
func TestExpectedPredictsLandlockStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		abi     int
		profile Profile
		network Network
		want    []string
		notWant []string
	}{
		{"no landlock", 0, Workdir, NetAllow, []string{"landlock unavailable: files and network NOT enforced"}, nil},
		{"abi 6", 6, Workdir, NetAllow, []string{"landlock ABI 6: files enforced", "unix sockets not limited (ABI < 9)"}, []string{"signals not scoped"}},
		{"abi 3 network deny", 3, ReadOnly, NetDeny, []string{"landlock ABI 3: files enforced", "network NOT enforced (ABI < 4)", "signals not scoped (ABI < 6)"}, nil},
		{"abi 9 network deny", 9, Workdir, NetDeny, []string{"landlock ABI 9: files enforced", "network denied (TCP)"}, []string{"unix sockets not limited", "signals not scoped"}},
		{"abi 10 network deny", 10, Workdir, NetDeny, []string{"network denied (TCP and UDP)"}, nil},
		{"profile none", 6, None, NetAllow, []string{"landlock off"}, []string{"unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(TestABIEnv, strconv.Itoa(tc.abi))
			if got := ABI(); got != tc.abi {
				t.Skipf("kernel Landlock ABI %d is below %d", got, tc.abi)
			}
			got := Expected(Spec{Profile: tc.profile, Network: tc.network}).Summary()
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(got, w) {
					t.Errorf("%q has %q", got, w)
				}
			}
		})
	}
}

func TestExpectedReportsScriptUser(t *testing.T) {
	st := Expected(Spec{Profile: Workdir, RunAs: RunAs{UID: 10001, GID: 10001, Set: true}})
	if st.UID != 10001 || st.GID != 10001 {
		t.Errorf("uid %d:%d, want 10001:10001", st.UID, st.GID)
	}
	st = Expected(Spec{Profile: Workdir})
	if st.UID != os.Getuid() || st.GID != os.Getgid() {
		t.Errorf("uid %d:%d, want the approk user", st.UID, st.GID)
	}
}
