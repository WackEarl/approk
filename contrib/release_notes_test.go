package contrib

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const changelog = `# Changelog

## [Unreleased]

### Added

- not released yet

## [1.2.0] - 2026-01-02

Intro line.

### Fixed

- fix B

## [1.2.0-rc1] - 2026-01-01

- rc note

## [1.1.0] - 2025-12-01

## [1.0.0] - 2025-11-01

- first
`

func notes(t *testing.T, version string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	p := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(p, []byte(changelog), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "release-notes.sh", version, p).Output()
	return string(out), err
}

func TestReleaseNotesTakeOneSection(t *testing.T) {
	for _, c := range []struct{ version, want string }{
		{"v1.2.0", "Intro line.\n\n### Fixed\n\n- fix B\n"},
		{"1.2.0", "Intro line.\n\n### Fixed\n\n- fix B\n"},
		{"v1.2.0-rc1", "- rc note\n"},
		{"v1.0.0", "- first\n"},
	} {
		got, err := notes(t, c.version)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q (%v), want %q", c.version, got, err, c.want)
		}
	}
}

func TestReleaseNotesFailWithoutNotes(t *testing.T) {
	for _, version := range []string{"v9.9.9", "v1.1.0", "v1.2", "v1"} {
		if got, err := notes(t, version); err == nil {
			t.Errorf("%s: no error, got %q", version, got)
		}
	}
	if got, _ := notes(t, "v1.2.0"); strings.Contains(got, "not released yet") {
		t.Error("the Unreleased section leaked into a release")
	}
}
