package similar

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
)

func adhoc(code string) *action.Action {
	return &action.Action{ID: "adhoc-1", Kind: action.KindAdhoc, Parts: []action.Part{
		{ID: "main", Executor: "local", Language: "bash", Category: action.Safe, Code: code},
	}}
}

func TestNormalizeLine(t *testing.T) {
	for in, want := range map[string]string{
		"  echo   hello  ":                "echo hello",
		`echo "hello world"`:              "echo Q",
		`echo 'it''s'`:                    "echo QQ",
		"# only a comment":                "",
		"#!/bin/bash":                     "",
		"ls -l /tmp # list it":            "ls -l /tmp",
		`echo "a # b"`:                    "echo Q",
		"echo ${#arr[@]}":                 "echo ${#arr[@]}",
		"sleep 30":                        "sleep N",
		"ping 10.0.0.12":                  "ping N",
		"cat app1.log":                    "cat app1.log",
		"id=0123456789abcdef0123":         "id=H",
		`echo "unterminated`:              "echo Q",
		`echo \"x`:                        `echo \"x`,
		"docker restart web-2":            "docker restart web-N",
		"docker   restart \t web-7 # why": "docker restart web-N",
		`curl -H "Authorization: Bearer abc" ${URL}`: "curl -H Q ${URL}",
	} {
		if got := NormalizeLine(in); got != want {
			t.Errorf("NormalizeLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSimHashIgnoresLiteralsAndComments(t *testing.T) {
	a := adhoc("# restart\ndocker restart \"web-1\"\nsleep 5\ndocker ps | grep web\n")
	b := adhoc("docker   restart \"web-2\"  # again\nsleep 30\n\ndocker ps | grep web\n")
	ha, ok1 := SimHash(a)
	hb, ok2 := SimHash(b)
	if !ok1 || !ok2 {
		t.Fatal("no hash")
	}
	if ha != hb {
		t.Fatalf("literals and comments must not change the hash: distance %d", Distance(ha, hb))
	}
}

func TestSimHashSeparatesDifferentScripts(t *testing.T) {
	a := adhoc("docker restart web\ndocker ps\n")
	b := adhoc("rm -rf /var/lib/data\ntar cf /backup/x.tar /srv\nscp /backup/x.tar host:/\n")
	ha, _ := SimHash(a)
	hb, _ := SimHash(b)
	if d := Distance(ha, hb); d < 12 {
		t.Fatalf("different scripts are too close: distance %d", d)
	}
}

func TestSimHashOneLineChangeIsClose(t *testing.T) {
	base := strings.Repeat("echo step\n", 1) +
		"docker stop web\ndocker rm web\ndocker pull img\ndocker run -d --name web img\ncurl -fsS localhost/health\n" +
		"docker image prune -f\nsystemctl reload nginx\nlogger done\n"
	changed := strings.Replace(base, "docker image prune -f", "docker volume prune -f", 1)
	ha, _ := SimHash(adhoc(base))
	hb, _ := SimHash(adhoc(changed))
	if d := Distance(ha, hb); d == 0 || d > 16 {
		t.Fatalf("one changed line out of 9: distance %d", d)
	}
}

func TestSimHashNoCode(t *testing.T) {
	if _, ok := SimHash(&action.Action{}); ok {
		t.Fatal("an action without code has no fingerprint")
	}
}

func TestHexRoundTrip(t *testing.T) {
	for _, h := range []uint64{0, 1, 1 << 63, ^uint64(0), 0x0123456789abcdef} {
		got, err := ParseHex(Hex(h))
		if err != nil || got != h {
			t.Errorf("%x: got %x, %v", h, got, err)
		}
	}
	for _, bad := range []string{"", "abc", "zzzzzzzzzzzzzzzz", "00000000000000000"} {
		if _, err := ParseHex(bad); err == nil {
			t.Errorf("ParseHex(%q) should fail", bad)
		}
	}
}

func TestGroupIsSortedAndUnique(t *testing.T) {
	a := &action.Action{Parts: []action.Part{
		{Executor: "web", Language: "sh"}, {Executor: "db", Language: "bash"}, {Executor: "web", Language: "bash"},
	}}
	ex, lang := Group(a)
	if ex != "db,web" || lang != "bash,sh" {
		t.Fatalf("got %q %q", ex, lang)
	}
}

func TestDocumentCoversEveryScript(t *testing.T) {
	a := &action.Action{
		Parts: []action.Part{
			{
				ID: "p", Executor: "local", Language: "bash", Category: action.Reversible, Code: "one\ntwo\n",
				Precheck: "pre", Test: &action.Script{Run: "tst"},
				Revert: &action.Step{Run: "rev", Test: &action.Script{Run: "revtst"}},
				Backup: &action.Step{Run: "bak", Test: &action.Script{Run: "baktst"}},
			},
			{ID: "q", Executor: "local", Language: "sh", Category: action.Safe, Code: "x"},
		},
		Files: []action.File{{Name: "f.txt", Content: "hello"}},
	}
	doc := strings.Join(Document(a), "\n")
	for _, want := range []string{"one", "two", "pre", "tst", "rev", "revtst", "bak", "baktst", "x", "-- p code (bash)", "-- p revert-test (bash)", "-- q code (sh)", "-- file f.txt (sha256 "} {
		if !strings.Contains(doc, want) {
			t.Errorf("document lacks %q:\n%s", want, doc)
		}
	}
	// The settings that the approver confirms are part of the document.
	if !strings.Contains(doc, "targets -, timeout 0s, dry run true") {
		t.Errorf("document lacks the part settings:\n%s", doc)
	}
	for name, change := range map[string]func(*action.Part){
		"targets":  func(p *action.Part) { p.Targets = []string{"prod"} },
		"timeout":  func(p *action.Part) { p.Timeout = action.Duration(time.Minute) },
		"dry run":  func(p *action.Part) { f := false; p.DryRun = &f },
		"restarts": func(p *action.Part) { p.RestartsApprok = true },
	} {
		c := *a
		c.Parts = slices.Clone(a.Parts)
		change(&c.Parts[0])
		if strings.Join(Document(&c), "\n") == doc {
			t.Errorf("a changed %s must change the document", name)
		}
	}
	// A change in a script, in a file or in a category changes the document.
	b := *a
	b.Files = []action.File{{Name: "f.txt", Content: "hello!"}}
	if strings.Join(Document(&b), "\n") == doc {
		t.Error("a changed file must change the document")
	}
}
