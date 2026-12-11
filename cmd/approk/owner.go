package main

import (
	"fmt"
	"os"
	"syscall"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
)

// checkDataOwner refuses to start when approk's data or archive directory
// does not belong to the user approk runs as, or belongs to the separate
// script user. File modes alone do not protect a directory: its owner can
// change them, so a data directory owned by the script user is readable by
// scripts however strict the mode is.
func checkDataOwner(cfg *config.Config, so executor.SandboxOptions) error {
	return checkDataOwnerAs(cfg, so, os.Geteuid())
}

func checkDataOwnerAs(cfg *config.Config, so executor.SandboxOptions, euid int) error {
	for _, dir := range []string{cfg.Paths.Data, cfg.Paths.Archive} {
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
			return fmt.Errorf("data directory %s belongs to the script user (uid %d): scripts could read approk's database and keys; give it to the user approk runs as, for example: chown -R %d %s", dir, owner, euid, dir)
		case owner != int64(euid):
			return fmt.Errorf("data directory %s belongs to uid %d, but approk runs as uid %d: approk cannot keep it private; give it to approk's user, for example: chown -R %d %s (in the container image that is 65532:65532)", dir, owner, euid, euid, dir)
		}
	}
	return nil
}
