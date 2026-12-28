package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestArgsRoundTrip(t *testing.T) {
	in := Spec{Profile: ReadOnly, Network: NetDeny, Required: true, Workdir: "/w/run",
		ReadPaths: []string{"/opt/tools"}, WritePaths: []string{"/srv/cache", "/srv/b"},
		RunAs: RunAs{UID: 10001, GID: 10002, Set: true}}
	got, cmd, err := ParseArgs(append(in.Args(), "--", "/bin/sh", "x.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Profile != in.Profile || got.Network != in.Network || !got.Required || got.Workdir != in.Workdir ||
		got.RunAs != in.RunAs || !slices.Equal(got.ReadPaths, in.ReadPaths) || !slices.Equal(got.WritePaths, in.WritePaths) {
		t.Fatalf("got %+v, want %+v", got, in)
	}
	if !slices.Equal(cmd, []string{"/bin/sh", "x.sh"}) {
		t.Fatal(cmd)
	}
}

func TestParseArgsRefusesBadInput(t *testing.T) {
	for name, args := range map[string][]string{
		"profile":       {"-profile", "open", "-workdir", "/w", "--", "sh"},
		"network":       {"-network", "some", "-workdir", "/w", "--", "sh"},
		"relative dir":  {"-profile", "workdir", "-workdir", "w", "--", "sh"},
		"no command":    {"-profile", "workdir", "-workdir", "/w"},
		"unknown flag":  {"-bogus", "--", "sh"},
		"none and deny": {"-profile", "none", "-network", "deny", "--", "sh"},
		"uid only":      {"-uid", "10001", "-workdir", "/w", "--", "sh"},
		"uid zero":      {"-uid", "0", "-gid", "0", "-workdir", "/w", "--", "sh"},
	} {
		if _, _, err := ParseArgs(args); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseRunAs(t *testing.T) {
	cases := []struct {
		in    string
		euid  int
		want  RunAs
		error string
	}{
		{"auto", 0, RunAs{UID: DefaultUID, GID: DefaultGID, Set: true}, ""},
		{"", 0, RunAs{UID: DefaultUID, GID: DefaultGID, Set: true}, ""},
		{"auto", 1000, RunAs{}, ""},
		{"none", 0, RunAs{}, ""},
		{"2000:3000", 0, RunAs{UID: 2000, GID: 3000, Set: true}, ""},
		{"2000:3000", 1000, RunAs{}, "needs approk to run as root"},
		{"0:0", 0, RunAs{}, "must not be 0"},
		{"2000", 0, RunAs{}, "UID:GID"},
		{"a:b", 0, RunAs{}, "UID:GID"},
	}
	for _, c := range cases {
		got, err := ParseRunAs(c.in, c.euid)
		if c.error != "" {
			if err == nil || !strings.Contains(err.Error(), c.error) {
				t.Errorf("%q euid %d: err %v, want %q", c.in, c.euid, err, c.error)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q euid %d: %+v %v, want %+v", c.in, c.euid, got, err, c.want)
		}
	}
}

func TestReadable(t *testing.T) {
	dir, err := os.MkdirTemp("", "approk-readable-") //nolint:usetesting // not t.TempDir: its parent is private, which would hide everything
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	os.Chmod(dir, 0o755)
	f := filepath.Join(dir, "key")
	os.WriteFile(f, []byte("k"), 0o600)
	const other = 54321
	if ok, err := Readable(f, other, other); err != nil || ok {
		t.Fatalf("0600 file readable by another user: %v %v", ok, err)
	}
	os.Chmod(f, 0o644)
	if ok, _ := Readable(f, other, other); !ok {
		t.Fatal("0644 file should be readable")
	}
	os.Chmod(dir, 0o711)
	if ok, _ := Readable(f, other, other); !ok {
		t.Fatal("searchable directory must not hide a readable file")
	}
	os.Chmod(dir, 0o700)
	if ok, _ := Readable(f, other, other); ok {
		t.Fatal("file behind a private directory reported readable")
	}
	uid := uint32(os.Getuid())
	if ok, _ := Readable(f, uid, uid); !ok {
		t.Fatal("owner cannot read")
	}
}

func TestWithin(t *testing.T) {
	dirs := []string{"/usr", "/etc"}
	if d, ok := Within("/etc/approk/key", dirs); !ok || d != "/etc" {
		t.Fatal(d, ok)
	}
	if _, ok := Within("/etcetera/key", dirs); ok {
		t.Fatal("prefix without separator matched")
	}
	if _, ok := Within("/data/approk.db", dirs); ok {
		t.Fatal("data dir matched")
	}
	if _, ok := Within("/anything", []string{"/"}); !ok {
		t.Fatal("root must contain everything")
	}
}

// Unraid and other kernels have no Landlock. Without a separate script user as
// well, nothing at all would confine a script, so the sandbox refuses unless the
// operator asks for it (sandbox.allow_unconfined).
func TestNoLandlockAndNoSeparateUserFailsClosed(t *testing.T) {
	spec := Spec{Profile: Workdir, Network: NetAllow, Workdir: "/w"}
	if st, err := enforce(spec, 0); !errors.Is(err, ErrUnconfined) || st.Landlock != "unavailable" {
		t.Fatalf("no user, no Landlock: %+v %v", st, err)
	}
	spec.AllowUnconfined = true
	if st, err := enforce(spec, 0); err != nil || st.Landlock != "unavailable" {
		t.Fatalf("allow_unconfined: %+v %v", st, err)
	}
	spec.AllowUnconfined = false
	spec.RunAs = RunAs{UID: 10001, GID: 10001, Set: true}
	if _, err := enforce(spec, 0); err != nil {
		t.Fatalf("a separate user is a confinement of its own: %v", err)
	}
	// Back to no user: refused again.
	spec.RunAs = RunAs{}
	if _, err := enforce(spec, 0); !errors.Is(err, ErrUnconfined) {
		t.Fatal("still must refuse")
	}
	// What the approval view predicts says the same.
	t.Setenv(TestABIEnv, "0")
	if sum := Expected(Spec{Profile: Workdir}).Summary(); !strings.Contains(sum, "refused") || !strings.Contains(sum, "sandbox.allow_unconfined") {
		t.Fatalf("approval view: %q", sum)
	}
	if sum := Expected(Spec{Profile: Workdir, AllowUnconfined: true}).Summary(); strings.Contains(sum, "refused") {
		t.Fatalf("approval view with allow_unconfined: %q", sum)
	}
	if sum := Expected(Spec{Profile: Workdir, RunAs: RunAs{UID: 1, GID: 1, Set: true}}).Summary(); strings.Contains(sum, "refused") {
		t.Fatalf("approval view with a separate user: %q", sum)
	}
	if sum := Expected(Spec{Profile: None}).Summary(); !strings.Contains(sum, "refused") {
		t.Fatalf("profile none without a separate user and without allow_unconfined must be refused: %q", sum)
	}
	if sum := Expected(Spec{Profile: None, AllowUnconfined: true}).Summary(); strings.Contains(sum, "refused") {
		t.Fatalf("profile none with allow_unconfined: %q", sum)
	}
}

func TestEnforceWithoutLandlock(t *testing.T) {
	spec := Spec{Profile: Workdir, Network: NetDeny, Workdir: "/w", AllowUnconfined: true}
	st, err := enforce(spec, 0)
	if err != nil || st.Landlock != "unavailable" || st.FS || !strings.Contains(st.Net, "NOT enforced") {
		t.Fatalf("not required: %+v %v", st, err)
	}
	if !strings.Contains(st.Summary(), "NOT enforced") {
		t.Fatal(st.Summary())
	}
	spec.AllowUnconfined = false
	spec.Required = true
	if _, err := enforce(spec, 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("required: %v", err)
	}
	spec.Profile = None
	if _, err := enforce(spec, 0); !errors.Is(err, ErrNoneUnconfined) {
		t.Fatalf("profile none without a separate user must be refused: %v", err)
	}
	spec.AllowUnconfined = true
	if st, err := enforce(spec, 0); err != nil || st.Landlock != "off" {
		t.Fatalf("profile none with allow_unconfined must not need Landlock: %+v %v", st, err)
	}
}

func TestFeatures(t *testing.T) {
	enforced := func(abi int) []string {
		var out []string
		for _, f := range Features(abi) {
			if f.Enforced {
				out = append(out, f.Name)
			}
		}
		return out
	}
	if len(enforced(0)) != 0 {
		t.Fatal("ABI 0 enforces nothing")
	}
	six := strings.Join(enforced(6), ",")
	if !strings.Contains(six, "TCP") || strings.Contains(six, "UDP") || strings.Contains(six, "pathname") {
		t.Fatal(six)
	}
	if len(enforced(11)) != len(Features(11)) {
		t.Fatal("ABI 11 enforces everything listed")
	}
}

func TestTestABIOverride(t *testing.T) {
	t.Setenv(TestABIEnv, "0")
	if ABI() != 0 {
		t.Fatal("override ignored")
	}
}

// N-a: with sandbox.required, a network deny that the kernel cannot enforce
// is refused instead of only noted.
func TestRequiredRefusesNetworkDenyBelowABI4(t *testing.T) {
	for _, abi := range []int{1, 2, 3} {
		spec := Spec{Profile: Workdir, Network: NetDeny, Required: true, Workdir: "/w",
			RunAs: RunAs{UID: 10001, GID: 10001, Set: true}}
		st, err := enforce(spec, abi)
		if err == nil || !strings.Contains(err.Error(), "network") || st.FS {
			t.Fatalf("abi %d: %+v %v", abi, st, err)
		}
	}
}
