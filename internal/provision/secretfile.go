package provision

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxSecretBytes bounds a secret file. A password or token is far shorter;
// the limit keeps a wrong path (a log, a device) from being read whole.
const maxSecretBytes = 4096

// Errors of a secret file. They wrap the path (never the content), so that
// the message tells which file is wrong and why.
var (
	// ErrNotAbsolute means the path is relative.
	ErrNotAbsolute = errors.New("the path must be absolute")
	// ErrNotRegular means the path is a directory, a device or a pipe.
	ErrNotRegular = errors.New("not a regular file")
	// ErrTooLarge means the file is larger than a secret can be.
	ErrTooLarge = errors.New("file is too large for a secret")
	// ErrEmptySecret means the file has no content besides whitespace.
	ErrEmptySecret = errors.New("the file is empty")
	// ErrMultiLine means the file has more than one line.
	ErrMultiLine = errors.New("the file must hold one line")
)

// ScriptUser is the user and group scripts run as, when approk runs them
// under a separate user (sandbox.run_as). A secret file that this user can
// read is exposed to every script.
type ScriptUser struct {
	UID, GID uint32
	Set      bool
}

// ReadSecretFile returns the content of the file at path without its
// trailing newline. It also returns a warning when other users can read the
// file (mode, owner and group only; the content is never part of it), or ""
// when the file is private enough.
//
// The error never contains the content: it names the file and the problem.
func ReadSecretFile(path string, script ScriptUser) (secret, warning string, err error) {
	if !filepath.IsAbs(path) {
		return "", "", fmt.Errorf("%s: %w", path, ErrNotAbsolute)
	}
	// Stat before opening: opening a pipe would block.
	fi, err := os.Stat(path)
	if err != nil {
		return "", "", err
	}
	if !fi.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s: %w", path, ErrNotRegular)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSecretBytes+1))
	if err != nil {
		return "", "", err
	}
	if len(b) > maxSecretBytes {
		return "", "", fmt.Errorf("%s: %w (more than %d bytes)", path, ErrTooLarge, maxSecretBytes)
	}
	secret = strings.TrimRight(string(b), "\r\n")
	switch {
	case strings.TrimSpace(secret) == "":
		return "", "", fmt.Errorf("%s: %w", path, ErrEmptySecret)
	case strings.ContainsAny(secret, "\r\n"):
		return "", "", fmt.Errorf("%s: %w", path, ErrMultiLine)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		warning = permissionWarning(path, fi.Mode().Perm(), st.Uid, st.Gid, script)
	}
	return secret, warning, nil
}

// fixHint is appended to every permission warning.
const fixHint = "; use mode 0400 owned by approk's user (65532 in the container image)"

// permissionWarning is the warning for a secret file with the given mode,
// owner and group, or "".
func permissionWarning(path string, mode os.FileMode, owner, group uint32, script ScriptUser) string {
	switch {
	case mode&0o004 != 0:
		return fmt.Sprintf("secret file %s is readable by every user (mode %04o)%s", path, mode, fixHint)
	case script.Set && owner == script.UID && mode&0o400 != 0:
		return fmt.Sprintf("secret file %s belongs to the script user (uid %d, mode %04o): scripts can read it%s", path, owner, mode, fixHint)
	case script.Set && group == script.GID && mode&0o040 != 0:
		return fmt.Sprintf("secret file %s is readable by the script group (gid %d, mode %04o): scripts can read it%s", path, group, mode, fixHint)
	}
	return ""
}
