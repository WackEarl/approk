package server

import (
	"database/sql"
	"encoding/json"
	"html"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

const ticketBase = "https://tracker.example.com/tasks/"

// ticketEnv is a server with the base URL of the tickets.
func ticketEnv(t *testing.T, base string) *env {
	t.Helper()
	var opts envOptions
	opts.configure = func(c *config.Config) { c.Tickets.BaseURL = base }
	return newEnvWith(t, opts, hello())
}

var ticketRow = regexp.MustCompile(`(?s)<dt>Ticket</dt><dd>(.*?)</dd>`)

// Every kind of stored ticket on the page of an approval, a run and a
// decision, with and without a base URL.
func TestTicketOnThePages(t *testing.T) {
	t.Parallel()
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
		// With a host without a dot the whole URL is shown.
		for _, u := range []string{
			"https://888", "https://888/", "https://888.", "https://888?x=1", "https://888:8443", "https://3232235777", "https://\uff18\uff18\uff18",
		} {
			cases[u] = same(link(strings.ReplaceAll(u, "\uff18", "%ef%bc%98"), u))
		}
		longHost := "https://" + strings.Repeat("8", 60)
		cases[longHost] = row{link(longHost, longHost), link(longHost, longHost[:47]+"…")}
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
	t.Parallel()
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

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// Every MCP tool that takes a ticket describes it with the same words, as
// optional, and without the base URL.
func TestMCPTicketSchema(t *testing.T) {
	t.Parallel()
	for base, want := range map[string]string{
		ticketBase: "ticket ID, for example 888 (the page links it), or an absolute https:// URL; other text is shown without a link",
		"":         "an absolute https:// URL (the page links it), a ticket ID, for example 888, or other text, shown without a link",
	} {
		en := ticketEnv(t, base)
		tools := toolNames(t, en.mcp(en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, AskDecision: true})))
		for _, name := range []string{"action_hello", "approk_run_action", "approk_submit_script", "approk_ask_decision"} {
			schema := asMap(t, mustJSON(tools[name].InputSchema))
			prop, _ := schema["properties"].(map[string]any)["ticket"].(map[string]any)
			if prop["type"] != "string" || prop["description"] != "optional; "+want {
				t.Errorf("base %q, %s: ticket = %v", base, name, prop)
			}
			if req, _ := schema["required"].([]any); slices.Contains(req, any("ticket")) {
				t.Errorf("%s: ticket is required", name)
			}
		}
		if s := asMap(t, mustJSON(tools["approk_submit_script"].InputSchema)); s["additionalProperties"] != true {
			t.Errorf("approk_submit_script: additionalProperties = %v", s["additionalProperties"])
		}
		if all := string(mustJSON(tools)); strings.Contains(all, "tracker.example.com") {
			t.Error("the tools name the base URL")
		}
	}
}

// Over REST and MCP a decision gives the ticket as it is stored and its link;
// a run gives the stored ticket. MCP and REST take the same.
func TestTicketInAnswers(t *testing.T) {
	t.Parallel()
	for _, base := range []string{ticketBase, ""} {
		en := ticketEnv(t, base)
		tok := en.client("bot", store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, AskDecision: true})
		rest, cs := en.bearer(tok), en.mcp(tok)
		idLink := ""
		if base != "" {
			idLink = base + "888"
		}
		for sent, want := range map[string][2]string{
			"": {"", ""}, "#888": {"888", idLink}, "see the chat": {"see the chat", ""}, "http://tracker.example.com/1": {"http://tracker.example.com/1", ""},
			ticketBase + "888#c": {ticketBase + "888#c", ticketBase + "888#c"},
		} {
			viaREST := webDecision(t, rest, func(m map[string]any) { m["ticket"] = sent })
			out, isErr, text := call(t, cs, "approk_ask_decision", decisionBody(func(m map[string]any) { m["ticket"] = sent }))
			if isErr {
				t.Fatalf("ticket %q: %s", sent, text)
			}
			for _, id := range []string{viaREST, out["decision_id"].(string)} {
				var d map[string]any
				rest.do("GET", "/api/v1/decisions/"+id, nil, &d)
				m, _, _ := call(t, cs, "approk_get_decision", map[string]any{"decision_id": id})
				for how, d := range map[string]map[string]any{"REST": d, "MCP": m} {
					if d["ticket"] != want[0] || d["ticket_url"] != want[1] {
						t.Errorf("base %q, ticket %q over %s: ticket %v, ticket_url %v; want %q", base, sent, how, d["ticket"], d["ticket_url"], want)
					}
				}
				rest.do("POST", "/api/v1/decisions/"+id+"/cancel", nil, nil)
			}
		}
		sub := adhocSubmission(nil)
		sub["ticket"] = " #888"
		out, isErr, text := call(t, cs, "approk_submit_script", sub)
		if isErr {
			t.Fatal(text)
		}
		var r struct{ Run store.Run }
		if st := rest.do("GET", "/api/v1/runs/"+out["run_id"].(string), nil, &r); st != 200 || r.Run.Ticket != "888" {
			t.Errorf("run: %d, ticket %q", st, r.Run.Ticket)
		}
		if st := rest.do("POST", "/api/v1/decisions", decisionBody(func(m map[string]any) { m["ticket"], m["ticket_url"] = "888", ticketBase+"888" }), nil); st != 400 {
			t.Errorf("ticket and ticket_url: %d, want 400", st)
		}
	}
}

// The filter ticket over REST and MCP: an ID and its URL find each other with a
// base URL, and a decision of another client only with read_all_decisions.
func TestTicketFilterOverRESTAndMCP(t *testing.T) {
	t.Parallel()
	for _, base := range []string{ticketBase, ""} {
		en := ticketEnv(t, base)
		v := &visibility{env: en}
		own := en.client("one", store.Permissions{AskDecision: true})
		all := en.client("reader", store.Permissions{ReadAllDecisions: true})
		ids := map[string]string{}
		ask := func(name, tok, ticket string) {
			ids[webDecision(t, en.bearer(tok), func(m map[string]any) { m["ticket"] = ticket })] = name
		}
		ask("id", own, "888")
		ask("url", own, ticketBase+"888")
		ask("other", own, "889")
		ask("foreign", en.client("two", store.Permissions{AskDecision: true}), "888")
		for _, c := range []struct{ tok, ticket, with, without string }{
			{own, "888", "id url", "id"}, {own, "#888", "id url", "id"}, {own, ticketBase + "888", "id url", "url"},
			{all, "888", "foreign id url", "foreign id"}, {all, ticketBase + "888", "foreign id url", "url"}, {all, " ", "", ""},
		} {
			want := c.with
			if base == "" {
				want = c.without
			}
			for _, r := range v.readers(c.tok) {
				ds, _, refusal := r.list(map[string]any{"ticket": c.ticket})
				var got []string
				for _, d := range ds {
					got = append(got, ids[d["id"].(string)])
				}
				slices.Sort(got)
				if refusal != "" || strings.Join(got, " ") != want {
					t.Errorf("base %q, %s, ticket %q: %v %s, want %s", base, r.name, c.ticket, got, refusal, want)
				}
			}
		}
	}
}
