package engine

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/store"
)

const ticketBase = "https://tracker.example.com/tasks/"

// Every form of a ticket is accepted at every place, with and without a base
// URL, and stored as it was sent apart from spaces around it and the # of an ID.
func TestTicketFormsAreAccepted(t *testing.T) {
	tickets := map[string]string{
		"": "", "888": "888", " #888 ": "888", "ABC-12": "ABC-12", "see the chat": "see the chat", "#1 and #2": "#1 and #2",
		ticketBase + "888": ticketBase + "888", "https://other.example/a?b=c": "https://other.example/a?b=c",
		ticketBase + "888#comment-5": ticketBase + "888#comment-5", "http://tracker.example.com/1": "http://tracker.example.com/1",
		strings.Repeat("x", 2000): strings.Repeat("x", 2000),
	}
	for name, base := range map[string]string{"base": ticketBase, "no base": ""} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) {
				c.Tickets.BaseURL = base
				c.Limits.MaxPendingPerClient, c.Decisions.MaxOpenPerClient = 100, 100
			})
			en.addRevertableAction()
			c := en.decisionClient("c1", true)
			for in, want := range tickets {
				orig := en.succeededRun()
				for place, request := range map[string]func() (*Created, error){
					"action": func() (*Created, error) {
						return en.e.RequestFixed(t.Context(), bot, "act", map[string]any{"host": "h2"}, "r", in, false)
					},
					"adhoc": func() (*Created, error) {
						return en.e.SubmitAdhoc(t.Context(), bot, &action.Submission{Title: "x", Reason: "r", Ticket: in, Parts: []action.Part{part("a", action.Reversible, "echo hi")}})
					},
					"revert": func() (*Created, error) {
						return en.e.RequestRevert(t.Context(), RevertCaller{User: approver}, orig.ID, "", in)
					},
				} {
					got, err := request()
					if err != nil {
						t.Errorf("%s, ticket %.40q: %v", place, in, err)
						continue
					}
					if r, err := en.st.GetRun(t.Context(), got.Run.ID); err != nil || r.Ticket != want {
						t.Errorf("%s, ticket %.40q: stored %.40q, %v", place, in, r.Ticket, err)
					}
					// Make room for the next one: the same request again would be this one.
					if err := en.e.Cancel(t.Context(), got.Run.ID, "test"); err != nil {
						t.Fatal(err)
					}
				}
				d, err := en.ask(c, func(r *DecisionRequest) { r.Ticket = in })
				if err != nil || d.TicketURL != want {
					t.Errorf("decision, ticket %.40q: %+v, %v", in, d, err)
				}
			}
		})
	}
}

// A ticket that comes from an older run stays as it is stored there, also one
// that a new request would change.
func TestTicketInheritedStaysUnchanged(t *testing.T) {
	const old = " #888 "
	t.Run("request again", func(t *testing.T) {
		for _, kind := range []string{"fixed", "adhoc"} {
			en, iso := newIsoEnv(t)
			en.cfg.Tickets.BaseURL = ticketBase
			en.addAction(action.Action{ID: "act", Title: "t", Parts: []action.Part{part("a", action.Reversible, "exit 0")}})
			var c *Created
			var err error
			if kind == "fixed" {
				c, err = en.e.RequestFixed(t.Context(), bot, "act", nil, "r", "", false)
			} else {
				c, err = en.e.SubmitAdhoc(t.Context(), bot, &action.Submission{Title: "x", Reason: "r", Parts: []action.Part{part("a", action.Reversible, "echo hi")}})
			}
			if err != nil {
				t.Fatal(err)
			}
			en.setTicket(c.Run.ID, old)
			got, err := en.e.RequestAgain(t.Context(), staleRun(t, en, iso, c.Run.ID).ID, approver)
			if err != nil || got.Run.Ticket != old {
				t.Errorf("%s: %+v, %v; want the ticket %q", kind, got, err, old)
			}
		}
	})
	t.Run("revert", func(t *testing.T) {
		en := newEnv(t, func(c *config.Config) { c.Tickets.BaseURL = ticketBase })
		en.addRevertableAction()
		for _, sent := range []string{"", " \n"} {
			orig := en.succeededRun()
			en.setTicket(orig.ID, old)
			got, err := en.e.RequestRevert(t.Context(), RevertCaller{User: approver}, orig.ID, "", sent)
			if err != nil || got.Run.Ticket != old {
				t.Errorf("sent %q: %+v, %v; want the ticket %q", sent, got, err, old)
			}
		}
	})
}

// setTicket writes a ticket straight into the database.
func (en *env) setTicket(runID, ticket string) {
	en.t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(en.dbDir, "approk.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		en.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE runs SET ticket = ? WHERE id = ?`, ticket, runID); err != nil {
		en.t.Fatal(err)
	}
}

func TestTicketRefusals(t *testing.T) {
	en := newEnv(t, func(c *config.Config) { c.Tickets.BaseURL = ticketBase })
	en.addRevertableAction()
	c := en.decisionClient("c1", true)
	for name, tweak := range map[string]func(*DecisionRequest){
		"both":                 func(in *DecisionRequest) { in.Ticket, in.TicketURL = "888", ticketBase+"888" },
		"both the same":        func(in *DecisionRequest) { in.Ticket, in.TicketURL = ticketBase+"888", ticketBase+"888" },
		"ticket_url ID":        func(in *DecisionRequest) { in.TicketURL = "888" },
		"ticket_url text":      func(in *DecisionRequest) { in.TicketURL = "see the chat" },
		"ticket_url fragment":  func(in *DecisionRequest) { in.TicketURL = ticketBase + "888#c" },
		"ticket too long":      func(in *DecisionRequest) { in.Ticket = strings.Repeat("x", 2001) },
		"ticket invisible":     func(in *DecisionRequest) { in.Ticket = "88\u202e8" },
		"ticket invisible end": func(in *DecisionRequest) { in.Ticket = "888\r" },
	} {
		if d, err := en.ask(c, tweak); !isValidation(err) {
			t.Errorf("%s: %+v, %v; want it refused", name, d, err)
		}
	}
	// The raw value is checked, before the spaces around it are removed.
	if _, err := en.e.RequestFixed(t.Context(), bot, "act", nil, "r", "888\r", false); !isValidation(err) {
		t.Errorf("run with an invisible character at the end: %v", err)
	}
}

// The filter finds the ID and the URL base + ID in both directions, and with
// the client only its own decisions. Everything else is an exact comparison.
func TestTicketFilter(t *testing.T) {
	for name, base := range map[string]string{"base": ticketBase, "no base": ""} {
		t.Run(name, func(t *testing.T) {
			en := newEnv(t, func(c *config.Config) { c.Tickets.BaseURL = base })
			for id, d := range map[string][2]string{
				"id": {"c1", "888"}, "url": {"c1", ticketBase + "888"}, "comment": {"c1", ticketBase + "888#comment-5"}, "other": {"c1", "https://other.example/888"},
				"longer": {"c1", "8888"}, "text": {"c1", "see the chat"}, "none": {"c1", ""}, "foreign": {"c2", "888"},
			} {
				if err := en.st.CreateDecision(t.Context(), &store.Decision{ID: id, ClientID: d[0], Question: "q", Options: abOptions(), TicketURL: d[1], ExpiresAt: time.Now().Add(time.Hour)}, 0, 0); err != nil {
					t.Fatal(err)
				}
			}
			onlyID, onlyURL := []string{"id", "url"}, []string{"id", "url"}
			if base == "" {
				onlyID, onlyURL = []string{"id"}, []string{"url"}
			}
			for _, c := range []struct {
				client, ticket string
				want           []string
			}{
				{"c1", "888", onlyID}, {"c1", " #888", onlyID}, {"c1", ticketBase + "888", onlyURL},
				{"", "888", append([]string{"foreign"}, onlyID...)},
				{"c1", ticketBase + "888#comment-5", []string{"comment"}}, {"c1", "https://other.example/888", []string{"other"}},
				{"c1", "see the chat", []string{"text"}}, {"c1", "chat", nil}, {"c1", ticketBase, nil},
				{"c1", " ", nil}, {"", " \t", nil}, // not the same as no filter
			} {
				ds, _, err := en.e.ListDecisions(t.Context(), DecisionSearch{ClientID: c.client, Ticket: c.ticket, Limit: 50})
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, d := range ds {
					got = append(got, d.ID)
				}
				slices.Sort(got)
				if !slices.Equal(got, c.want) {
					t.Errorf("client %q, ticket %q: %v, want %v", c.client, c.ticket, got, c.want)
				}
			}
		})
	}
}
