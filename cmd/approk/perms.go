package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
)

// privateUmask sets umask 077 and returns the function that restores the old
// one. Call it only while no other goroutine creates files: the umask is
// per process.
func privateUmask() (restore func()) {
	old := syscall.Umask(0o077)
	return func() { syscall.Umask(old) }
}

// backup writes a copy of the database to path. The database itself stays as
// it is, also when its schema is older or newer than the one of this version.
// A missing directory is created private (0700): backups hold password hashes
// and sealed secrets.
func (a *app) backup(ctx context.Context, path string) error {
	cfg, err := a.config()
	if err != nil {
		return err
	}
	src := databasePath(cfg)
	if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no database at %s, nothing to back up", src)
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return snapshot(ctx, src, path)
}

// scriptWorkBases lists the work directories of the script executors.
func scriptWorkBases(cfg *config.Config) []string {
	var out []string
	for _, alias := range sortedAliases(cfg) {
		ec := cfg.Executors[alias]
		if ec.Type != "script" {
			continue
		}
		base := ec.WorkDir
		if base == "" {
			base = filepath.Join(cfg.Paths.Data, "work", alias)
		}
		if abs, err := filepath.Abs(base); err == nil {
			base = abs
		}
		out = append(out, base)
	}
	return out
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// protectData makes approk's own files private to approk's user: the data
// directory (0700), everything in it (files 0600, directories 0700) and the
// archive directory (0700). What is too open is tightened and logged as a
// warning.
//
// One exception is made for scripts that run as a separate user: their work
// directories need a searchable (0711, not listable) path. When a work
// directory is inside the data directory, the data directory keeps the
// search bit for others and the work tree is left to the executor; the
// warning says how to avoid that (work_dir outside the data directory).
func protectData(cfg *config.Config, so executor.SandboxOptions, log *slog.Logger) {
	data, err := filepath.Abs(cfg.Paths.Data)
	if err != nil {
		data = cfg.Paths.Data
	}
	var skip []string // work trees of the script executors, below the data directory
	if so.RunAs.Set {
		for _, b := range scriptWorkBases(cfg) {
			if within(b, data) {
				skip = append(skip, b)
			}
		}
	}
	want := os.FileMode(0o700)
	if len(skip) > 0 {
		want = 0o711
		log.Warn("sandbox: a script work directory is inside the data directory, so the data directory stays searchable (0711) for the script user; set work_dir of the script executor outside of it to make it 0700 (see docs/deployment.md)", "data", data)
	}
	tighten := func(p string, was, now fs.FileMode) {
		if err := os.Chmod(p, now); err != nil {
			log.Warn("permissions: cannot restrict a path that is too open", "path", p, "mode", was.String(), "want", now.String(), "error", err)
			return
		}
		log.Warn("permissions: restricted a path that was too open", "path", p, "was", was.String(), "now", now.String())
	}
	if fi, err := os.Stat(data); err == nil && fi.Mode().Perm() != want {
		tighten(data, fi.Mode().Perm(), want)
	}
	_ = filepath.WalkDir(data, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == data {
			return nil //nolint:nilerr // best effort: an unreadable entry is skipped, the walk goes on
		}
		if slices.Contains(skip, p) {
			return filepath.SkipDir
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // never follow links
		}
		fi, err := d.Info()
		if err != nil {
			return nil //nolint:nilerr // vanished while walking
		}
		switch perm := fi.Mode().Perm(); {
		case d.IsDir() && perm != 0o700:
			tighten(p, perm, 0o700)
		case fi.Mode().IsRegular() && perm&0o077 != 0:
			tighten(p, perm, perm&^0o077)
		}
		return nil
	})
	if fi, err := os.Stat(cfg.Paths.Archive); err == nil && fi.Mode().Perm() != 0o700 {
		tighten(cfg.Paths.Archive, fi.Mode().Perm(), 0o700)
	}
}
