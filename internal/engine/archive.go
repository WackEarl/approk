package engine

import (
	"encoding/json"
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

func partDir(base string, idx int, p action.Part) string {
	return filepath.Join(base, "parts", fmt.Sprintf("%02d-%s", idx+1, p.ID))
}

// writeArchive copies the submitted definition into the archive. The
// engine later executes only this copy (action.json); the per-script
// files are for humans.
func writeArchive(dir string, a *action.Action) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "action.json"), b, 0o400); err != nil {
		return err
	}
	for i, p := range a.Parts {
		pd := partDir(dir, i, p)
		if err := os.MkdirAll(pd, 0o700); err != nil {
			return err
		}
		_, ext, err := executor.Interpreter(p.Language)
		if err != nil {
			ext = p.Language // a declarative language, e.g. code.docker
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
			if err := os.WriteFile(filepath.Join(pd, name+"."+ext), []byte(content), 0o400); err != nil {
				return err
			}
		}
	}
	if len(a.Files) > 0 {
		fd := filepath.Join(dir, "files")
		if err := os.MkdirAll(fd, 0o700); err != nil {
			return err
		}
		for _, f := range a.Files {
			data, err := action.FileData(f)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(fd, f.Name), data, 0o400); err != nil {
				return err
			}
		}
	}
	return nil
}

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
		return nil, fmt.Errorf("code hash mismatch: archive %s, run %s", got[:12], r.CodeHash[:12])
	}
	// env and language are not part of the code hash; they are bound through
	// the version, which is recomputed here instead of trusted from the file.
	if r.ActionVersion != "" {
		if got := action.Version(&a); got != r.ActionVersion {
			return nil, fmt.Errorf("action version mismatch: archive %s, run %s", got[:12], r.ActionVersion[:min(12, len(r.ActionVersion))])
		}
	}
	return &a, nil
}

// writeRunJSON stores the run metadata (masked parameters) in the archive.
func (e *Engine) writeRunJSON(runID string) {
	r, err := e.store.GetRun(runID)
	if err != nil {
		return
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(r.ArchivePath, "run.json"), b, 0o600)
}
