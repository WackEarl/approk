package server

import (
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the zone with a change of the clocks

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

func TestActionsList(t *testing.T) {
	t.Parallel()
	plain := action.Action{ID: "plain", Title: "Plain <b>one</b>", Description: "Does a thing.",
		Parts: []action.Part{part("p", action.Safe, "echo")}}
	en := newEnv(t, plain, hello(), mixedAction())
	_, page := webLogin(t, en, "alice").page("/actions")
	contains(t, page, `<h2 class="day">demo</h2>`, `<h2 class="day">Other</h2>`, `<a href="/actions/plain">`,
		"Plain &lt;b&gt;one&lt;/b&gt;", "Does a thing.", `<span class="chip">File</span>`)
	if strings.Index(page, ">demo</h2>") > strings.Index(page, ">Other</h2>") {
		t.Error("actions without a group are not at the end")
	}
	lacks(t, page, "chip safe", ">yaml")
	// The risk is the strictest one, once per row.
	_, row, _ := strings.Cut(page, `<a href="/actions/mixed">`)
	row, _, _ = strings.Cut(row, "</a>")
	if n := strings.Count(row, `class="chip irreversible"`) + strings.Count(row, `class="chip reversible"`); n != 1 {
		t.Errorf("%d risk chips in %s", n, row)
	}
}

func TestActionsListNoGroups(t *testing.T) {
	t.Parallel()
	en := newEnv(t, action.Action{ID: "one", Title: "One", Parts: []action.Part{part("p", action.Safe, "echo")}})
	_, page := webLogin(t, en, "alice").page("/actions")
	contains(t, page, `<a href="/actions/one">`)
	lacks(t, page, `class="day"`, ">Other<")
}

// listRun stores a finished or open run with the given title and state.
func listRun(t *testing.T, en *env, id, title, state, message string, at time.Time) {
	t.Helper()
	err := en.st.CreateRun(t.Context(), &store.Run{ID: id, ActionID: "hello", Kind: "fixed", Title: title, State: state,
		Message: message, ClientID: "gone", CreatedAt: at}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

// The night of 29 March 2026 has 23 hours in Berlin: calendar days count.
func TestRunsListDayBoundary(t *testing.T) {
	t.Parallel()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 30, 0, 30, 0, 0, berlin)
	for want, at := range map[string]time.Time{
		"Today":       time.Date(2026, 3, 30, 0, 0, 0, 0, berlin),
		"Yesterday":   time.Date(2026, 3, 29, 0, 0, 0, 0, berlin),
		"28 Mar 2026": time.Date(2026, 3, 28, 23, 59, 0, 0, berlin),
	} {
		if got := dayName(at.UTC(), now); got != want {
			t.Errorf("%s: %q, want %q", at, got, want)
		}
	}
}

func TestRunsListStates(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	for _, states := range runViews {
		for _, s := range states {
			seen[s]++
		}
	}
	for _, s := range runStates(t) {
		if seen[s] != 1 {
			t.Errorf("state %s is in %d quick filters", s, seen[s])
		}
	}
	if len(seen) != len(runStates(t)) {
		t.Errorf("unknown states in the quick filters: %v", seen)
	}
}

// runStates reads the states of internal/store/runs.go.
func runStates(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("../store/runs.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range regexp.MustCompile(`\n\tState\w+\s*=\s*"(\w+)"`).FindAllStringSubmatch(string(src), -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	if len(out) < 16 {
		t.Fatalf("states: %v", out)
	}
	return out
}

func TestRunsList(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	web := webLogin(t, en, "alice")
	_, empty := web.page("/runs")
	contains(t, empty, "No runs yet.")
	now := time.Now()
	long := "<i>boom</i> " + strings.Repeat("ä", 200)
	listRun(t, en, "r-ok", "Fine <b>run</b>", store.StateSucceeded, "all parts ok", now)
	listRun(t, en, "r-wait", "Waiting 100% a_b c\\d", store.StatePendingApproval, "", now.Add(-time.Second))
	listRun(t, en, "r-bad", "Broken", store.StateHalted, long, now.Add(-2*time.Second))
	_, all := web.page("/runs")
	contains(t, all, ">Today</h2>", "Fine &lt;b&gt;run&lt;/b&gt;", `<span class="state succeeded quiet">succeeded</span>`,
		`<span class="state queued">waiting for approval</span>`, "<span>gone · <time datetime=", "&lt;i&gt;boom&lt;/i&gt;",
		strings.Repeat("ä", runMessageMax-1-len("<i>boom</i> "))+"…", `<time datetime="`, `aria-current="true">All</a>`)
	lacks(t, all, "all parts ok", "&middot; hello", ">hello<", strings.Repeat("ä", runMessageMax), "Only the newest", "<details class=\"morefilters\" open")

	for path, want := range map[string]string{
		"/runs?view=running":                 "r-wait",
		"/runs?view=problems":                "r-bad",
		"/runs?view=done":                    "r-ok",
		"/runs?q=" + url.QueryEscape("0% a"): "r-wait",
		"/runs?q=" + url.QueryEscape("a_b"):  "r-wait",
		"/runs?q=" + url.QueryEscape(`c\d`):  "r-wait",
		"/runs?state=halted&view=done":       "r-bad",
		"/runs?action=hello&state=succeeded": "r-ok",
	} {
		_, page := web.page(path)
		for _, id := range []string{"r-ok", "r-wait", "r-bad"} {
			if got := strings.Contains(page, `href="/runs/`+id+`"`); got != (id == want) {
				t.Errorf("%s: %s listed = %v", path, id, got)
			}
		}
	}
	_, manual := web.page("/runs?state=halted&view=done")
	contains(t, manual, `<details class="morefilters" open>`)
	lacks(t, manual, `aria-current="true"`)
	_, unknown := web.page("/runs?view=nope")
	contains(t, unknown, `aria-current="true">All</a>`)
	_, both := web.page("/runs?view=done&q=fine")
	contains(t, both, `name="view" value="done"`, `href="/runs?q=fine&amp;view=running"`, `value="fine"`)
	_, none := web.page("/runs?q=nothing")
	contains(t, none, "No runs match.")
}

// The search looks in the database before the list is cut.
func TestRunsListLimit(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	web := webLogin(t, en, "alice")
	now := time.Now()
	listRun(t, en, "r-old", "Needle", store.StateSucceeded, "", now.Add(-time.Hour))
	for i := range 3 {
		listRun(t, en, "r"+strconv.Itoa(i), "Hay", store.StateSucceeded, "", now)
	}
	_, page := web.page("/runs?limit=2")
	contains(t, page, "Only the newest 2 are listed. Search to find older ones.")
	lacks(t, page, "Needle")
	_, found := web.page("/runs?limit=2&q=needle")
	contains(t, found, `href="/runs/r-old"`)
}

// listDoc stores a document of a client that does not exist.
func listDoc(t *testing.T, en *env, title, format string, at time.Time) string {
	t.Helper()
	d := &store.Document{ID: ulid.New(), ClientID: "gone", Title: title, Format: format, CreatedAt: at}
	if err := en.st.CreateDocument(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	return d.ID
}

func TestDocumentsList(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	web := webLogin(t, en, "alice")
	_, empty := web.page("/documents")
	contains(t, empty, "No documents yet.")
	now := time.Now()
	own := listDoc(t, en, `Report <b> 100% a_b c\d`, "markdown", now)
	text := listDoc(t, en, "Plain text", "text", now.Add(-time.Second))
	ofRun := listDoc(t, en, "Attached", "text", now.Add(-2*time.Second))
	if err := en.st.CreateRun(t.Context(), &store.Run{ID: "r1", Title: "x", State: store.StateSucceeded, DocumentID: ofRun, CreatedAt: now}, nil); err != nil {
		t.Fatal(err)
	}
	en.client("bot", store.Permissions{AskDecision: true})
	ofDecision := listDoc(t, en, "Context", "markdown", now.Add(-48*time.Hour))
	storeDecision(t, en, "bot", func(d *store.Decision) { d.DocumentID = ofDecision })

	_, shared := web.page("/documents")
	contains(t, shared, own, text, "Report &lt;b&gt;", ">Today</h2>", `<span class="chip">text</span>`, `aria-current="true">Shared</a>`)
	lacks(t, shared, ofRun, ofDecision, ">markdown<", "<table")
	_, all := web.page("/documents?view=all")
	contains(t, all, own, ofRun, ofDecision, `<span class="chip">run</span>`, `<span class="chip">decision</span>`, `aria-current="true">All</a>`)
	for _, q := range []string{"0% a", "a_b", `c\d`} {
		_, page := web.page("/documents?q=" + url.QueryEscape(q))
		contains(t, page, own)
		lacks(t, page, text)
	}
	_, both := web.page("/documents?view=all&q=attached")
	contains(t, both, ofRun, `name="view" value="all"`, `href="/documents?q=attached"`)
	_, none := web.page("/documents?q=nothing")
	contains(t, none, "No documents found.")
}

// The newest documentsMax are listed; the search looks behind them.
func TestDocumentsListLimit(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	web := webLogin(t, en, "alice")
	old := listDoc(t, en, "Needle", "text", time.Now().Add(-time.Hour))
	for range documentsMax {
		listDoc(t, en, "Hay", "text", time.Now())
	}
	_, page := web.page("/documents")
	contains(t, page, "Only the newest 200 are listed. Search to find older ones.")
	lacks(t, page, old)
	_, found := web.page("/documents?q=needle")
	contains(t, found, old)
}

func TestDecisionsList(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	en.client("bot", store.Permissions{AskDecision: true})
	open := storeDecision(t, en, "bot", func(d *store.Decision) {
		d.Question, d.CreatedAt = `Open <b> 100% a_b c\d`, time.Now().Add(-72*time.Hour)
	})
	gone := storeDecision(t, en, "bot", func(d *store.Decision) {
		d.Question, d.ExpiresAt = "Past", time.Now().Add(-time.Minute)
	})
	withdrawn := storeDecision(t, en, "bot", func(d *store.Decision) { d.Question = "Taken back" })
	if ok, err := en.st.CancelDecision(t.Context(), withdrawn, storedDecision(t, en, withdrawn).ClientID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for range decisionListDone {
		storeDecision(t, en, "bot", func(d *store.Decision) { d.ExpiresAt = time.Now().Add(-time.Minute) })
	}
	web := webLogin(t, en, "alice")
	// Newer closed ones do not push out an open one, also not in a search.
	_, page := web.page("/decisions")
	contains(t, page, `<h2 class="day">Open</h2>`, open, "Open &lt;b&gt;", "bot · in ", "Only the newest 50 are listed.")
	for _, q := range []string{"0% a", "a_b", `c\d`} {
		_, found := web.page("/decisions?q=" + url.QueryEscape(q))
		contains(t, found, open)
		lacks(t, found, gone, "Only the newest")
	}
	_, past := web.page("/decisions?q=past")
	contains(t, past, gone, `<span class="state expired">expired</span>`)
	lacks(t, past, open)
	_, back := web.page("/decisions?q=taken")
	contains(t, back, withdrawn, `<span class="state cancelled">withdrawn</span>`)
	_, none := web.page("/decisions?q=nothing")
	contains(t, none, "No decisions found.")
	lacks(t, none, "No open decisions")
}

// A row of a run names its client and shows invisible characters of the
// message.
func TestRunsListNameAndInvisible(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	en.client("atlas", store.Permissions{})
	cs, err := en.st.Clients(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	run := &store.Run{ID: "r-hidden", ActionID: "hello", Kind: "fixed", Title: "x", State: store.StateHalted,
		Message: "a\u202eb", ClientID: cs[0].ID, CreatedAt: time.Now()}
	if err := en.st.CreateRun(t.Context(), run, nil); err != nil {
		t.Fatal(err)
	}
	_, page := webLogin(t, en, "alice").page("/runs")
	contains(t, page, "<span>atlas · <time", "a&lt;U&#43;202E&gt;b")
	lacks(t, page, "\u202e", cs[0].ID)
}
