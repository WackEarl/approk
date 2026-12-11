package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

// versions maps a Landlock ABI to the matching go-landlock configuration.
var versions = []landlock.Config{{}, landlock.V1, landlock.V2, landlock.V3, landlock.V4, landlock.V5,
	landlock.V6, landlock.V7, landlock.V8, landlock.V9, landlock.V10, landlock.V11}

// ABI returns the Landlock ABI of the running kernel (landlock_create_ruleset
// with LANDLOCK_CREATE_RULESET_VERSION), or 0 if Landlock is not compiled in
// or not enabled at boot.
func ABI() int {
	if testing.Testing() {
		// Test binaries may pretend an older or missing Landlock. A
		// production binary never reads this variable.
		if v, err := strconv.Atoi(os.Getenv(TestABIEnv)); err == nil {
			return min(v, realABI())
		}
	}
	return realABI()
}

// TestABIEnv caps the ABI in test binaries (see ABI).
const TestABIEnv = "APPROK_TEST_LANDLOCK_ABI"

func realABI() int {
	v, err := llsys.LandlockGetABIVersion()
	if err != nil || v < 1 {
		return 0
	}
	return v
}

// ErrUnavailable means the kernel cannot enforce Landlock rules.
var ErrUnavailable = errors.New("landlock is not available in this kernel (required by sandbox.required)")

// ErrUnconfined means nothing would confine the script: the kernel has no
// Landlock and the script has no separate user.
var ErrUnconfined = errors.New("nothing would confine the script: this kernel has no Landlock and there is no separate script user (run approk as root with sandbox.run_as, or set sandbox.allow_unconfined: true to run scripts unconfined)")

// ErrNoneUnconfined means a script with profile none would run as approk's
// own user with no confinement at all.
var ErrNoneUnconfined = errors.New("sandbox none without a separate script user leaves the script unconfined: it runs as approk's user and can read approk's database, keys and environment (run approk as root with sandbox.run_as, or set sandbox.allow_unconfined: true if the container or host around approk is the isolation)")

// unconfined reports whether a script with this spec would run with no
// confinement at all on a kernel with this Landlock ABI.
func unconfined(spec Spec, abi int) bool {
	return spec.Profile != None && abi == 0 && !spec.RunAs.Set && !spec.AllowUnconfined
}

// Enforce applies spec to the calling process and all its future children.
// It must run in a process that executes the script next (the helper),
// never in the approk server itself.
func Enforce(spec Spec) (Status, error) { return enforce(spec, ABI()) }

func enforce(spec Spec, abi int) (Status, error) {
	st := Status{Profile: spec.Profile, Network: spec.Network, Net: "allowed", Landlock: "off"}
	if spec.Network == NetDeny {
		st.Net = "NOT enforced"
	}
	if spec.Profile == None {
		// Without Landlock and without a separate user nothing keeps the
		// script away from approk's files, database and environment.
		if !spec.RunAs.Set && !spec.AllowUnconfined {
			return st, ErrNoneUnconfined
		}
		return st, nil
	}
	st.ABI = abi
	if abi == 0 {
		st.Landlock = "unavailable"
		if spec.Required {
			return st, ErrUnavailable
		}
		if unconfined(spec, abi) {
			return st, ErrUnconfined
		}
		return st, nil
	}
	if spec.Network == NetDeny && abi < 4 && spec.Required {
		st.Landlock = "unavailable"
		return st, fmt.Errorf("sandbox.required: network: deny cannot be enforced, Landlock ABI %d has no network rules (needs ABI 4)", abi)
	}
	cfg := versions[min(abi, len(versions)-1)]
	rules := []landlock.Rule{
		landlock.RODirs(SystemReadDirs...).IgnoreIfMissing(),
		landlock.ROFiles(devReadFiles...).IgnoreIfMissing(),
		landlock.RWFiles(devWriteFiles...).IgnoreIfMissing(),
		// The work directory itself is read-only under both profiles: a
		// script must not rename or replace in/, out/ or code/, because
		// approk reads and writes there after the script has run.
		landlock.RODirs(spec.Workdir),
	}
	for _, d := range WritableSubdirs {
		rules = append(rules, landlock.RWDirs(filepath.Join(spec.Workdir, d)))
	}
	rules = append(rules, pathRules(spec.ReadPaths, false)...)
	if spec.Profile == Workdir {
		rules = append(rules, pathRules(spec.WritePaths, true)...)
	}
	if err := cfg.RestrictPaths(rules...); err != nil {
		return st, fmt.Errorf("landlock file rules: %w", err)
	}
	st.Landlock, st.FS = "enforced", true
	st.UnixSockets = abi >= 9
	if abi >= 6 {
		if err := cfg.RestrictScoped(); err != nil {
			return st, fmt.Errorf("landlock scopes: %w", err)
		}
		st.Scoped = true
	}
	if spec.Network == NetDeny {
		if abi >= 4 {
			// No rules: every TCP bind and connect is denied (UDP too from ABI 10).
			if err := cfg.RestrictNet(); err != nil {
				return st, fmt.Errorf("landlock network rules: %w", err)
			}
			st.Net = "denied (TCP)"
			if abi >= 10 {
				st.Net = "denied (TCP and UDP)"
			}
		} else {
			st.Net = "NOT enforced (ABI < 4)"
		}
	}
	return st, nil
}

// Expected describes the confinement a script gets on this kernel without
// applying any rules and without starting the helper. It follows the same
// decisions as enforce (profile none: Landlock off; no ABI: unavailable;
// network deny below ABI 4: not enforced), so the approval view can show
// before a run what will be enforced. Rules that fail only at run time (for
// example a limit that cannot be set) are not predicted.
func Expected(spec Spec) Status {
	abi := ABI()
	st := Status{Profile: spec.Profile, Network: spec.Network, Net: "allowed", Landlock: "off"}
	if spec.Network == NetDeny {
		st.Net = "NOT enforced"
	}
	if spec.Profile == None && !spec.RunAs.Set && !spec.AllowUnconfined {
		st.Error = ErrNoneUnconfined.Error()
	}
	if spec.Profile != None {
		st.ABI = abi
		switch {
		case abi == 0:
			st.Landlock = "unavailable"
			if unconfined(spec, abi) {
				st.Error = ErrUnconfined.Error()
			}
		case spec.Network == NetDeny && abi < 4 && spec.Required:
			st.Landlock = "unavailable"
		default:
			st.Landlock, st.FS = "enforced", true
			st.UnixSockets = abi >= 9
			st.Scoped = abi >= 6
			if spec.Network == NetDeny {
				switch {
				case abi >= 10:
					st.Net = "denied (TCP and UDP)"
				case abi >= 4:
					st.Net = "denied (TCP)"
				default:
					st.Net = "NOT enforced (ABI < 4)"
				}
			}
		}
	}
	// The helper reports the user of its confined second stage, which runs
	// as the script user when one is configured.
	st.UID, st.GID = os.Getuid(), os.Getgid()
	if spec.RunAs.Set {
		st.UID, st.GID = int(spec.RunAs.UID), int(spec.RunAs.GID)
	}
	return st
}

// pathRules turns configured paths into Landlock rules. A directory grants
// its whole tree, a file only itself; missing paths are skipped (approk
// doctor reports them).
func pathRules(paths []string, write bool) []landlock.Rule {
	var dirs, files []string
	for _, p := range paths {
		fi, err := os.Stat(p)
		switch {
		case err != nil:
			continue
		case fi.IsDir():
			dirs = append(dirs, p)
		default:
			files = append(files, p)
		}
	}
	var rules []landlock.Rule
	if len(dirs) > 0 {
		if write {
			rules = append(rules, landlock.RWDirs(dirs...).IgnoreIfMissing())
		} else {
			rules = append(rules, landlock.RODirs(dirs...).IgnoreIfMissing())
		}
	}
	if len(files) > 0 {
		if write {
			rules = append(rules, landlock.RWFiles(files...).IgnoreIfMissing())
		} else {
			rules = append(rules, landlock.ROFiles(files...).IgnoreIfMissing())
		}
	}
	return rules
}

// Feature is one Landlock capability and whether the kernel has it.
type Feature struct {
	Name     string
	MinABI   int
	Enforced bool
}

// Features lists what Landlock can enforce at the given ABI.
func Features(abi int) []Feature {
	list := []Feature{
		{Name: "file system rules", MinABI: 1},
		{Name: "file truncation", MinABI: 3},
		{Name: "network: TCP bind and connect", MinABI: 4},
		{Name: "device ioctl", MinABI: 5},
		{Name: "signals and abstract unix sockets scoped", MinABI: 6},
		{Name: "pathname unix sockets", MinABI: 9},
		{Name: "network: UDP", MinABI: 10},
	}
	for i := range list {
		list[i].Enforced = abi >= list[i].MinABI
	}
	return list
}
