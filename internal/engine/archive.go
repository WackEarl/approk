package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
)

// archiveDir returns <archive>/<YYYY>/<run_id>.
func (e *Engine) archiveDir(runID string, t time.Time) string {
	return filepath.Join(e.cfg.Paths.Archive, t.UTC().Format("2006"), runID)
}

// partRel is the directory of a part below the run archive, relative to it.
func partRel(idx int, p action.Part) string {
	return "parts/" + fmt.Sprintf("%02d-%s", idx+1, p.ID)
}

func partDir(base string, idx int, p action.Part) string {
	return filepath.Join(base, filepath.FromSlash(partRel(idx, p)))
}

// writeArchive copies the submitted definition into the archive. The
// engine later executes only this copy (action.json); the per-script
// files are for humans.
//
// The validator already restricts part IDs and file names, but this is the
// place that writes them, so it checks them again right before use and
// writes through an os.Root, which makes a path that leaves the archive
// impossible instead of merely unlikely.
func writeArchive(dir string, a *action.Action) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	if err := root.WriteFile("action.json", b, 0o400); err != nil {
		return err
	}
	for i, p := range a.Parts {
		if !action.ValidPartID(p.ID) {
			return fmt.Errorf("part %d: invalid id %q", i+1, p.ID)
		}
		pd := partRel(i, p)
		if err := root.MkdirAll(pd, 0o700); err != nil {
			return err
		}
		_, ext, err := executor.Interpreter(p.Language)
		if err != nil {
			ext = p.Language // a declarative language, e.g. code.docker
		}
		if ext != "" && !executor.ValidName(ext) {
			return fmt.Errorf("part %d: invalid language %q", i+1, p.Language)
		}
		files := map[string]string{"code": p.Code, "precheck": p.Precheck}
		if p.Test != nil {
			files["test"] = p.Test.Run
		}
		if p.Revert != nil {
			files["revert"] = p.Revert.Run
			if p.Revert.Test != nil {
				files["revert-test"] = p.Revert.Test.Run
			}
		}
		if p.Backup != nil {
			files["backup"] = p.Backup.Run
			if p.Backup.Test != nil {
				files["backup-test"] = p.Backup.Test.Run
			}
		}
		for name, content := range files {
			if content == "" {
				continue
			}
			if err := root.WriteFile(pd+"/"+name+"."+ext, []byte(content), 0o400); err != nil {
				return err
			}
		}
	}
	if len(a.Files) > 0 {
		if err := root.MkdirAll("files", 0o700); err != nil {
			return err
		}
		for _, f := range a.Files {
			if !action.ValidFileName(f.Name) {
				return fmt.Errorf("file %q: invalid name", f.Name)
			}
			data, err := action.FileData(f)
			if err != nil {
				return err
			}
			if err := root.WriteFile("files/"+f.Name, data, 0o400); err != nil {
				return err
			}
		}
	}
	return nil
}

// ErrArchiveMismatch is wrapped by LoadArchivedAction when the archived
// definition does not match the code hash or the action version of the run.
// A missing archive is fs.ErrNotExist; any other error (permissions, broken
// JSON) is a real failure and is neither of the two.
var ErrArchiveMismatch = errors.New("archive does not match the run")

// LoadArchivedAction reads the archived definition of a run and checks it
// against the run's code hash and action version.
func LoadArchivedAction(r *store.Run) (*action.Action, error) {
	b, err := os.ReadFile(filepath.Join(r.ArchivePath, "action.json"))
	if err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	var a action.Action
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	if got := action.CodeHash(&a); got != r.CodeHash {
		return nil, fmt.Errorf("%w: code hash mismatch: archive %s, run %s", ErrArchiveMismatch, got[:12], r.CodeHash[:12])
	}
	// env and language are not part of the code hash; they are bound through
	// the version, which is recomputed here instead of trusted from the file.
	if r.ActionVersion != "" {
		if got := action.Version(&a); got != r.ActionVersion {
			return nil, fmt.Errorf("%w: action version mismatch: archive %s, run %s", ErrArchiveMismatch, got[:12], r.ActionVersion[:min(12, len(r.ActionVersion))])
		}
	}
	return &a, nil
}

// writeRunJSON stores the run metadata (masked parameters) in the archive.
// It reads the run detached from ctx: it follows a state change that is
// already made, and the archive must show it even when the caller's context
// ended meanwhile.
func (e *Engine) writeRunJSON(ctx context.Context, runID string) {
	r, err := e.store.GetRun(context.WithoutCancel(ctx), runID)
	if err != nil {
		return
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(r.ArchivePath, "run.json"), b, 0o600)
}
