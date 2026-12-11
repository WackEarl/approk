package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"modernc.org/sqlite"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
)

// sqliteCantOpen is the primary result code SQLITE_CANTOPEN. SQLite reports
// it, as "unable to open database file (14)", when the data directory is not
// accessible for the user approk runs as.
const sqliteCantOpen = 14

// checkDataOwner refuses to start when approk's data or archive directory
// does not belong to the user approk runs as, or belongs to the separate
// script user. File modes alone do not protect a directory: its owner can
// change them, so a data directory owned by the script user is readable by
// scripts however strict the mode is.
func checkDataOwner(cfg *config.Config, so executor.SandboxOptions) error {
	return checkDataOwnerAs(cfg, so, os.Geteuid())
}

func checkDataOwnerAs(cfg *config.Config, so executor.SandboxOptions, euid int) error {
	for _, d := range []struct{ what, dir string }{
		{"data directory", cfg.Paths.Data},
		{"archive directory", cfg.Paths.Archive},
	} {
		dir := d.dir
		fi, err := os.Stat(dir)
		if err != nil {
			continue // created or reported elsewhere
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		owner := int64(st.Uid)
		switch {
		case so.RunAs.Set && owner == int64(so.RunAs.UID):
			return fmt.Errorf("%s %s belongs to the script user (uid %d): scripts could read approk's database and keys; give it to the user approk runs as, for example: chown -R %d %s", d.what, dir, owner, euid, dir)
		case owner != int64(euid):
			return fmt.Errorf("%s %s belongs to uid %d, but approk runs as uid %d: approk cannot keep it private; give it to approk's user, for example: chown -R %d %s (in the container image that is 65532:65532)", d.what, dir, owner, euid, euid, dir)
		}
	}
	return nil
}

// dataOpenHint adds the ownership hint to the error of opening the database
// when SQLite cannot open it. That is what a data directory that belongs to
// another user (for example root, after an upgrade of a container that ran
// as root to the non-root image) looks like when approk cannot even look at
// the directory, so the owner check above has nothing to compare.
func dataOpenHint(err error, cfg *config.Config, euid int) error {
	var se *sqlite.Error
	if !errors.As(err, &se) || se.Code()&0xff != sqliteCantOpen {
		return err
	}
	return fmt.Errorf("%w: approk cannot use the data directory %s; it probably belongs to another user or is not writable for uid %d: give it to approk's user, for example: chown -R %d %s (in the container image that is 65532:65532), or start the container with --user 0:0", err, cfg.Paths.Data, euid, euid, cfg.Paths.Data)
}
