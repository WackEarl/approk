package server

import (
	"database/sql"
	"html"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

const ticketBase = "https://tracker.example.com/tasks/"

// ticketEnv is a server with the base URL of the tickets.
func ticketEnv(t *testing.T, base string) *env {
	t.Helper()
	configure = func(c *config.Config) { c.Tickets.BaseURL = base }
	defer func() { configure = nil }()
	return newEnv(t, hello())
}

var ticketRow = regexp.MustCompile(`(?s)<dt>Ticket</dt><dd>(.*?)</dd>`)

// Every kind of stored ticket on the page of an approval, a run and a
// decision, with and without a base URL.
func TestTicketOnThePages(t *testing.T) {
	link := func(href, text string) string {
		return `<a href="` + html.EscapeString(href) + `" rel="noopener noreferrer">` + html.EscapeString(text) + `</a>`
	}
	long := "https://other.example/" + strings.Repeat("x", 120)
	type row struct{ run, decision string }
	same := func(s string) row { return row{s, s} }
	for name, base := range map[string]string{"base": ticketBase, "no base": ""} {
		id := func(s string) row {
			if base == "" {
				return same(s)
			}
			return same(link(ticketBase+s, s))
		}
		cases := map[string]row{
			"":                              {},
			"888":                           id("888"),
			"ABC-12":                        id("ABC-12"),
			ticketBase + "888":              {link(ticketBase+"888", ticketBase+"888"), link(ticketBase+"888", "tracker.example.com/tasks/888")},
			ticketBase + "888#comment-5":    {link(ticketBase+"888#comment-5", ticketBase+"888#comment-5"), link(ticketBase+"888#comment-5", "tracker.example.com/tasks/888")},
			"https://other.example/a?b=c&d": {link("https://other.example/a?b=c&d", "https://other.example/a?b=c&d"), link("https://other.example/a?b=c&d", "other.example/a")},
			long:                            {link(long, long), link(long, long[len("https://"):][:47]+"…")},
		}
		for _, text := range []string{
			"see the chat", "<b>x</b>", "javascript:alert(1)", "http://tracker.example.com/1", "HTTPS://tracker.example.com/1", "https://u:p@tracker.example.com/1",
			"https://tracker.example.com/1 see chat", "//tracker.example.com/1", "../x", "888?x", "%2e%2e",
		} {
			cases[text] = same(html.EscapeString(text))
		}
		cases["88\u202e8"] = same("88&lt;U&#43;202E&gt;8")
		cases[ticketBase+"\u200b1"] = same(ticketBase + "&lt;U&#43;200B&gt;1")
		t.Run(name, func(t *testing.T) {
			en := ticketEnv(t, base)
			bot := en.bearer(en.client("bot", store.Permissions{Actions: []string{"*"}, AskDecision: true}))
			alice := webLogin(t, en, "alice")
			var rr runResponse
			if st := bot.do("POST", "/api/v1/actions/hello/runs", map[string]any{"reason": "r"}, &rr); st != 201 {
				t.Fatal(st)
			}
			for stored, want := range cases {
				en.setTicket(rr.RunID, stored)
				decision := storeDecision(t, en, "bot", func(d *store.Decision) { d.TicketURL = stored })
				for page, want := range map[string]string{
					"/approvals/" + approvalID(t, rr.ApprovalURL): want.run, "/runs/" + rr.RunID: want.run, "/decisions/" + decision: want.decision,
				} {
					st, body := alice.page(page)
					if st != 200 {
						t.Fatalf("%s: %d", page, st)
					}
					got := ""
					if m := ticketRow.FindStringSubmatch(body); m != nil {
						got = m[1]
					}
					if got != want || strings.Contains(body, "<dt>Ticket</dt>") != (want != "") {
						t.Errorf("%s, ticket %q: the row is %q, want %q", page, stored, got, want)
					}
				}
			}
		})
	}
}

// setTicket writes a ticket straight into the database.
func (en *env) setTicket(runID, ticket string) {
	en.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.cfg.Paths.Data, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		en.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE runs SET ticket = ? WHERE id = ?`, ticket, runID); err != nil {
		en.t.Fatal(err)
	}
}

// The form of an action takes every ticket; the hint is there with a base URL.
func TestTicketInTheForm(t *testing.T) {
	for _, base := range []string{ticketBase, ""} {
		en := ticketEnv(t, base)
		alice := webLogin(t, en, "alice")
		_, body := alice.page("/actions/hello")
		if !strings.Contains(body, `<input name="ticket" maxlength="2000">`) || strings.Contains(body, "ID or https:// URL") != (base != "") {
			t.Errorf("base %q: the ticket field or its hint is wrong", base)
		}
		for in, want := range map[string]string{"": "", " #888 ": "888", "see the chat": "see the chat"} {
			st, loc, _ := alice.form("/actions/hello/run", url.Values{"reason": {"r"}, "ticket": {in}})
			if st != 303 {
				t.Fatalf("ticket %q: %d", in, st)
			}
			ap, err := en.st.GetApproval(t.Context(), strings.TrimPrefix(strings.SplitN(loc, "?", 2)[0], "/approvals/"))
			if err != nil {
				t.Fatal(loc, err)
			}
			if r, _ := en.st.GetRun(t.Context(), ap.RunID); r.Ticket != want {
				t.Errorf("ticket %q: stored %q", in, r.Ticket)
			}
			if err := en.e.Cancel(t.Context(), ap.RunID, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
}
