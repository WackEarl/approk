package sandbox

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// The matrix writes the expected reasons out. N: profile none unconfined, U:
// nothing confines, A: no Landlock although required, S: signals, W: network.
func TestRefusalMatrix(t *testing.T) {
	abis := []int{0, 1, 3, 4, 5, 6, 11}
	const (
		free  = false
		runAs = true
	)
	// One row per profile group, network, required, allowUnconfined and own
	// user; one column per ABI in abis.
	table := []struct {
		none                    bool // profile none; else workdir and readonly
		deny, required, allowed bool
		user                    bool
		want                    [7]string
	}{
		{true, false, false, false, free, [7]string{"N", "N", "N", "N", "N", "N", "N"}},
		{true, false, false, false, runAs, [7]string{}},
		{true, false, false, true, free, [7]string{}},
		{true, false, false, true, runAs, [7]string{}},
		{true, false, true, false, free, [7]string{"N", "N", "N", "N", "N", "N", "N"}},
		{true, false, true, false, runAs, [7]string{}},
		{true, false, true, true, free, [7]string{}},
		{true, false, true, true, runAs, [7]string{}},

		{false, false, false, false, free, [7]string{"U", "", "", "", "", "", ""}},
		{false, false, false, false, runAs, [7]string{}},
		{false, false, false, true, free, [7]string{}},
		{false, false, false, true, runAs, [7]string{}},
		{false, false, true, false, free, [7]string{"A", "S", "S", "S", "S", "", ""}},
		{false, false, true, false, runAs, [7]string{"A", "", "", "", "", "", ""}},
		{false, false, true, true, free, [7]string{"A", "S", "S", "S", "S", "", ""}},
		{false, false, true, true, runAs, [7]string{"A", "", "", "", "", "", ""}},

		{false, true, false, false, free, [7]string{"U", "", "", "", "", "", ""}},
		{false, true, false, false, runAs, [7]string{}},
		{false, true, false, true, free, [7]string{}},
		{false, true, false, true, runAs, [7]string{}},
		{false, true, true, false, free, [7]string{"A", "SW", "SW", "S", "S", "", ""}},
		{false, true, true, false, runAs, [7]string{"A", "W", "W", "", "", "", ""}},
		{false, true, true, true, free, [7]string{"A", "SW", "SW", "S", "S", "", ""}},
		{false, true, true, true, runAs, [7]string{"A", "W", "W", "", "", "", ""}},
	}
	reasons := map[rune]error{'N': ErrNoneUnconfined, 'U': ErrUnconfined, 'A': ErrUnavailable, 'S': ErrSignalsUnscoped, 'W': ErrNetworkUnenforced}
	text := func(r rune, abi int) string {
		switch r {
		case 'S':
			return fmt.Sprintf("sandbox.required: the script would share its user with the sandbox supervisor and Landlock ABI %d cannot scope signals (needs ABI 6); run approk as root with a separate script user (sandbox.run_as)", abi)
		case 'W':
			return fmt.Sprintf("sandbox.required: network: deny cannot be enforced, Landlock ABI %d has no network rules (needs ABI 4)", abi)
		}
		return reasons[r].Error()
	}
	for _, row := range table {
		profiles := []Profile{Workdir, ReadOnly}
		if row.none {
			profiles = []Profile{None}
		}
		for _, profile := range profiles {
			for i, abi := range abis {
				spec := Spec{Profile: profile, Network: NetAllow, Required: row.required, AllowUnconfined: row.allowed, Workdir: "/w"}
				if row.deny {
					spec.Network = NetDeny
				}
				if row.user {
					spec.RunAs = RunAs{UID: 10001, GID: 10001, Set: true}
				}
				name := fmt.Sprintf("%s %s required=%v allow=%v user=%v abi=%d", profile, spec.Network, row.required, row.allowed, row.user, abi)
				var want []string
				for _, r := range row.want[i] {
					want = append(want, text(r, abi))
				}
				got := Refusals(spec, abi)
				var texts []string
				for _, err := range got {
					texts = append(texts, err.Error())
				}
				// Fatal: enforce below must never see a combination that
				// Refusals wrongly lets through, it would confine this process.
				if !slices.Equal(texts, want) {
					t.Fatalf("%s: Refusals %q, want %q", name, texts, want)
				}
				for j, r := range []rune(row.want[i]) {
					if !errors.Is(got[j], reasons[r]) {
						t.Errorf("%s: %v is not %v", name, got[j], reasons[r])
					}
				}
				first := ""
				if len(want) > 0 {
					first = want[0]
				}
				pre := expected(spec, abi)
				if pre.Error != first {
					t.Fatalf("%s: expected().Error %q, want %q", name, pre.Error, first)
				}
				if len(want) == 0 {
					continue
				}
				st, err := enforce(spec, abi)
				if err == nil || err.Error() != first || !errors.Is(err, reasons[[]rune(row.want[i])[0]]) {
					t.Fatalf("%s: enforce %v, want %q", name, err, first)
				}
				if st.Landlock != pre.Landlock || st.Net != pre.Net || st.FS != pre.FS || st.ABI != pre.ABI {
					t.Errorf("%s: enforce %+v, expected %+v", name, st, pre)
				}
			}
		}
	}
}
