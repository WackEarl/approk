// Package sandbox confines the scripts of the local script executor.
//
// Two independent layers exist:
//
//   - A separate unprivileged user (run_as): the script executor starts the
//     script with another UID and GID, so file permissions keep it away from
//     the data directory, the secret key, SSH keys and the environment of the
//     approk process. This needs approk to run as root in its container and
//     works on every kernel.
//   - Landlock: the helper "approk sandbox-exec" restricts itself with
//     Landlock and then executes the interpreter. Without Landlock in the
//     kernel this layer is reported as not enforced.
package sandbox

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Profile names what a script may write.
type Profile string

// Profiles.
const (
	// None applies no Landlock rules.
	None Profile = "none"
	// Workdir allows writing out/ and tmp/ of the work directory and the
	// configured write paths.
	Workdir Profile = "workdir"
	// ReadOnly allows writing only out/ and tmp/ of the work directory.
	ReadOnly Profile = "readonly"
)

// Valid reports whether p is a known profile.
func (p Profile) Valid() bool { return p == None || p == Workdir || p == ReadOnly }

// Network says whether a script may open network connections.
type Network string

// Network settings.
const (
	NetAllow Network = "allow"
	NetDeny  Network = "deny"
)

// Valid reports whether n is a known setting.
func (n Network) Valid() bool { return n == NetAllow || n == NetDeny }

// SystemReadDirs are readable (and executable) under every Landlock profile.
// Everything else, including /proc, the data directory, the configuration,
// keys and the archive, is not reachable.
var SystemReadDirs = []string{"/bin", "/sbin", "/usr", "/lib", "/lib64", "/etc"}

var (
	devReadFiles  = []string{"/dev/zero", "/dev/random", "/dev/urandom"}
	devWriteFiles = []string{"/dev/null", "/dev/full"}
)

// WritableSubdirs are the subdirectories of the work directory a script may
// write under the readonly profile and as a separate user.
var WritableSubdirs = []string{"out", "tmp"}

// Spec describes the confinement of one script execution.
type Spec struct {
	Profile  Profile
	Network  Network
	Required bool // refuse to run if Landlock cannot enforce the profile
	// AllowUnconfined lets a script run when nothing confines it: the kernel
	// has no Landlock and there is no separate script user. Without it that
	// combination is refused (fail closed).
	AllowUnconfined bool
	Workdir         string
	ReadPaths       []string
	WritePaths      []string
	Limits          Limits
	// RunAs is the user of the script. The supervisor runs as the user that
	// started the helper (approk's own user) and drops to RunAs only for the
	// second stage, so the script cannot signal the supervisor at any
	// Landlock ABI.
	RunAs RunAs
	// Grace is how long the supervisor waits between SIGTERM and SIGKILL
	// when it stops leftover processes. It does not change the confinement.
	Grace time.Duration
}

// ReadDirs returns every path the script may read.
func (s Spec) ReadDirs() []string { return append(slices.Clone(SystemReadDirs), s.ReadPaths...) }

// Args encodes the spec as arguments for the helper.
func (s Spec) Args() []string {
	a := []string{"-profile", string(s.Profile), "-network", string(s.Network), "-workdir", s.Workdir}
	if s.Required {
		a = append(a, "-required")
	}
	if s.AllowUnconfined {
		a = append(a, "-allow-unconfined")
	}
	for _, p := range s.ReadPaths {
		a = append(a, "-read", p)
	}
	for _, p := range s.WritePaths {
		a = append(a, "-write", p)
	}
	if s.RunAs.Set {
		a = append(a, "-uid", strconv.FormatUint(uint64(s.RunAs.UID), 10), "-gid", strconv.FormatUint(uint64(s.RunAs.GID), 10))
	}
	if s.Grace > 0 {
		a = append(a, "-grace", s.Grace.String())
	}
	return append(a, s.Limits.args()...)
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// ParseArgs decodes helper arguments. It returns the spec and the command
// after "--".
func ParseArgs(args []string) (Spec, []string, error) {
	fs := flag.NewFlagSet("sandbox-exec", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var s Spec
	var read, write listFlag
	profile := fs.String("profile", string(Workdir), "")
	network := fs.String("network", string(NetAllow), "")
	fs.StringVar(&s.Workdir, "workdir", "", "")
	fs.BoolVar(&s.Required, "required", false, "")
	fs.BoolVar(&s.AllowUnconfined, "allow-unconfined", false, "")
	fs.Var(&read, "read", "")
	fs.Var(&write, "write", "")
	fs.DurationVar(&s.Grace, "grace", 5*time.Second, "")
	uid := fs.Int("uid", -1, "")
	gid := fs.Int("gid", -1, "")
	fs.IntVar(&s.Limits.Processes, "nproc", 0, "")
	fs.IntVar(&s.Limits.OpenFiles, "nofile", 0, "")
	fs.IntVar(&s.Limits.FileSizeMB, "fsize-mb", 0, "")
	if err := fs.Parse(args); err != nil {
		return s, nil, err
	}
	s.Profile, s.Network = Profile(*profile), Network(*network)
	s.ReadPaths, s.WritePaths = read, write
	if *uid >= 0 || *gid >= 0 {
		if *uid <= 0 || *gid <= 0 || *uid > math.MaxUint32 || *gid > math.MaxUint32 {
			return s, nil, errors.New("-uid and -gid must both be set, not 0 and fit a 32-bit user ID")
		}
		s.RunAs = RunAs{UID: uint32(*uid), GID: uint32(*gid), Set: true}
	}
	if !s.Profile.Valid() {
		return s, nil, fmt.Errorf("unknown profile %q", s.Profile)
	}
	if !s.Network.Valid() {
		return s, nil, fmt.Errorf("unknown network setting %q", s.Network)
	}
	if s.Profile == None && s.Network == NetDeny {
		return s, nil, errors.New("network deny needs a Landlock profile, not none")
	}
	if s.Profile != None && !filepath.IsAbs(s.Workdir) {
		return s, nil, errors.New("-workdir must be an absolute path")
	}
	cmd := fs.Args()
	if len(cmd) == 0 {
		return s, nil, errors.New("missing command")
	}
	return s, cmd, nil
}

// Status is what the helper actually enforced, reported to the executor.
type Status struct {
	Profile     Profile `json:"profile"`
	Network     Network `json:"network"`
	ABI         int     `json:"landlock_abi"`         // 0: Landlock not available
	Landlock    string  `json:"landlock"`             // enforced, off, unavailable
	FS          bool    `json:"fs_enforced"`          // file system rules active
	Net         string  `json:"net"`                  // allowed, denied, not enforced
	UnixSockets bool    `json:"unix_sockets_limited"` // pathname UNIX sockets (ABI 9)
	Scoped      bool    `json:"signals_scoped"`       // signals and abstract sockets (ABI 6)
	UID         int     `json:"uid"`
	GID         int     `json:"gid"`
	Error       string  `json:"error,omitempty"`
}

// Summary is a one-line description for logs and the UI.
func (st Status) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "profile %s, uid %d:%d", st.Profile, st.UID, st.GID)
	switch st.Landlock {
	case "enforced":
		fmt.Fprintf(&b, ", landlock ABI %d: files enforced", st.ABI)
		fmt.Fprintf(&b, ", network %s", st.Net)
		if !st.UnixSockets {
			b.WriteString(", unix sockets not limited (ABI < 9)")
		}
		if !st.Scoped {
			b.WriteString(", signals not scoped (ABI < 6)")
		}
	case "off":
		b.WriteString(", landlock off")
	default:
		b.WriteString(", landlock unavailable: files and network NOT enforced")
	}
	if st.Error != "" {
		b.WriteString(", refused: " + st.Error)
	}
	return b.String()
}

// StatusFD is the file descriptor on which the helper reports its Status.
// The executor passes a pipe there; the helper closes it before exec.
const StatusFD = 3

// HelperEnv marks a process started as the sandbox helper. The helper
// removes it before it executes the script.
const HelperEnv = "APPROK_SANDBOX_HELPER"

// ExitRefused is the exit code of the helper when it refuses to run.
const ExitRefused = 126

func init() {
	// Re-exec dispatch: lets any binary that links this package (approk
	// itself and test binaries) act as the helper.
	if os.Getenv(HelperEnv) == "1" && len(os.Args) > 1 && os.Args[1] == "sandbox-exec" {
		os.Exit(Main(os.Args[2:]))
	}
}

// Main is the helper "approk sandbox-exec [flags] -- interpreter file".
// The first stage supervises (see supervise); the second stage applies the
// profile and the resource limits to itself, reports the Status on StatusFD
// (when open) and executes the command.
func Main(args []string) int {
	report := func(st Status) {
		f := os.NewFile(StatusFD, "status")
		if f == nil {
			return
		}
		if _, err := f.Stat(); err != nil {
			return
		}
		_ = json.NewEncoder(f).Encode(st)
		f.Close()
	}
	if len(args) == 0 || args[0] != confineArg {
		return supervise(args, report)
	}
	spec, cmd, err := ParseArgs(args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "approk sandbox-exec:", err)
		report(Status{Error: err.Error()})
		return 2
	}
	st, err := Enforce(spec)
	st.UID, st.GID = os.Getuid(), os.Getgid()
	if err == nil && spec.Profile != None {
		// Landlock sets this itself. Without it (no Landlock in the kernel) the
		// separate user is the confinement, and a setuid program must not be able
		// to lift it.
		if perr := prctl(prSetNoNewPrivs, 1); perr != nil {
			err = fmt.Errorf("no_new_privs: %w", perr)
		}
	}
	if err == nil {
		err = spec.Limits.apply()
	}
	var bin string
	if err == nil {
		bin, err = lookPath(cmd[0])
	}
	if err != nil {
		st.Error = err.Error()
		report(st)
		fmt.Fprintln(os.Stderr, "approk sandbox-exec:", err)
		return ExitRefused
	}
	report(st)
	env := slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, HelperEnv+"=") })
	err = syscall.Exec(bin, cmd, env) //nolint:gosec // G204: the confined second stage replaces itself with the interpreter approk chose; that is its purpose
	fmt.Fprintln(os.Stderr, "approk sandbox-exec: exec:", err)
	return ExitRefused
}

func lookPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 { //nolint:gosec // G703: looks up the interpreter in PATH inside the sandbox, like exec.LookPath
			return p, nil
		}
	}
	return "", fmt.Errorf("%s not found in PATH", name)
}

// ExitReport is the second message on the status pipe: the supervisor
// sends it when the script itself has exited, before it stops leftovers.
type ExitReport struct {
	Exited bool `json:"exited"`
	Code   int  `json:"code"`
}
