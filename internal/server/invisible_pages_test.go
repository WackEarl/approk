package server

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/store"
	"github.com/WackEarl/approk/internal/ulid"
)

// hiddenMarker is how the pages write U+202E: as text, escaped like any
// other text of a page.
const hiddenMarker = "&lt;U&#43;202E&gt;"

// rewriteRun gives a stored run the hidden character as if it came from
// before the check existed: mod changes its archived definition, title the
// stored title of the run (empty: unchanged). The code hash and the version
// are recomputed so that the archive still matches its run.
func rewriteRun(t *testing.T, en *env, runID, title string, mod func(a *action.Action)) {
	t.Helper()
	r, err := en.st.GetRun(t.Context(), runID)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(r.ArchivePath, "action.json")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var a action.Action
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	mod(&a)
	a.Version = action.Version(&a)
	out, err := json.MarshalIndent(&a, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, out, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if title == "" {
		title = r.Title
	}
	if _, err := db.Exec(`UPDATE runs SET title = ?, code_hash = ?, action_version = ? WHERE id = ?`,
		title, action.CodeHash(&a), a.Version, runID); err != nil {
		t.Fatal(err)
	}
}

// clearBinding drops the binding hash of a run, so that a rewritten archive
// is not refused as a changed configuration.
func clearBinding(t *testing.T, en *env, runID string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(en.cfg.Paths.Data, "approk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE runs SET binding_hash = '' WHERE id = ?`, runID); err != nil {
		t.Fatal(err)
	}
}

// wantMarked fails when the page has the character itself or lacks the text
// with the character written as <U+202E>. what names the place on the page.
func wantMarked(t *testing.T, page, what, want string) {
	t.Helper()
	if strings.Contains(page, "\u202e") {
		t.Errorf("%s: the page has U+202E itself", what)
	}
	if !strings.Contains(page, want) {
		t.Errorf("%s: the page lacks %q", what, want)
	}
}

// savedHiddenVersion stores a version of a saved action whose title has the
// hidden character, as a database from before the check would hold it.
func savedHiddenVersion(t *testing.T, en *env, id string) *store.SavedVersion {
	t.Helper()
	a := action.Action{Kind: action.KindFixed, ID: id, Title: "SAVED\u202eend", Approval: action.ApprovalRequired,
		Parts: []action.Part{{ID: "a", Title: "a", Purpose: "p", Category: action.Safe, Executor: "local", Language: "bash",
			Code: "# --- a ---\necho saved", Test: &action.Script{Run: "true", Retries: 1, Interval: action.Duration(time.Second), Timeout: action.Duration(time.Second)},
			Timeout: action.Duration(time.Second)}}}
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
	return v
}

// Every place of a page that writes a text through vis shows the hidden
// character as <U+XXXX> and never as itself: the similar-approval hint (the
// title of the closest run and the three kinds of diff line), the pages that
// ask for a confirmation, the storage review, the action pages, the form that
// saves a run as a template and the plan of a docker script. Each probe
// fails when its vis is taken out of the template.
func TestInvisiblePagesShowTheCharacter(t *testing.T) {
	t.Parallel()
	t.Run("similar hint: closest title and diff lines", func(t *testing.T) {
		en := newEnv(t)
		bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
		alice := en.session("alice")
		var last string
		for i, w := range []string{"alpha", "beta", "gamma"} {
			last = approvedAdhoc(t, en, bot, alice, deploy(i+1, w))
		}
		var rr runResponse
		if st := bot.do("POST", "/api/v1/runs", deploy(7, "delta"), &rr); st != 201 {
			t.Fatal(st)
		}
		// The earlier run has a hidden character in its title, in the
		// line that goes away and in one line that both scripts share; the
		// new run has it in the line that comes.
		rewriteRun(t, en, last, "CLOSEST\u202eend", func(a *action.Action) {
			a.Parts[0].Code = strings.Replace(a.Parts[0].Code, "gamma", "GAMMA\u202eend", 1)
			a.Parts[0].Code = strings.Replace(a.Parts[0].Code, "echo one", "echo ONE\u202eend", 1)
		})
		rewriteRun(t, en, rr.RunID, "", func(a *action.Action) {
			a.Parts[0].Code = strings.Replace(a.Parts[0].Code, "delta", "DELTA\u202eend", 1)
			a.Parts[0].Code = strings.Replace(a.Parts[0].Code, "echo one", "echo ONE\u202eend", 1)
		})
		_, page := webLogin(t, en, "alice").page("/approvals/" + approvalID(t, rr.ApprovalURL))
		if strings.Contains(page, "\u202e") {
			t.Error("the page has U+202E itself")
		}
		for what, want := range map[string]string{
			"closest title": "CLOSEST" + hiddenMarker + "end</a>",
			"removed line":  "- echo &#34;&lt;i&gt;deploying GAMMA" + hiddenMarker + "end",
			"added line":    "+ echo &#34;&lt;i&gt;deploying DELTA" + hiddenMarker + "end",
			"context line":  "  echo ONE" + hiddenMarker + "end</span>",
		} {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the page lacks %q", what, want)
			}
		}
	})

	t.Run("confirm page of an irreversible run", func(t *testing.T) {
		en := newEnv(t, mixedAction(), hello())
		runID, apID := requestMixed(t, en)
		rewriteRun(t, en, runID, "RUN\u202eend", func(*action.Action) {})
		st, _, page := webLogin(t, en, "alice").form("/approvals/"+apID+"/approve", nil)
		if st != 200 || !strings.Contains(page, "Confirm irreversible changes") {
			t.Fatalf("%d: not the confirmation page", st)
		}
		wantMarked(t, page, "confirm", "<strong>RUN"+hiddenMarker+"end</strong>")
	})

	t.Run("confirm page of a failed review", func(t *testing.T) {
		en := newEnv(t, mixedAction(), hello())
		runID, apID := requestMixed(t, en)
		addFailedReview(t, en, runID, apID)
		rewriteRun(t, en, runID, "RUN\u202eend", func(*action.Action) {})
		st, _, page := webLogin(t, en, "alice").form("/approvals/"+apID+"/approve", nil)
		if st != 200 || !strings.Contains(page, "A review failed") {
			t.Fatalf("%d: not the review confirmation page", st)
		}
		wantMarked(t, page, "reviewconfirm", "<strong>RUN"+hiddenMarker+"end</strong>")
	})

	t.Run("remaining revert: confirmation and run page", func(t *testing.T) {
		needLandlock(t)
		en := newEnv(t, haltingAction("true"), hello())
		id := haltedRun(t, en)
		rewriteRun(t, en, id, "HALTED\u202eend", func(a *action.Action) { a.Parts[0].Title = "PART\u202eend" })
		// The revert is bound to the definition of the approval; the
		// rewritten archive no longer matches it, so the binding is dropped.
		clearBinding(t, en, id)
		alice := webLogin(t, en, "alice")
		st, _, page := alice.form("/runs/"+id+"/revert", nil)
		if st != 200 || !strings.Contains(page, "Confirm the remaining revert") {
			t.Fatalf("%d: not the revert confirmation: %.300s", st, page)
		}
		wantMarked(t, page, "revertconfirm title", "<strong>HALTED"+hiddenMarker+"end</strong>")
		wantMarked(t, page, "revertconfirm part", "<code>a</code> – PART"+hiddenMarker+"end</li>")
		_, run := alice.page("/runs/" + id)
		wantMarked(t, run, "run page, revert part", "<code>a</code> – PART"+hiddenMarker+"end</li>")
	})

	t.Run("run page: parts of a revert request", func(t *testing.T) {
		needLandlock(t)
		en := newEnv(t, deployAction(), hello())
		id, _ := succeededDeploy(t, en, store.Permissions{})
		rewriteRun(t, en, id, "", func(a *action.Action) { a.Parts[0].Title = "PART\u202eend" })
		_, page := webLogin(t, en, "alice").page("/runs/" + id)
		if !strings.Contains(page, "Revert this run") {
			t.Fatal("the run page offers no revert request")
		}
		wantMarked(t, page, "revert request", "<code>a</code> – PART"+hiddenMarker+"end</li>")
	})

	t.Run("run page: title of the template form", func(t *testing.T) {
		en := newEnv(t)
		bot := en.bearer(en.client("bot", store.Permissions{SubmitAdhoc: true}))
		id := approvedAdhoc(t, en, bot, en.session("alice"), deploy(1, "alpha"))
		rewriteRun(t, en, id, "", func(a *action.Action) { a.Title = "TMPL\u202eend" })
		_, page := webLogin(t, en, "alice").page("/runs/" + id)
		wantMarked(t, page, "template form", `value="TMPL`+hiddenMarker+`end"`)
	})

	t.Run("storage review and action pages", func(t *testing.T) {
		en := newEnv(t, hello())
		v := savedHiddenVersion(t, en, "saved-hidden")
		alice := webLogin(t, en, "alice")
		_, page := alice.page("/submissions/" + v.ID)
		wantMarked(t, page, "submission", "Storage review: SAVED"+hiddenMarker+"end</h1>")

		// An active version with the character is not offered any more;
		// one that was switched off is listed, and its page opens.
		if err := en.st.ActivateSavedVersion(t.Context(), v.ID, "user:alice"); err != nil {
			t.Fatal(err)
		}
		if err := en.st.SetSavedState(t.Context(), "saved-hidden", store.SavedDisabled); err != nil {
			t.Fatal(err)
		}
		if _, err := en.e.Reload(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, list := alice.page("/actions")
		wantMarked(t, list, "actions", `<strong class="item-title">SAVED`+hiddenMarker+"end</strong>")
		_, one := alice.page("/actions/saved-hidden")
		wantMarked(t, one, "action", "<h1>SAVED"+hiddenMarker+"end</h1>")
	})

	t.Run("plan of a declarative script", func(t *testing.T) {
		// The plan of a real executor is made from checked names and quoted
		// arguments; a plan is text that an executor writes, so a fake one
		// stands for any text it could carry.
		var opts envOptions
		opts.extraExecutors = func(t *testing.T, cfg *config.Config) map[string]executor.Executor {
			t.Helper()
			ex, err := executor.New("local", cfg.Executors["local"], executor.Options{DataDir: cfg.Paths.Data, KillGrace: time.Second})
			if err != nil {
				t.Fatal(err)
			}
			return map[string]executor.Executor{"local": planningExecutor{ex}}
		}
		en := newEnvWith(t, opts, hello())
		bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}}))
		var rr runResponse
		if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "x"}, &rr); st != 201 && st != 202 {
			t.Fatalf("request: %d", st)
		}
		_, page := webLogin(t, en, "alice").page("/approvals/" + approvalID(t, rr.ApprovalURL))
		wantMarked(t, page, "plan", "<li>step"+hiddenMarker+"end</li>")
	})
}

// planningExecutor is an executor with a plan whose line has the character.
type planningExecutor struct{ executor.Executor }

func (planningExecutor) Language() string { return "bash" }

func (planningExecutor) Plan(string) ([]string, error) { return []string{"step\u202eend"}, nil }
