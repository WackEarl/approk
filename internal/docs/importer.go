package docs

import (
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"

	"github.com/WackEarl/approk/internal/action"
)

// clientDirName is what a client name must look like to be a directory name.
var clientDirName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// readImport reads an image the client put below <importDir>/<client>/. The
// path is relative to that directory. Everything is read through os.Root, so
// "..", absolute paths and symlinks that leave the client's directory are
// refused; only regular files are read, at most limit bytes. Nothing is
// written, moved or removed. Every failure says the same thing, so the
// answer does not tell what exists outside the directory.
func (s *Store) readImport(client, rel string, limit int) ([]byte, error) {
	if s.importDir == "" {
		return nil, invalid("path attachments are not enabled (documents.import_dir is not set)")
	}
	notFound := invalid("path %q: not found or not allowed", rel)
	if !clientDirName.MatchString(client) || rel == "" || strings.ContainsFunc(rel, unwantedInPath) {
		return nil, notFound
	}
	base, err := os.OpenRoot(s.importDir)
	if err != nil {
		return nil, notFound
	}
	defer base.Close()
	root, err := base.OpenRoot(client)
	if err != nil {
		return nil, notFound
	}
	defer root.Close()
	// O_NONBLOCK: opening a FIFO without a writer would otherwise wait for
	// ever and hold the request; the regular-file check below refuses it.
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, notFound
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, notFound
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, notFound
	}
	if len(b) > limit {
		return nil, invalid("path %q: the file is larger than %d bytes", rel, limit)
	}
	return b, nil
}

// unwantedInPath reports a character no import path may hold: it would not
// read as written in the audit entry. NUL is one of the hidden characters.
func unwantedInPath(r rune) bool {
	return r == '\n' || r == '\t' || action.IsHiddenControl(r)
}

// baseName is the file name of a relative path, used as the attachment name
// when none is given.
func baseName(rel string) string {
	if i := strings.LastIndexAny(rel, "/\\"); i >= 0 {
		return rel[i+1:]
	}
	return rel
}
