package action

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A part takes part in a dry run only with an explicit dry_run: true, in
// YAML and in JSON.
func TestDryRunIsOptIn(t *testing.T) {
	for _, tc := range []struct {
		name, yaml, json string
		want             bool
	}{
		{"missing", "", "", false},
		{"true", "    dry_run: true\n", `, "dry_run": true`, true},
		{"false", "    dry_run: false\n", `, "dry_run": false`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := ParseYAML([]byte(goldenMinimal+tc.yaml), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if got := a.Parts[0].DryRunEnabled(); got != tc.want {
				t.Errorf("YAML: DryRunEnabled() = %v, want %v", got, tc.want)
			}
			var p Part
			if err := json.Unmarshal([]byte(`{"id": "a"`+tc.json+`}`), &p); err != nil {
				t.Fatal(err)
			}
			if got := p.DryRunEnabled(); got != tc.want {
				t.Errorf("JSON: DryRunEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAnyDryRun(t *testing.T) {
	on, off, missing := Part{DryRun: new(true)}, Part{DryRun: new(false)}, Part{}
	for _, tc := range []struct {
		name  string
		parts []Part
		want  bool
	}{
		{"no parts", nil, false},
		{"none", []Part{missing, off}, false},
		{"one", []Part{missing, off, on}, true},
		{"all", []Part{on, on}, true},
	} {
		if got := (&Action{Parts: tc.parts}).AnyDryRun(); got != tc.want {
			t.Errorf("%s: AnyDryRun() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The binding hash still counts a missing dry_run as true, the default when
// the hash was defined: an update leaves approved runs valid. The values are
// those of 1.2.1. The version of the action, which is part of the binding,
// tells the three definitions apart.
func TestBindingHashKeepsTheOldDryRunDefault(t *testing.T) {
	hash := func(dryRun *bool, version string) string {
		a := goldenAction(t, goldenMinimal)
		a.Parts[0].DryRun = dryRun
		a.Version = Version(a)
		if version != "" {
			a.Version = version
		}
		return BindingHash(CodeHash(a), a, nil, nil, nil, Decision{})
	}
	for name, tc := range map[string]struct {
		dryRun *bool
		want   string
	}{
		"missing": {nil, "fceb6358f8a10507a036a8c278e1893cd4b82ec5e7508e4e3f6f4165d656715d"},
		"true":    {new(true), "f81618aefc6cc867429470cfed473e2285faa668a6e3033a547d67e99e8f4da6"},
		"false":   {new(false), "476cf2ca4cd2dfee7233affea967addc38993dda9702358ec8a55c66a602b8ac"},
	} {
		if got := hash(tc.dryRun, ""); got != tc.want {
			t.Errorf("%s: BindingHash() = %s, want %s", name, got, tc.want)
		}
	}
	if hash(nil, "v") != hash(new(true), "v") || hash(nil, "v") == hash(new(false), "v") {
		t.Error("with the same version, a missing dry_run must hash like true and unlike false")
	}
}

// A script part that opts in without reading APPROK_DRY_RUN in its code gets
// a warning: the dry run would make the real change.
func TestDryRunWarning(t *testing.T) {
	const reads = "[ \"$APPROK_DRY_RUN\" = 1 ] && exit 0\ntrue\n"
	docker := opts()
	docker.Executors["docker"] = ExecutorInfo{AllowAdhoc: true, Language: "docker", Plan: func(string) ([]string, error) { return nil, nil }}
	for _, tc := range []struct {
		name   string
		change func(*Part)
		want   bool
	}{
		{"true without the variable", func(p *Part) { p.DryRun = new(true) }, true},
		{"true with the variable", func(p *Part) { p.DryRun, p.Code = new(true), reads }, false},
		{"the variable only in test, precheck and revert", func(p *Part) {
			p.DryRun, p.Category = new(true), Reversible
			p.Precheck, p.Test, p.Revert = reads, &Script{Run: reads}, &Step{Run: reads, Test: &Script{Run: reads}}
		}, true},
		{"the variable only in backup", func(p *Part) {
			p.DryRun, p.Category, p.Revert = new(true), Irreversible, nil
			p.Test, p.Backup = &Script{Run: "true"}, &Step{Run: reads, Test: &Script{Run: reads}}
		}, true},
		{"missing", func(*Part) {}, false},
		{"false", func(p *Part) { p.DryRun = new(false) }, false},
		{"docker", func(p *Part) { p.DryRun, p.Executor, p.Language = new(true), "docker", "docker" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := invisibleBase()
			tc.change(&a.Parts[0])
			res, err := Validate(a, docker)
			if err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("part 1 (%s): dry_run: true, but the code never reads APPROK_DRY_RUN; a dry run would run it for real", a.Parts[0].ID)
			n := 0
			for _, w := range res.Warnings {
				if w == want {
					n++
				} else if strings.Contains(w, "dry_run") {
					t.Errorf("another warning about the dry run: %q", w)
				}
			}
			if n > 1 || (n == 1) != tc.want {
				t.Errorf("%d warnings, want one: %v; %q", n, tc.want, res.Warnings)
			}
		})
	}
}

func TestDescribeDryRunWarnings(t *testing.T) {
	d := DescribeWarnings([]string{fmt.Sprintf(warnDryRunCode, "part 1 (a)"), WarnNoDryRun})
	if d.Headline != "2 warnings: dry run" || d.Items[0].Part != "part 1 (a)" || d.Items[1].Part != "" {
		t.Errorf("digest %+v", d)
	}
	for _, it := range d.Items {
		if it.Kind != "dry run" || it.Text == it.Raw {
			t.Errorf("%q was read as %+v", it.Raw, it)
		}
	}
}
