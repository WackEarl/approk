package action

import (
	"strings"
	"testing"
)

func statusOpts() Options {
	o := opts()
	o.Executors = map[string]ExecutorInfo{
		"local": {},
		"dock":  {Probes: map[string]bool{"web": true, "db": true}},
	}
	return o
}

func statusAction(status ...string) *Action {
	a := loadActionYAML(`
id: s
title: S
parts:
  - id: p
    title: P
    purpose: x
    category: safe
    executor: local
    language: bash
    code: |
      # --- x ---
      echo hi
`)
	a.Status = status
	return a
}

func loadActionYAML(src string) *Action {
	a, err := ParseYAML([]byte(src), ".")
	if err != nil {
		panic(err)
	}
	return a
}

func TestStatusReferencesAreChecked(t *testing.T) {
	o := statusOpts()
	if _, err := Validate(statusAction("dock/web", "dock/db"), o); err != nil {
		t.Fatalf("valid status refused: %v", err)
	}
	for name, tc := range map[string]struct {
		status []string
		want   string
	}{
		"unknown probe":   {[]string{"dock/nope"}, `"dock/nope" is not a probe`},
		"unknown alias":   {[]string{"nope/web"}, `"nope/web" is not a probe`},
		"no alias":        {[]string{"web"}, `"web" is not a probe`},
		"alias without":   {[]string{"local/web"}, `"local/web" is not a probe`},
		"twice":           {[]string{"dock/web", "dock/web"}, `"dock/web" is listed twice`},
		"too many":        {[]string{"dock/web", "dock/db", "dock/a", "dock/b", "dock/c", "dock/d", "dock/e"}, "at most 6 probes"},
		"path trick":      {[]string{"dock/../web"}, "is not a probe"},
		"extra component": {[]string{"dock/web/x"}, "is not a probe"},
	} {
		_, err := Validate(statusAction(tc.status...), o)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	// Ad-hoc actions never have status.
	a := statusAction("dock/web")
	a.Kind, a.ID = KindAdhoc, "adhoc-01ARZ3NDEKTSV4RRFFQ69G5FAV"
	if _, err := Validate(a, o); err == nil || !strings.Contains(err.Error(), "status is only for fixed actions") {
		t.Errorf("ad-hoc: %v", err)
	}
}

// Live status needs no approval, so it is not part of what an approval
// binds: the version and the code hash stay the same.
func TestStatusIsNotPartOfTheVersion(t *testing.T) {
	o := statusOpts()
	plain, with := statusAction(), statusAction("dock/web")
	for _, a := range []*Action{plain, with} {
		if _, err := Validate(a, o); err != nil {
			t.Fatal(err)
		}
	}
	if plain.Version != with.Version || CodeHash(plain) != CodeHash(with) {
		t.Error("status changed the version or the code hash")
	}
}

// A client cannot submit status probes for a saved action: they are
// set in the YAML files of the operator.
func TestSubmissionsCannotCarryStatus(t *testing.T) {
	if _, err := ParseDefinition([]byte(`{"id":"x","title":"X","status":["dock/web"],"parts":[]}`)); err == nil || !strings.Contains(err.Error(), "status is not allowed in submissions") {
		t.Fatalf("submission with status: %v", err)
	}
	if _, err := ParseDefinition([]byte(`{"id":"x","title":"X","parts":[]}`)); err != nil {
		t.Fatalf("submission without status: %v", err)
	}
}

func TestStatusInYAML(t *testing.T) {
	a := loadActionYAML("id: s\ntitle: S\nstatus: [dock/web]\nparts: []\n")
	if len(a.Status) != 1 || a.Status[0] != "dock/web" {
		t.Fatalf("status %v", a.Status)
	}
}
