package main

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/examples"
)

// needLocal are the example actions that run on the executor "local" (type
// script). They load with every configuration that has such an executor
// under that name, whatever else it has (docs/deployment.md, "Example
// actions").
var needLocal = []string{"check-disk-space.yaml", "check-sandbox.yaml"}

// sshVariants are the files of examples/templates/ssh-host-root: the ssh
// variants of the five docker examples and of check-disk-space (which reads
// the file systems of the host instead of the volumes of the container).
// They are templates, so approk never installs them (they run as root on the
// Docker host).
var sshVariants = []string{"approk-doctor.yaml", "approk-logs.yaml", "backup-database.yaml", "check-disk-space.yaml", "restart-approk.yaml", "validate-config.yaml"}

const sshVariantsGlob = "../../examples/templates/ssh-host-root/*.yaml"

func readExample(t *testing.T, elem ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "examples"}, elem...)...))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The ssh variants load with config.container-ssh.yaml and with nothing less:
// the plain container configuration has no executor host-root.
func TestSSHVariantsLoadOnlyWithTheSSHConfiguration(t *testing.T) {
	loaded, failed := validateActions(t, readExample(t, "config.container-ssh.yaml"), sshVariantsGlob)
	slices.Sort(loaded)
	if len(failed) != 0 || !slices.Equal(loaded, sshVariants) {
		t.Errorf("with config.container-ssh.yaml: loaded %v, failed %v, want exactly %v", loaded, failed, sshVariants)
	}
	loaded, failed = validateActions(t, readExample(t, "config.container.yaml"), sshVariantsGlob)
	slices.Sort(failed)
	if len(loaded) != 0 || !slices.Equal(failed, sshVariants) {
		t.Errorf("with config.container.yaml: loaded %v, failed %v; the variants need the executor host-root", loaded, failed)
	}
}

// config.container-ssh.yaml keeps the executor local, so with it the two
// examples that need local load, and the docker examples do not.
func TestSSHConfigurationLoadsTheExamplesThatNeedLocal(t *testing.T) {
	loaded, failed := validateExamples(t, "config.container-ssh.yaml")
	slices.Sort(loaded)
	slices.Sort(failed)
	if !slices.Equal(loaded, needLocal) || !slices.Equal(failed, needDocker) {
		t.Errorf("loaded %v, failed %v, want loaded %v and failed %v", loaded, failed, needLocal, needDocker)
	}
}

// A production configuration of its own (not derived from the container
// configuration) runs check-disk-space and check-sandbox with the executor
// shown in docs/deployment.md, "Example actions": allow_adhoc: false keeps
// ad-hoc scripts off it, the fixed actions run all the same. Without a
// "local" the two do not load, which is the failure the documentation
// explains.
func TestExamplesThatNeedLocalLoadWithTheDocumentedExecutor(t *testing.T) {
	const head = "server:\n  listen: \":8080\"\n  base_url: \"https://approk.example.com\"\npaths:\n  data: /data\n  actions: /actions\n  archive: /archive\nexecutors:\n"
	const ssh = "  host-root:\n    type: ssh\n    allow_adhoc: false\n    host: \"172.17.0.1\"\n    user: root\n    key_file: /keys/id_ed25519\n    known_hosts: /keys/known_hosts\n    wrapper: /usr/local/bin/approk-wrapper\n"
	const local = "  local:\n    type: script\n    work_dir: /work\n    allow_adhoc: false\n"
	glob := filepath.Join("..", "..", "examples", "actions", "*.yaml")

	loaded, failed := validateActions(t, []byte(head+ssh+local), glob)
	slices.Sort(loaded)
	slices.Sort(failed)
	if !slices.Equal(loaded, needLocal) || !slices.Equal(failed, needDocker) {
		t.Errorf("with the executor local: loaded %v, failed %v, want loaded %v and failed %v", loaded, failed, needLocal, needDocker)
	}

	loaded, failed = validateActions(t, []byte(head+ssh), glob)
	if len(loaded) != 0 {
		t.Errorf("without the executor local, %v loaded", loaded)
	}
	want := slices.Concat(needDocker, needLocal)
	slices.Sort(want)
	slices.Sort(failed)
	if !slices.Equal(failed, want) {
		t.Errorf("without the executor local: failed %v, want %v", failed, want)
	}
}

// config.container-ssh.yaml is config.container.yaml plus the executor
// host-root: the rest must not drift apart.
func TestContainerSSHConfigExtendsTheContainerConfig(t *testing.T) {
	code := func(name string) string {
		var keep []string
		for line := range strings.SplitSeq(string(readExample(t, name)), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") && line != "" {
				keep = append(keep, line)
			}
		}
		return strings.Join(keep, "\n")
	}
	// The one deliberate difference: the executor local of the ssh file
	// takes no ad-hoc scripts (the image configuration allows them to try).
	plain := strings.Replace(code("config.container.yaml"), "allow_adhoc: true", "allow_adhoc: false", 1)
	withSSH := code("config.container-ssh.yaml")
	head, _, ok := strings.Cut(withSSH, "\n  host-root:\n")
	if !ok || strings.TrimSpace(head) != strings.TrimSpace(plain) {
		t.Errorf("config.container-ssh.yaml must start with the content of config.container.yaml, then add the executor host-root.\nplain:\n%s\nwith ssh:\n%s", plain, withSSH)
	}
	// The executor runs code as root on the host: no ad-hoc scripts there.
	if _, tail, _ := strings.Cut(withSSH, "\n  host-root:\n"); !regexp.MustCompile(`(?m)^    allow_adhoc: false\s*(#.*)?$`).MatchString(tail) {
		t.Errorf("the executor host-root must have the line allow_adhoc: false:\n%s", tail)
	}
}

// The ssh variants stand for the docker examples of the same name (same id,
// same group) and are never part of what approk installs: an action that
// runs as root on the host must not appear in an empty actions directory.
func TestSSHVariantsAreTemplatesOfTheDockerExamples(t *testing.T) {
	files, err := filepath.Glob(sshVariantsGlob)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, filepath.Base(f))
	}
	slices.Sort(names)
	want := slices.Concat(needDocker, []string{"check-disk-space.yaml"})
	slices.Sort(want)
	if !slices.Equal(names, sshVariants) || !slices.Equal(sshVariants, want) {
		t.Fatalf("variants %v, want %v: one variant per docker example and one for check-disk-space", names, want)
	}
	idRE := regexp.MustCompile(`(?m)^id: (\S+)$`)
	for _, name := range names {
		variant := string(readExample(t, "templates", "ssh-host-root", name))
		docker := string(readExample(t, "actions", name))
		if a, b := idRE.FindString(variant), idRE.FindString(docker); a == "" || a != b {
			t.Errorf("%s: id %q, the docker example has %q", name, a, b)
		}
		for _, line := range []string{"group: setup", "approval: required"} {
			if !strings.Contains(variant, "\n"+line+"\n") {
				t.Errorf("%s: missing %q", name, line)
			}
		}
		if strings.Contains(variant, "executor: docker") || !strings.Contains(variant, "executor: host-root") {
			t.Errorf("%s: must run on the executor host-root only", name)
		}
		// What a docker example limits, its variant limits too, with the
		// same numbers (backup 6 per hour, restart 4 per hour).
		rateRE := regexp.MustCompile(`(?m)^rate_limit: .*$`)
		if a, b := rateRE.FindString(variant), rateRE.FindString(docker); a != b {
			t.Errorf("%s: %q, the example has %q", name, a, b)
		}
		// The categories decide what the approver has to confirm (a second
		// time for irreversible), so they stay those of the example.
		catRE := regexp.MustCompile(`(?m)^    category: (\S+)$`)
		var cv, cd []string
		for _, m := range catRE.FindAllStringSubmatch(variant, -1) {
			cv = append(cv, m[1])
		}
		for _, m := range catRE.FindAllStringSubmatch(docker, -1) {
			cd = append(cd, m[1])
		}
		if !slices.Equal(cv, cd) || len(cv) == 0 {
			t.Errorf("%s: categories %v, the example has %v", name, cv, cd)
		}
		if strings.Contains(docker, "restarts_approk: true") != strings.Contains(variant, "restarts_approk: true") {
			t.Errorf("%s: restarts_approk differs from the docker example", name)
		}
	}
	// Nothing embedded runs on host-root.
	err = fs.WalkDir(examples.Actions(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(examples.Actions(), p)
		if err == nil && strings.Contains(string(b), "host-root") {
			t.Errorf("%s: an example that approk installs must not name the executor host-root", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The variants run as root on the host, and no test can run them there: pin
// what they run. Per file, the docker subcommands that may appear and the
// commands that must appear; no variant deletes, moves or kills anything.
func TestSSHVariantsRunOnlyTheExpectedCommands(t *testing.T) {
	type want struct {
		docker []string // the docker subcommands of the file, sorted
		must   []string // text that has to be in the file
	}
	wants := map[string]want{
		"approk-doctor.yaml":    {[]string{"exec"}, []string{"docker exec approk approk doctor"}},
		"validate-config.yaml":  {[]string{"exec"}, []string{"docker exec approk approk validate"}},
		"approk-logs.yaml":      {[]string{"logs"}, []string{"docker logs --tail 200 approk"}},
		"backup-database.yaml":  {[]string{"exec"}, []string{"approk backup /data/backup/approk-", "ls -lt /data/backup"}},
		"restart-approk.yaml":   {[]string{"exec", "inspect", "restart"}, []string{"docker exec approk approk validate", "docker restart approk", "State.Health.Status", "-lt 180"}},
		"check-disk-space.yaml": {nil, []string{"df -hP", "df -iP", "df -kP", "exit low", `exit "$rc"`}},
	}
	if len(wants) != len(sshVariants) {
		t.Fatalf("%d variants, %d expectations: every variant needs one", len(sshVariants), len(wants))
	}
	dockerRE := regexp.MustCompile(`\bdocker\s+(\w+)`)
	destructiveRE := regexp.MustCompile(`\b(rm|mv|dd|kill|pkill|chmod|chown|mkfs|truncate|shred|tee|sudo|curl|wget)\b`)
	for name, w := range wants {
		// The code and the tests, not the prose of title, purpose and description.
		var lines []string
		for line := range strings.SplitSeq(string(readExample(t, "templates", "ssh-host-root", name)), "\n") {
			if !regexp.MustCompile(`^(description|title|purpose):`).MatchString(strings.TrimSpace(line)) {
				lines = append(lines, line)
			}
		}
		text := strings.Join(lines, "\n")
		var got []string
		for _, m := range dockerRE.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(got, m[1]) {
				got = append(got, m[1])
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, w.docker) {
			t.Errorf("%s: docker subcommands %v, want %v", name, got, w.docker)
		}
		for _, s := range w.must {
			if !strings.Contains(text, s) {
				t.Errorf("%s: %q is missing", name, s)
			}
		}
		if m := destructiveRE.FindString(text); m != "" {
			t.Errorf("%s: %q does not belong into a variant (it runs as root on the host)", name, m)
		}
	}
}

// Reading the variants must not make the approver see a warning that is not
// true: the only note is the restart of approk itself.
func TestSSHVariantsGiveOnlyTheRestartWarning(t *testing.T) {
	_, _, out := validateActionsOutput(t, readExample(t, "config.container-ssh.yaml"), sshVariantsGlob)
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, "warning") && !strings.Contains(line, "restarts approk itself") && !strings.Contains(line, "server.base_url") {
			t.Errorf("unexpected warning: %s", line)
		}
	}
	if !strings.Contains(out, "restarts approk itself") {
		t.Errorf("no warning about the restart of approk in:\n%s", out)
	}
}

// codeBlock returns the code of the first part of a variant, without the
// indent of the YAML block.
func codeBlock(t *testing.T, name string) string {
	t.Helper()
	text := string(readExample(t, "templates", "ssh-host-root", name))
	_, rest, ok := strings.Cut(text, "\n    code: |\n")
	if !ok {
		t.Fatalf("%s: no code block", name)
	}
	var out []string
	for line := range strings.SplitSeq(rest, "\n") {
		if line != "" && !strings.HasPrefix(line, "      ") {
			break
		}
		out = append(out, strings.TrimPrefix(line, "      "))
	}
	return strings.Join(out, "\n")
}

// The code of check-disk-space runs here with a df that is a stand-in: the
// run fails when a file system is nearly full and when df itself fails (a
// stale mount), and only then.
func TestSSHCheckDiskSpaceFailsWhenDfFails(t *testing.T) {
	for _, tool := range []string{"bash", "awk", "sort"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s: %v", tool, err)
		}
	}
	dir := t.TempDir()
	// The stand-in df shows one file system with 10% free (of 1000 blocks)
	// and fails for the option named in DF_FAIL.
	fakeDF := "#!/bin/sh\n" +
		"if [ \"$1\" = \"$DF_FAIL\" ]; then echo \"df: cannot read\" >&2; exit 1; fi\n" +
		"echo 'Filesystem 1024-blocks Used Available Capacity Mounted on'\n" +
		"echo '/dev/fake 1000 900 100 90% /'\n"
	if err := os.WriteFile(filepath.Join(dir, "df"), []byte(fakeDF), 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "check.sh")
	if err := os.WriteFile(script, []byte(codeBlock(t, "check-disk-space.yaml")), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		min     string
		dfFail  string
		wantOK  bool
		wantOut string
	}{
		{"enough space", "5", "", true, "ok: every file system has enough free space"},
		{"default limit", "", "", true, "ok: every file system has enough free space"},
		{"nearly full", "20", "", false, "LOW: / has only 10% free"},
		{"df -h fails", "5", "-hP", false, ""},
		{"df -i fails", "5", "-iP", false, ""},
		{"df -k fails", "5", "-kP", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", script)
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "DF_FAIL=" + tc.dfFail}
			if tc.min != "" {
				cmd.Env = append(cmd.Env, "APPROK_PARAM_MIN_FREE_PERCENT="+tc.min)
			}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantOK {
				t.Errorf("success = %v, want %v:\n%s", err == nil, tc.wantOK, out)
			}
			if !strings.Contains(string(out), tc.wantOut) {
				t.Errorf("output lacks %q:\n%s", tc.wantOut, out)
			}
		})
	}
}
