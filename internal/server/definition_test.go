package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"math/rand/v2"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// esc is how html/template writes a text into a page.
func esc(s string) string {
	return strings.ReplaceAll(template.HTMLEscapeString(s), "+", "&#43;")
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// storeVersion stores a version of a saved action without the validation, as a
// database from before a check would hold it.
func storeVersion(t *testing.T, en *env, id string, active bool, mod func(a *action.Action)) *store.SavedVersion {
	t.Helper()
	a := action.Action{Kind: action.KindFixed, ID: id, Title: id, Approval: action.ApprovalRequired, Parts: []action.Part{part("a", action.Safe, "true")}}
	mod(&a)
	a.Version = action.Version(&a)
	def, err := json.Marshal(&a)
	if err != nil {
		t.Fatal(err)
	}
	v := &store.SavedVersion{ID: ulid.New(), ActionID: id, Definition: string(def), CodeHash: action.CodeHash(&a),
		Version: a.Version, ExpiresAt: time.Now().Add(time.Hour)}
	if err := en.st.CreateSavedVersion(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if active {
		if err := en.st.ActivateSavedVersion(t.Context(), v.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		if _, err := en.e.Reload(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

// definitionPages returns the three pages that show the definition of an
// action, for one that mod has changed: the approval of a run, the storage
// review and the action page.
func definitionPages(t *testing.T, mod func(a *action.Action)) map[string]string {
	t.Helper()
	en := newEnv(t, hello())
	alice := webLogin(t, en, "alice")
	out := map[string]string{}
	for name, path := range definitionPaths(t, en, mod) {
		if name == "run" {
			continue
		}
		st, page := alice.page(path)
		if st != 200 {
			t.Fatalf("%s: %d", name, st)
		}
		out[name] = page
	}
	return out
}

// definitionPaths returns the paths of these pages and of the run page.
func definitionPaths(t *testing.T, en *env, mod func(a *action.Action)) map[string]string {
	t.Helper()
	bot := en.bearer(en.client("bot"+ulid.New(), store.Permissions{Actions: []string{"*"}}))
	var rr runResponse
	if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr); st != 201 && st != 202 {
		t.Fatalf("request: %d", st)
	}
	rewriteRun(t, en, rr.RunID, "", mod)
	id := "v" + strings.ToLower(rr.RunID) // the same environment can have several
	v := storeVersion(t, en, id+"p", false, mod)
	storeVersion(t, en, id, true, mod)
	return map[string]string{
		"approval": "/approvals/" + approvalID(t, rr.ApprovalURL), "review": "/submissions/" + v.ID,
		"action": "/actions/" + id, "run": "/runs/" + rr.RunID,
	}
}

func wantOn(t *testing.T, pages map[string]string, what, want string) {
	t.Helper()
	for name, page := range pages {
		if !strings.Contains(page, want) {
			t.Errorf("%s page lacks the %s: %q", name, what, want)
		}
	}
}

// The approval, the storage review and the action page show the full content of
// every file with size and hash, the environment, and what is in both as text,
// never as markup or as a hidden character.
func TestDefinitionIsShownFilesAndEnvironment(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("# line <b>one</b> & \"two\"\n", 400) + "echo LAST\u202eend\n"
	shown := strings.ReplaceAll(text, "\u202e", "<U+202E>")
	pages := definitionPages(t, func(a *action.Action) {
		a.Files = []action.File{
			{Name: "helpers.sh", Content: text},
			{Name: "same.b64", ContentBase64: b64s([]byte("b64:" + text))},
			{Name: "<i>name\u200b", Content: "x"},
			{Name: "empty.txt"},
		}
		a.Env = map[string]string{"CMD": "rm -rf <i>/tmp/x</i>\nsecond", "NOTHING": ""}
	})
	wantOn(t, pages, "text file", `">`+esc(shown)+`</pre>`)
	wantOn(t, pages, "text file sent as base64", `">`+esc("b64:"+shown)+`</pre>`)
	wantOn(t, pages, "size", fmt.Sprintf(`<code>helpers.sh</code> <span class="muted">%d bytes</span></p>`, len(text)))
	wantOn(t, pages, "hash", "SHA-256 <code>"+sha(text)+"</code>")
	wantOn(t, pages, "file name", "<code>&lt;i&gt;name&lt;U&#43;200B&gt;</code>")
	wantOn(t, pages, "empty file", "The file is empty.")
	wantOn(t, pages, "environment", `<dt>CMD</dt><dd><code class="param-value">`+esc("rm -rf <i>/tmp/x</i>\nsecond")+"</code></dd>")
	wantOn(t, pages, "empty value", `<dt>NOTHING</dt><dd><span class="muted">empty</span></dd>`)
	for name, page := range pages {
		if strings.ContainsAny(page, "\u202e\u200b") {
			t.Errorf("%s page has a hidden character itself", name)
		}
		if strings.Contains(page, `<span class="chip">binary</span>`) {
			t.Errorf("%s page calls a text file binary", name)
		}
		open := strings.Count(page, `<details class="code" open><summary>Content`)
		closed := strings.Count(page, `<details class="code"><summary>Content`)
		if name == "action" && (open != 0 || closed != 3) || name != "action" && (open != 3 || closed != 0) {
			t.Errorf("%s page: %d files expanded, %d folded", name, open, closed)
		}
	}
}

// A hidden character in an env value (a version from before the check) is
// written as text.
func TestDefinitionIsShownHiddenCharacterInEnvironment(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	v := storeVersion(t, en, "pending", false, func(a *action.Action) { a.Env = map[string]string{"CMD": "ENV\u202eend"} })
	_, page := webLogin(t, en, "alice").page("/submissions/" + v.ID)
	wantMarked(t, page, "env value", `<code class="param-value">ENV`+hiddenMarker+"end</code>")
}

// An action without files and env has no empty sections.
func TestDefinitionIsShownWithoutEmptySections(t *testing.T) {
	t.Parallel()
	for name, page := range definitionPages(t, func(*action.Action) {}) {
		for _, no := range []string{">Files</h2>", ">Environment</h2>"} {
			if strings.Contains(page, no) {
				t.Errorf("%s page has %q", name, no)
			}
		}
	}
}

// A file that is not text is shown completely too: the readable code around
// the other bytes stays, the bytes are marked.
func TestDefinitionIsShownBinaryFile(t *testing.T) {
	t.Parallel()
	data := "echo FIRST\n\xff\x00\xfe\necho ü SECOND\n\x00\nbad\u202eend\n"
	want := "echo FIRST\n<0xFF00FE>\necho ü SECOND\n<0x00>\nbad<U+202E>end\n"
	check := func(t *testing.T, pages map[string]string) {
		t.Helper()
		wantOn(t, pages, "content", `">`+esc(want)+`</pre>`)
		wantOn(t, pages, "label", fmt.Sprintf(`<code>data.bin</code> <span class="muted">%d bytes</span> <span class="chip">binary</span>`, len(data)))
		wantOn(t, pages, "hash", "SHA-256 <code>"+sha(data)+"</code>")
		wantOn(t, pages, "note", "This file is not plain text.")
	}
	file := action.File{Name: "data.bin", ContentBase64: b64s([]byte(data))}
	pages := definitionPages(t, func(a *action.Action) { a.Files = []action.File{file} })
	check(t, pages)
	wantOn(t, map[string]string{"action": pages["action"]}, "warning", "1 warning: binary file")

	// The same file in a real request: the warning is on the approval page.
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	sub := deploy(1, "alpha")
	sub["files"] = []any{map[string]any{"name": "data.bin", "content_base64": file.ContentBase64}}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
		t.Fatal(st)
	}
	_, page := webLogin(t, en, "alice").page("/approvals/" + approvalID(t, rr.ApprovalURL))
	adhoc := map[string]string{"ad-hoc approval": page}
	check(t, adhoc)
	wantOn(t, adhoc, "warning", "The page shows all of it, with the bytes that are not text as &lt;0x...&gt;. <span class=\"muted\">(file data.bin)</span>")
}

// fileText keeps every byte: taking the marks back gives the file.
func TestDefinitionIsShownWithEveryByte(t *testing.T) {
	t.Parallel()
	mark := regexp.MustCompile(`<0x([0-9A-F]+)>`)
	back := func(s string) string {
		return mark.ReplaceAllStringFunc(s, func(m string) string {
			b, err := hex.DecodeString(m[3 : len(m)-1])
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		})
	}
	for _, s := range []string{"", "text", "\x00", "\xff", "a\xc3", "\xe2\x82x", "\ufffd\xff\ufffd", "a\x00\x00b\xffc", string(randomBytes(1 << 16))} {
		if got := back(fileText([]byte(s))); got != s {
			t.Errorf("%.40q comes back as %.40q", s, got)
		}
	}
	if got := fileText([]byte("\ufffd\xff\x00\ufffd")); got != "\ufffd<0xFF00>\ufffd" {
		t.Errorf("got %q", got)
	}
}

func randomBytes(n int) []byte {
	r := rand.New(rand.NewPCG(6, 7))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.UintN(256))
	}
	return b
}

// The largest file that is allowed, with random bytes, is delivered in full.
func TestDefinitionIsShownLargeBinaryFile(t *testing.T) {
	t.Parallel()
	data := randomBytes(1 << 20)
	en := newEnv(t)
	bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
	sub := deploy(1, "alpha")
	sub["files"] = []any{map[string]any{"name": "data.bin", "content_base64": b64s(data)}}
	var rr runResponse
	if st := bot.do("POST", "/api/v1/runs", sub, &rr); st != 201 {
		t.Fatal(st)
	}
	alice := webLogin(t, en, "alice")
	start := time.Now()
	st, page := alice.page("/approvals/" + approvalID(t, rr.ApprovalURL))
	t.Logf("page with a random file of 1 MiB: %d bytes in %s", len(page), time.Since(start).Round(time.Millisecond))
	if st != 200 || !strings.HasSuffix(strings.TrimSpace(page), "</html>") {
		t.Fatalf("%d: the page is not complete", st)
	}
	// The browser reads a carriage return as a line break, and the page has
	// none: every control character is a mark.
	if !strings.Contains(page, `">`+esc(visibleControls(fileText(data)))+`</pre>`) {
		t.Fatal("the content is not complete")
	}
}

// The definition of a parameter is shown with its default (also false, 0 and
// the empty text) and its description.
func TestDefinitionIsShownParameters(t *testing.T) {
	t.Parallel()
	pages := definitionPages(t, func(a *action.Action) {
		a.Description = "What <b>it</b>\u202e does"
		a.Params = []action.Param{
			{Name: "text", Type: "string", Default: "a  <b>\u202e", Description: "Desc <i>\u202e", Pattern: "^.<\u202e$"},
			{Name: "pick", Type: "choice", Values: []string{"one, two", "thr\u202eee"}},
			{Name: "off", Type: "bool", Default: false},
			{Name: "zero", Type: "int", Default: 0},
			{Name: "million", Type: "int", Default: 1000000},
			{Name: "none", Type: "string", Default: ""},
		}
	})
	delete(pages, "approval") // it shows the values of the run instead
	for what, want := range map[string]string{
		"action description": "<p>What &lt;b&gt;it&lt;/b&gt;" + hiddenMarker + " does</p>",
		"description":        `<br><small class="muted">Desc &lt;i&gt;` + hiddenMarker + "</small>",
		"pattern":            "<code>" + esc("^.<<U+202E>$") + "</code>",
		"values":             "<code>one, two</code> <code>thr" + hiddenMarker + "ee</code>",
		"default":            "<div>default: <code>a  &lt;b&gt;" + hiddenMarker + "</code></div>",
		"default false":      "<div>default: <code>false</code></div>",
		"default 0":          "<div>default: <code>0</code></div>",
		"large default":      "<div>default: <code>1000000</code></div>",
		"empty default":      `<div>default: <span class="muted">empty text</span></div>`,
	} {
		wantOn(t, pages, what, want)
	}
	if strings.Contains(pages["review"], "\u202e") {
		t.Error("the review page has a hidden character itself")
	}
}

// The default of a secret parameter is on no page, also not as the preselected
// field of the form. The pages say that there is one, and an empty field uses
// it.
func TestDefinitionIsShownWithoutSecretDefault(t *testing.T) {
	t.Parallel()
	const value = "hunter2hunter2"
	secrets := func(a *action.Action) {
		a.Params = []action.Param{
			{Name: "token", Type: "string", Secret: true, Default: value},
			{Name: "flag", Type: "bool", Secret: true, Default: true},
			{Name: "pick", Type: "choice", Secret: true, Values: []string{"one", "two"}, Default: "two"},
		}
		a.Parts[0].Code = `[ "$APPROK_PARAM_TOKEN$APPROK_PARAM_FLAG$APPROK_PARAM_PICK" = ` + value[:7] + `""` + value[7:] + `truetwo ]`
	}
	pages := definitionPages(t, secrets)
	for name, page := range pages {
		if strings.Contains(page, value) || strings.Contains(page, " selected") && name == "action" || strings.Contains(page, `type="checkbox" name="p_flag"`) {
			t.Errorf("%s page shows a secret default", name)
		}
	}
	action1 := map[string]string{"action": pages["action"]}
	wantOn(t, action1, "warning", "3 warnings: parameter")
	delete(pages, "approval")
	for name, page := range pages {
		if n := strings.Count(page, `<div>default: <span class="muted">set, not shown (secret)</span></div>`); n != 3 {
			t.Errorf("%s page has the note %d times, want 3", name, n)
		}
	}

	needLandlock(t)
	en := newEnv(t)
	storeVersion(t, en, "active", true, secrets)
	alice := webLogin(t, en, "alice")
	st, loc, _ := alice.form("/actions/active/run", url.Values{"p_token": {""}, "p_flag": {""}, "p_pick": {""}})
	if st != 303 || !strings.HasPrefix(loc, "/approvals/") {
		t.Fatal(st, loc)
	}
	path, _, _ := strings.Cut(loc, "?")
	_, page := alice.page(path)
	st, loc, _ = alice.form(path+"/approve", nil)
	if st != 303 {
		t.Fatal(st)
	}
	runID, _, _ := strings.Cut(strings.TrimPrefix(loc, "/runs/"), "?")
	if r := en.waitRun(runID); r.State != store.StateSucceeded {
		t.Fatalf("the empty fields do not use the defaults: %s %s", r.State, r.Message)
	}
	_, run := alice.page("/runs/" + runID)
	_, list := alice.page("/actions")
	if strings.Contains(page+run+list, value) {
		t.Error("a page of the run shows the secret default")
	}
}

// The storage review and the action page show the rate limit and the cooldown
// that are set, and nothing for the ones that are not. The approval of a run
// does not: they were applied when the run was created.
func TestDefinitionIsShownLimitsForNewRuns(t *testing.T) {
	t.Parallel()
	const (
		rate     = `<dt>Rate limit</dt><dd>at most 6 runs per 1h0m0s, per client and in total</dd>`
		cooldown = `<dt>Cooldown</dt><dd>2m0s between two runs, per client and in total</dd>`
	)
	limit := func(n int) *action.RateLimit { return &action.RateLimit{Max: n, Per: action.Duration(time.Hour)} }
	wait := action.Duration(2 * time.Minute)
	for _, c := range []struct {
		name         string
		mod          func(a *action.Action)
		want, absent []string
	}{
		{"both", func(a *action.Action) { a.RateLimit, a.Cooldown = limit(6), wait }, []string{rate, cooldown}, nil},
		{"one run", func(a *action.Action) { a.RateLimit = limit(1) }, []string{"<dd>at most 1 run per 1h0m0s,"}, []string{"<dt>Cooldown</dt>"}},
		{"rate limit only", func(a *action.Action) { a.RateLimit = limit(6) }, []string{rate}, []string{"<dt>Cooldown</dt>"}},
		{"cooldown only", func(a *action.Action) { a.Cooldown = wait }, []string{cooldown}, []string{"<dt>Rate limit</dt>"}},
		{"none", func(*action.Action) {}, nil, []string{"<dt>Rate limit</dt>", "<dt>Cooldown</dt>"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			pages := definitionPages(t, c.mod)
			for _, name := range []string{"review", "action"} {
				contains(t, pages[name], c.want...)
				lacks(t, pages[name], c.absent...)
			}
			lacks(t, pages["approval"], "<dt>Rate limit</dt>", "<dt>Cooldown</dt>")
		})
	}
}

// Every script of a revert and of a backup is shown with its own timeout, the
// tests also with their tries.
func TestDefinitionIsShownLimitsOfRevertAndBackup(t *testing.T) {
	t.Parallel()
	step := func(name string, timeout, tries, every, testTimeout int) *action.Step {
		sec := func(n int) action.Duration { return action.Duration(time.Duration(n) * time.Second) }
		return &action.Step{Run: "echo " + name, Timeout: sec(timeout),
			Test: &action.Script{Run: "echo " + name + "-TEST", Retries: tries, Interval: sec(every), Timeout: sec(testTimeout)}}
	}
	pages := definitionPages(t, func(a *action.Action) {
		a.Parts[0].Category = action.Reversible
		a.Parts[0].Revert = step("REVERT", 45, 3, 2, 10)
		a.Parts[0].Backup = step("BACKUP", 50, 4, 3, 11)
	})
	for label, want := range map[string][2]string{
		"Revert":      {"timeout 45s", "echo REVERT"},
		"Revert test": {"tries: 3, every 2s, timeout 10s", "echo REVERT-TEST"},
		"Backup":      {"timeout 50s", "echo BACKUP"},
		"Backup test": {"tries: 4, every 3s, timeout 11s", "echo BACKUP-TEST"},
	} {
		wantOn(t, pages, label, "<summary>"+label+` <small class="muted">· bash · `+want[0]+`</small></summary><pre class="code"><span class="hl-name">echo</span>`+strings.TrimPrefix(want[1], "echo")+"</pre>")
	}
}
