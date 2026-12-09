package contrib

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The release notes come from the CHANGELOG.md section of the tag, passed to
// GoReleaser with --release-notes (release.yml). GoReleaser skips its whole
// changelog pipe when changelog.disable is set, and with it the loading of
// that file, so the release body would be empty.
func TestReleaseConfigUsesNotesFile(t *testing.T) {
	b, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Changelog struct {
			Disable string `yaml:"disable"`
		} `yaml:"changelog"`
		Release struct {
			NameTemplate string `yaml:"name_template"`
		} `yaml:"release"`
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if d := strings.TrimSpace(cfg.Changelog.Disable); d != "" && d != "false" {
		t.Errorf("changelog.disable is %q: GoReleaser would ignore --release-notes and publish empty release notes", d)
	}
	if got, want := cfg.Release.NameTemplate, "{{ .ProjectName }} {{ .Tag }}"; got != want {
		t.Errorf("release.name_template = %q, want %q (release title like \"approk v1.0.0-rc1\")", got, want)
	}
}

// The latest released version in CHANGELOG.md has a non-empty section, so
// the next release from that tag would have notes.
func TestLatestChangelogSectionIsNotEmpty(t *testing.T) {
	b, err := os.ReadFile("../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if !strings.HasPrefix(line, "## [") || strings.HasPrefix(line, "## [Unreleased]") {
			continue
		}
		version, _, _ := strings.Cut(strings.TrimPrefix(line, "## ["), "]")
		out, err := exec.Command("bash", "release-notes.sh", version, "../CHANGELOG.md").Output()
		got := string(out)
		if err != nil || strings.TrimSpace(got) == "" {
			t.Fatalf("no release notes for %s: %v", version, err)
		}
		return
	}
	t.Fatal("CHANGELOG.md has no released version")
}
