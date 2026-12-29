package action

import (
	"testing"
)

// The hashes of an action are stored: Version is pinned in saved actions and
// in approvals, CodeHash and BindingHash in runs, approvals and the archives
// of finished runs. They are a json.Marshal of Go structs, so a new field
// without omitempty/omitzero (or a changed json name, a different order of
// the fields) would change every hash and silently invalidate every saved
// version, open approval and archive. These tests pin the hex values for
// fixed definitions. If one fails, the hash format changed: do not update the
// value, make the change leave the old hashes alone (omit the new field while
// it is empty), as restarts_approk and approval_until do.
//
// approvals.min_approvals is not in the list on purpose: it is configuration,
// not part of the definition, and no hash covers it.
const goldenMinimal = `
id: golden-minimal
title: Minimal
parts:
  - id: a
    title: Part A
    purpose: Prints a line.
    category: safe
    executor: host-ssh
    language: bash
    code: echo hello
`

// goldenFull sets every optional field that reaches a hash, among them the
// ones added after 1.0: approval_until and restarts_approk.
const goldenFull = `
id: golden-full
title: Full
description: Every field that is hashed.
group: maintenance
approval: none
approval_until: 2099-01-02T03:04:05Z
params:
  - name: level
    type: choice
    values: [debug, info]
    required: true
rate_limit: { max: 3, per: 1h }
cooldown: 2m
mcp: { expose: true }
env:
  MODE: test
files:
  - name: text.txt
    content: some text
  - name: bin.dat
    content_base64: AAEC
parts:
  - id: a
    title: Part A
    purpose: Changes a setting.
    category: reversible
    executor: host-ssh
    language: bash
    targets: ["file:/etc/app.conf"]
    timeout: 45s
    precheck: test -f /etc/app.conf
    code: sed -i s/a/b/ /etc/app.conf
    test:
      run: grep b /etc/app.conf
      retries: 2
      interval: 3s
      timeout: 4s
    revert:
      run: sed -i s/b/a/ /etc/app.conf
      timeout: 20s
      test:
        run: grep a /etc/app.conf
  - id: b
    title: Part B
    purpose: Restarts approk.
    category: reversible
    executor: host-ssh
    language: bash
    dry_run: false
    restarts_approk: true
    code: docker restart approk
    test:
      run: curl -fs localhost/healthz
      retries: 5
      interval: 2s
    revert:
      run: docker start approk
      test:
        run: docker inspect approk
  - id: c
    title: Part C
    purpose: Removes the file.
    category: irreversible
    executor: host-ssh
    language: bash
    code: rm /etc/app.conf
    test:
      run: test ! -f /etc/app.conf
    backup:
      run: cp /etc/app.conf /tmp/app.conf.bak
      test:
        run: test -f /tmp/app.conf.bak
`

// goldenDisplay is goldenMinimal with a display block: the block counts for
// Version (and with it for BindingHash), not for CodeHash.
const goldenDisplay = goldenMinimal + `
params:
  - {name: server, type: string}
  - {name: bot, type: string}
  - {name: minutes, type: int}
  - {name: request, type: string}
display:
  title: "Unlock ${server}"
  requested_by: bot
  highlight:
    - {param: minutes, label: Access, values: {"0": one call}, suffix: " min"}
  details: [request]
`

func goldenAction(t *testing.T, src string) *Action {
	t.Helper()
	a, err := ParseYAML([]byte(src), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	o := opts()
	o.Executors = map[string]ExecutorInfo{"host-ssh": {AllowAdhoc: true, CanRestartApprok: true}}
	if _, err := Validate(a, o); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestHashesAreStable(t *testing.T) {
	for _, tc := range []struct {
		name, src              string
		version, code, binding string
	}{
		{"minimal", goldenMinimal,
			"b7a7cb75e369214a11b4862785209e6771103155ac15db2144edd5ab8448c5b5",
			"921d7384ac492290568382ed8ab79e28a1218fc641709632d43b2ff671bbd77b",
			"b2fe8dbf255b8636d4600672d6e4809e780e354433995893ed21dcaf27bac6ef"},
		{"full", goldenFull,
			"e2d2d8a9d99babd18dce29d2d032bf3a9d6dfe064cc59031b7097702575055c8",
			"0a12f29e4b3f7203ec7a9e224d81f1b02b3084226fbd8567f09e30b861431ab3",
			"cec0b66a12fbba9e6e9814406eb4e03baf1dff92eaf6af0261bfb623531eed82"},
		{"display", goldenDisplay,
			"156dddb095dc256e0a390d9f3e92b46cf2f8b72b13f2ed129162e9ec021e1f15",
			"921d7384ac492290568382ed8ab79e28a1218fc641709632d43b2ff671bbd77b",
			"bcb5f6ea5b38e0be920ac976b52223010efb4a2f2623668818dca927be8a2f5f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := goldenAction(t, tc.src)
			targets := map[string][]string{"a": {"file:/etc/app.conf"}}
			isolation := map[string]string{"a": "profile=default", "b": "profile=default"}
			params := map[string]string{"level": "info"}
			d := Decision{Categories: map[string]Category{"a": Irreversible}, BackupEnabled: true}
			code := CodeHash(a)
			if got := a.Version; got != Version(a) {
				t.Errorf("Validate set Version %s, Version() says %s", got, Version(a))
			}
			if got := Version(a); got != tc.version {
				t.Errorf("Version() = %s, want %s", got, tc.version)
			}
			if code != tc.code {
				t.Errorf("CodeHash() = %s, want %s", code, tc.code)
			}
			if got := BindingHash(code, a, params, targets, isolation, d); got != tc.binding {
				t.Errorf("BindingHash() = %s, want %s", got, tc.binding)
			}
		})
	}
}
