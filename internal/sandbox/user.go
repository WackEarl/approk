package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// DefaultUID and DefaultGID are used by run_as "auto" when approk runs as
// root. The container image creates the user approk-run with these IDs.
const (
	DefaultUID = 10001
	DefaultGID = 10001
)

// RunAs is the user the script executor starts scripts as. A zero value
// means scripts run as the approk user itself.
type RunAs struct {
	UID, GID uint32
	Set      bool
}

func (r RunAs) String() string {
	if !r.Set {
		return "same user as approk"
	}
	return fmt.Sprintf("%d:%d", r.UID, r.GID)
}

// ParseRunAs resolves the setting sandbox.run_as for a process with the
// effective UID euid:
//
//	"" or "auto": DefaultUID:DefaultGID when approk runs as root, otherwise
//	              the approk user itself (reported as a warning)
//	"none":       always the approk user itself
//	"UID:GID":    that user; approk must run as root
func ParseRunAs(s string, euid int) (RunAs, error) {
	switch s {
	case "", "auto":
		if euid == 0 {
			return RunAs{UID: DefaultUID, GID: DefaultGID, Set: true}, nil
		}
		return RunAs{}, nil
	case "none":
		return RunAs{}, nil
	}
	u, g, ok := strings.Cut(s, ":")
	uid, err1 := strconv.ParseUint(u, 10, 32)
	gid, err2 := strconv.ParseUint(g, 10, 32)
	if !ok || err1 != nil || err2 != nil {
		return RunAs{}, fmt.Errorf("sandbox.run_as: %q is not auto, none or UID:GID", s)
	}
	if uid == 0 || gid == 0 {
		return RunAs{}, errors.New("sandbox.run_as: UID and GID must not be 0")
	}
	if euid != 0 {
		return RunAs{}, fmt.Errorf("sandbox.run_as %s needs approk to run as root in its container (it switches the user when it starts a script)", s)
	}
	return RunAs{UID: uint32(uid), GID: uint32(gid), Set: true}, nil
}

// Readable reports whether the user uid:gid (without supplementary groups
// or capabilities) can read path: every directory on the way must be
// searchable and the file itself readable.
func Readable(path string, uid, gid uint32) (bool, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return false, err
	}
	dir := "/"
	for part := range strings.SplitSeq(strings.TrimPrefix(filepath.Dir(abs), "/"), "/") {
		if part != "" {
			dir = filepath.Join(dir, part)
		}
		ok, err := allowed(dir, uid, gid, 1)
		if err != nil || !ok {
			return false, err
		}
	}
	return allowed(abs, uid, gid, 4)
}

// allowed checks one permission bit (4 read, 1 search/execute).
func allowed(path string, uid, gid uint32, bit os.FileMode) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false, fmt.Errorf("%s: no owner information", path)
	}
	m := fi.Mode().Perm()
	switch {
	case st.Uid == uid:
		return m&(bit<<6) != 0, nil
	case st.Gid == gid:
		return m&(bit<<3) != 0, nil
	}
	return m&bit != 0, nil
}

// Within reports the first dir of dirs that contains path (or is path).
func Within(path string, dirs []string) (string, bool) {
	p := filepath.Clean(path)
	for _, d := range dirs {
		d = filepath.Clean(d)
		if p == d || d == "/" || strings.HasPrefix(p, d+"/") {
			return d, true
		}
	}
	return "", false
}
