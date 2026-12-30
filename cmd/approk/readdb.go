package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

// databasePath is where the database of a configuration is.
func databasePath(cfg *config.Config) string { return filepath.Join(cfg.Paths.Data, "approk.db") }

// readAttempts is how often readDatabase starts over when the database of a
// stopped service changes while it is read.
const readAttempts = 3

// afterRead is called between reading the database of a stopped service and
// checking that it is still unchanged. Tests start a service there.
var afterRead = func() {}

// readDatabase calls read with the database at src opened for reading only,
// and creates, changes and deletes nothing next to it. A missing database is
// an error that matches fs.ErrNotExist.
//
// A service that is stopped has no -wal and -shm file. An ordinary read-only
// connection would create them and could not remove them again, and removing
// them by hand could hit those of a service that has just started. So the
// database is read as immutable, which needs neither file but takes no locks
// either: when it changed meanwhile, or one of the files appeared, the result
// is dropped with discard and the read starts over. When one of the files is
// there from the beginning, the locks of SQLite do the work.
func readDatabase(ctx context.Context, src string, read func(*store.Store) error, discard func()) error {
	// SQLite follows a symbolic link and keeps the -wal and -shm files next to
	// the real file, so that is where to look for them.
	path, err := filepath.EvalSymlinks(src)
	if err != nil {
		return err
	}
	for range readAttempts {
		before, err := os.Stat(path)
		if err != nil {
			return err
		}
		inUse, err := hasWALFiles(path)
		if err != nil {
			return err
		}
		if inUse {
			return readWith(ctx, path, store.OpenReadOnly, read)
		}
		readErr := readWith(ctx, path, store.OpenImmutable, read)
		afterRead()
		same, err := unchanged(path, before)
		if err == nil && same {
			return readErr
		}
		if readErr == nil {
			discard()
		}
		if err != nil {
			return err
		}
	}
	return fmt.Errorf("database %s changed during each of %d attempts to read it; try again", src, readAttempts)
}

func readWith(ctx context.Context, src string, open func(context.Context, string) (*store.Store, error), read func(*store.Store) error) error {
	ro, err := open(ctx, src)
	if err != nil {
		return fmt.Errorf("open database %s: %w", src, err)
	}
	defer ro.Close()
	return read(ro)
}

// hasWALFiles reports whether the database at src has a -wal or -shm file.
func hasWALFiles(src string) (bool, error) {
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(src + suffix); err == nil {
			return true, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// unchanged reports whether the database at src is still the file described by
// before and still has no -wal and -shm file.
func unchanged(src string, before fs.FileInfo) (bool, error) {
	if inUse, err := hasWALFiles(src); err != nil || inUse {
		return false, err
	}
	now, err := os.Stat(src)
	if err != nil {
		return false, err
	}
	return os.SameFile(before, now) && now.Size() == before.Size() && now.ModTime().Equal(before.ModTime()), nil
}

// snapshot writes a consistent copy of the database at src to the new file
// dst. The copy keeps the schema version of the source.
func snapshot(ctx context.Context, src, dst string) error {
	return readDatabase(ctx, src, func(ro *store.Store) error {
		if err := ro.Backup(ctx, dst); err != nil {
			return fmt.Errorf("copy database %s: %w", src, err)
		}
		return nil
	}, func() { _ = os.Remove(dst) }) // only after a Backup that succeeded, so dst is ours
}

// refuseOldSchema returns an error when the database at src has an older
// schema than this version: opening it would migrate it, and the version that
// the service runs could not start with it any more. A database that is
// missing or was never migrated is fine, opening it sets it up.
func refuseOldSchema(ctx context.Context, src string) error {
	var version int
	err := readDatabase(ctx, src, func(ro *store.Store) error {
		var err error
		if version, err = ro.SchemaVersion(ctx); err != nil {
			return fmt.Errorf("read database %s: %w", src, err)
		}
		return nil
	}, func() {})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	latest, err := store.LatestSchema()
	if err != nil {
		return err
	}
	if version > 0 && version < latest {
		return fmt.Errorf("database schema version %d is older than this binary (%d): start the service with this version first, it migrates the database (nothing was changed)", version, latest)
	}
	return nil
}
