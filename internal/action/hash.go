package action

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

func sum(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain structs are hashed
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// The hashes below are stored (saved versions, approvals, runs, archives), so
// their format is fixed: each one is the SHA-256, as lower-case hex, of the
// json.Marshal of a Go value, which makes the json names, the order of the
// struct fields and omitempty/omitzero part of the format. A new field must
// be omitted while it has its zero value (as restarts_approk and
// approval_until are), or every stored hash stops matching. The golden values
// in hash_golden_test.go catch such a change; SPEC 4.7 describes what is
// bound.

// Version is a hash over the canonical definition of an action: the action as
// JSON without Version, Source, VersionNo and the live Status.
func Version(a *Action) string {
	c := *a
	c.Version, c.Source, c.VersionNo = "", "", 0
	c.Status = nil // live status needs no approval and is not part of the version
	return sum(c)
}

type codePart struct {
	ID         string `json:"id"`
	Code       string `json:"code"`
	Precheck   string `json:"precheck"`
	Test       string `json:"test"`
	Revert     string `json:"revert"`
	RevertTest string `json:"revert_test"`
	Backup     string `json:"backup"`
	BackupTest string `json:"backup_test"`
}

type codeFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

func scriptRun(s *Script) string {
	if s == nil {
		return ""
	}
	return s.Run
}

// CodeHash is the SHA-256 over every script of every part (code, precheck,
// test, revert, backup and their tests, by part ID and in the order of the
// action) plus the files (name and SHA-256 of the decoded content, sorted by
// name). Nothing else of the definition is in it. It is fixed when a run is
// created.
func CodeHash(a *Action) string {
	var c struct {
		Parts []codePart `json:"parts"`
		Files []codeFile `json:"files"`
	}
	for _, p := range a.Parts {
		cp := codePart{ID: p.ID, Code: p.Code, Precheck: p.Precheck, Test: scriptRun(p.Test)}
		if p.Revert != nil {
			cp.Revert, cp.RevertTest = p.Revert.Run, scriptRun(p.Revert.Test)
		}
		if p.Backup != nil {
			cp.Backup, cp.BackupTest = p.Backup.Run, scriptRun(p.Backup.Test)
		}
		c.Parts = append(c.Parts, cp)
	}
	for _, f := range a.Files {
		data, _ := FileData(f)
		h := sha256.Sum256(data)
		c.Files = append(c.Files, codeFile{Name: f.Name, SHA256: hex.EncodeToString(h[:])})
	}
	sort.Slice(c.Files, func(i, j int) bool { return c.Files[i].Name < c.Files[j].Name })
	return sum(c)
}

// Decision is what a human confirmed when approving.
type Decision struct {
	Categories    map[string]Category `json:"categories"`
	BackupEnabled bool                `json:"backup_enabled"`
}

type bindingPart struct {
	ID       string   `json:"id"`
	Category Category `json:"category"`
	Executor string   `json:"executor"`
	Targets  []string `json:"targets"`
	Timeouts []string `json:"timeouts"`
	DryRun   bool     `json:"dry_run"`
	Sandbox  string   `json:"sandbox"`
	// RestartsApprok is left out when false, so the hashes of parts that do
	// not restart approk stay what they were.
	RestartsApprok bool `json:"restarts_approk,omitempty"`
}

func timeouts(p Part) []string {
	t := []string{p.Timeout.String()}
	add := func(s *Script) {
		if s != nil {
			t = append(t, s.Timeout.String(), s.Interval.String(), jsonInt(s.Retries))
		}
	}
	add(p.Test)
	if p.Revert != nil {
		t = append(t, p.Revert.Timeout.String())
		add(p.Revert.Test)
	}
	if p.Backup != nil {
		t = append(t, p.Backup.Timeout.String())
		add(p.Backup.Test)
	}
	return t
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

// BindingHash binds an approval to the code hash, the action, executors,
// resolved targets, time limits, parameter values, the configured sandbox
// of each part's executor and the human decisions (confirmed categories,
// backup choice). targets and isolation map part IDs to resolved targets
// and to the configured confinement (executor.Isolation).
func BindingHash(codeHash string, a *Action, params map[string]string, targets map[string][]string, isolation map[string]string, d Decision) string {
	var b struct {
		CodeHash      string            `json:"code_hash"`
		ActionID      string            `json:"action_id"`
		ActionVersion string            `json:"action_version"`
		Params        map[string]string `json:"params"`
		Parts         []bindingPart     `json:"parts"`
		BackupEnabled bool              `json:"backup_enabled"`
	}
	b.CodeHash, b.ActionID, b.ActionVersion = codeHash, a.ID, a.Version
	b.Params = params
	b.BackupEnabled = d.BackupEnabled
	for _, p := range a.Parts {
		c := d.Categories[p.ID]
		if c == "" {
			c = p.Category
		}
		// Not DryRunEnabled: a missing dry_run counted as true when it was the
		// default, and the hash keeps that. Otherwise approved runs that wait
		// or continue after an update, and open remaining reverts, would fail
		// the check of their binding. A missing key and an explicit true still
		// differ in ActionVersion.
		dryRun := p.DryRun == nil || *p.DryRun
		b.Parts = append(b.Parts, bindingPart{
			ID: p.ID, Category: c, Executor: p.Executor, Targets: targets[p.ID],
			Timeouts: timeouts(p), DryRun: dryRun, Sandbox: isolation[p.ID], RestartsApprok: p.RestartsApprok,
		})
	}
	return sum(b)
}
