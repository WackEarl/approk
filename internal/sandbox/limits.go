package sandbox

import (
	"fmt"
	"strconv"
	"strings"
	"syscall"
)

// Limits are resource limits (setrlimit) for a script. Zero leaves the
// inherited limit unchanged.
type Limits struct {
	// Processes caps RLIMIT_NPROC. The kernel counts every process of the
	// real user, so this only fits a user that runs nothing but scripts.
	Processes int
	// OpenFiles caps RLIMIT_NOFILE.
	OpenFiles int
	// FileSizeMB caps RLIMIT_FSIZE, the size of any file the script writes.
	FileSizeMB int
}

// Default limits.
const (
	DefaultProcesses = 512  // only with a separate script user
	DefaultOpenFiles = 1024 // always
)

// ResolveLimits turns configured values into effective limits: 0 means the
// default, a negative value means no limit.
func ResolveLimits(processes, openFiles, fileSizeMB int, separateUser bool) Limits {
	pick := func(v, def int) int {
		switch {
		case v < 0:
			return 0
		case v == 0:
			return def
		}
		return v
	}
	procDefault := 0
	if separateUser {
		procDefault = DefaultProcesses
	}
	return Limits{Processes: pick(processes, procDefault), OpenFiles: pick(openFiles, DefaultOpenFiles), FileSizeMB: max(fileSizeMB, 0)}
}

func (l Limits) String() string {
	f := func(v int, unit string) string {
		if v == 0 {
			return "unlimited"
		}
		return fmt.Sprintf("%d%s", v, unit)
	}
	return fmt.Sprintf("processes %s, open files %s, file size %s", f(l.Processes, ""), f(l.OpenFiles, ""), f(l.FileSizeMB, " MB"))
}

func (l Limits) args() []string {
	var a []string
	if l.Processes > 0 {
		a = append(a, "-nproc", strconv.Itoa(l.Processes))
	}
	if l.OpenFiles > 0 {
		a = append(a, "-nofile", strconv.Itoa(l.OpenFiles))
	}
	if l.FileSizeMB > 0 {
		a = append(a, "-fsize-mb", strconv.Itoa(l.FileSizeMB))
	}
	return a
}

// apply sets the limits on the calling process; children inherit them.
// Soft and hard limit are both set, so the script cannot raise them.
func (l Limits) apply() error {
	set := func(res int, name string, v uint64) error {
		var cur syscall.Rlimit
		if err := syscall.Getrlimit(res, &cur); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		v = min(v, cur.Max) // never ask for more than the inherited hard limit
		if err := syscall.Setrlimit(res, &syscall.Rlimit{Cur: v, Max: v}); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	var errs []string
	if l.Processes > 0 {
		if err := set(rlimitNproc, "RLIMIT_NPROC", uint64(l.Processes)); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if l.OpenFiles > 0 {
		if err := set(syscall.RLIMIT_NOFILE, "RLIMIT_NOFILE", uint64(l.OpenFiles)); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if l.FileSizeMB > 0 {
		if err := set(syscall.RLIMIT_FSIZE, "RLIMIT_FSIZE", uint64(l.FileSizeMB)<<20); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("resource limits: %s", strings.Join(errs, "; "))
	}
	return nil
}

// rlimitNproc is RLIMIT_NPROC on Linux (not exported by package syscall).
const rlimitNproc = 6
