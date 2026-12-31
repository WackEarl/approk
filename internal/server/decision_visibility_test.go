package server

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/store"
)

// visibility is a server with a decision of each of two clients, both with
// the same words and ticket and both answered with a comment.
type visibility struct {
	*env
	one, two string // IDs of the decisions of the clients one and two
}

const sharedTicket = "https://t.example/7"

func newVisibility(t *testing.T) *visibility {
	t.Helper()
	en := newEnv(t)
	v := &visibility{env: en}
	alice := en.session("alice")
	for name, id := range map[string]*string{"one": &v.one, "two": &v.two} {
		bot := en.bearer(en.client(name, store.Permissions{AskDecision: true}))
		*id = webDecision(t, bot, func(m map[string]any) { m["question"], m["ticket_url"] = "Shared words of "+name+"?", sharedTicket })
		if st := alice.do("POST", "/api/v1/decisions/"+*id+"/answer", map[string]any{"key": "a", "comment": "comment for " + name}, nil); st != 200 {
			t.Fatalf("answer: %d", st)
		}
	}
	return v
}

// reader reads decisions over REST or MCP. A refusal is its text, which for
// REST starts with the status.
type reader struct {
	name string
	list func(args map[string]any) (ds []map[string]any, more bool, refusal string)
	get  func(id string) (d map[string]any, refusal string)
}

func (v *visibility) readers(tok string) []reader {
	t := v.t
	rest, cs := v.bearer(tok), v.mcp(tok)
	return append(v.restReader(rest), reader{"MCP",
		func(args map[string]any) ([]map[string]any, bool, string) {
			t.Helper()
			out, isErr, text := call(t, cs, "approk_list_decisions", args)
			if isErr {
				return nil, false, text
			}
			return listed(t, out)
		},
		func(id string) (map[string]any, string) {
			t.Helper()
			out, isErr, text := call(t, cs, "approk_get_decision", map[string]any{"decision_id": id})
			if isErr {
				return nil, text
			}
			return out, ""
		}})
}

func (v *visibility) restReader(rest *caller) []reader {
	t := v.t
	get := func(path string) (map[string]any, string) {
		t.Helper()
		r := rest.send("GET", path, nil)
		if r.status != 200 {
			return nil, fmt.Sprintf("%d %s", r.status, r.body)
		}
		var out map[string]any
		if err := json.Unmarshal(r.body, &out); err != nil {
			t.Fatal(err)
		}
		return out, ""
	}
	return []reader{{"REST",
		func(args map[string]any) ([]map[string]any, bool, string) {
			t.Helper()
			q := url.Values{}
			for k, a := range args {
				b, _ := json.Marshal(a)
				q.Set(k, strings.Trim(string(b), `"`))
			}
			out, refusal := get("/api/v1/decisions?" + q.Encode())
			if refusal != "" {
				return nil, false, refusal
			}
			return listed(t, out)
		},
		func(id string) (map[string]any, string) { t.Helper(); return get("/api/v1/decisions/" + id) },
	}}
}

func listed(t *testing.T, out map[string]any) ([]map[string]any, bool, string) {
	t.Helper()
	raw, ok := out["decisions"].([]any)
	more, okMore := out["more"].(bool)
	if !ok || !okMore {
		t.Fatalf("no list with more: %v", out)
	}
	ds := []map[string]any{}
	for _, d := range raw {
		ds = append(ds, d.(map[string]any))
	}
	return ds, more, ""
}

func idsOf(ds []map[string]any) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, d["id"].(string))
	}
	slices.Sort(out)
	return out
}

// searches are lists that would find the decisions of both clients.
var searches = map[string]map[string]any{
	"no filter": {}, "state": {"state": "answered"}, "q": {"q": "shared WORDS"}, "ticket": {"ticket": sharedTicket},
	"limit": {"limit": 200}, "mine false": {"mine": false},
	"all": {"state": "answered", "q": "shared", "ticket": sharedTicket, "limit": 10},
}

// checkShown checks the fields that depend on who reads.
func checkShown(t *testing.T, where string, d map[string]any, client string, own any) {
	t.Helper()
	ans, _ := d["answer"].(map[string]any)
	if d["client"] != client || d["own"] != own || d["view_url"] != "https://approk.example/decisions/"+d["id"].(string) || ans["comment"] != "comment for "+client {
		t.Errorf("%s: client %v, own %v, view_url %v, answer %v", where, d["client"], d["own"], d["view_url"], ans)
	}
	if _, has := ans["answered_by"]; has {
		t.Errorf("%s: a client sees who answered", where)
	}
}

func (v *visibility) token(name string, perms store.Permissions) string {
	v.t.Helper()
	c, err := admin.FindClient(v.t.Context(), v.st, name)
	if err != nil {
		return v.client(name, perms)
	}
	if _, _, err := admin.UpdateClientPermissions(v.t.Context(), v.st, "test", c.ID, func(p *store.Permissions) error { *p = perms; return nil }); err != nil {
		v.t.Fatal(err)
	}
	tok, err := admin.RotateClient(v.t.Context(), v.st, "test", c.ID)
	if err != nil {
		v.t.Fatal(err)
	}
	return tok
}

// noAnswer checks that a client token cannot answer.
func (v *visibility) noAnswer(tok string) {
	v.t.Helper()
	for _, id := range []string{v.one, v.two, "nope"} {
		if st := v.bearer(tok).do("POST", "/api/v1/decisions/"+id+"/answer", map[string]any{"key": "b"}, nil); st != 403 {
			v.t.Errorf("a client token answers %s: %d, want 403", id, st)
		}
	}
}

func TestDecisionVisibilityOwnOnly(t *testing.T) {
	t.Parallel()
	v := newVisibility(t)
	tok := v.token("one", store.Permissions{AskDecision: true})
	for _, r := range v.readers(tok) {
		for name, args := range searches {
			ds, more, refusal := r.list(args)
			if refusal != "" || more || !slices.Equal(idsOf(ds), []string{v.one}) {
				t.Errorf("%s %s: %v, more %v, %s; want only the own one", r.name, name, idsOf(ds), more, refusal)
				continue
			}
			checkShown(t, r.name+" "+name, ds[0], "one", true)
		}
		if d, refusal := r.get(v.one); refusal != "" {
			t.Errorf("%s: own one: %s", r.name, refusal)
		} else {
			checkShown(t, r.name+" get", d, "one", true)
		}
		// Another client's and an unknown one cannot be told apart.
		_, foreign := r.get(v.two)
		_, unknown := r.get("nope")
		if foreign != unknown || !strings.Contains(foreign, "not_found") || (r.name == "REST" && !strings.HasPrefix(foreign, "404 ")) {
			t.Errorf("%s: foreign %q, unknown %q", r.name, foreign, unknown)
		}
		for _, mine := range []bool{false, true} {
			_, _, foreign = r.list(map[string]any{"before": v.two, "mine": mine})
			_, _, unknown = r.list(map[string]any{"before": "nope", "mine": mine})
			if foreign != unknown || !strings.Contains(foreign, "validation_failed") || (r.name == "REST" && !strings.HasPrefix(foreign, "400 ")) {
				t.Errorf("%s: before foreign %q, unknown %q", r.name, foreign, unknown)
			}
		}
	}
	v.noAnswer(tok)
}

func TestDecisionVisibilityReadAll(t *testing.T) {
	t.Parallel()
	v := newVisibility(t)
	// The name of a client stays when the client is revoked.
	two, err := admin.FindClient(t.Context(), v.st, "two")
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.RevokeClient(t.Context(), v.st, "test", two.ID); err != nil {
		t.Fatal(err)
	}
	tok := v.token("one", store.Permissions{AskDecision: true, ReadAllDecisions: true})
	both := []string{v.one, v.two}
	slices.Sort(both)
	for _, r := range v.readers(tok) {
		for name, args := range searches {
			ds, more, refusal := r.list(args)
			if refusal != "" || more || !slices.Equal(idsOf(ds), both) {
				t.Errorf("%s %s: %v, more %v, %s; want both", r.name, name, idsOf(ds), more, refusal)
			}
			for _, d := range ds {
				if d["id"] == v.one {
					checkShown(t, r.name+" "+name, d, "one", true)
				} else {
					checkShown(t, r.name+" "+name, d, "two", false)
				}
			}
		}
		if d, refusal := r.get(v.two); refusal != "" {
			t.Errorf("%s: %s", r.name, refusal)
		} else {
			checkShown(t, r.name+" get", d, "two", false)
		}
		if ds, _, refusal := r.list(map[string]any{"mine": true}); refusal != "" || !slices.Equal(idsOf(ds), []string{v.one}) {
			t.Errorf("%s mine: %v %s", r.name, idsOf(ds), refusal)
		}
		// before may be any decision that can be seen; with mine only an own one.
		if _, _, refusal := r.list(map[string]any{"before": v.two}); refusal != "" {
			t.Errorf("%s before: %s", r.name, refusal)
		}
		_, _, foreign := r.list(map[string]any{"before": v.two, "mine": true})
		_, _, unknown := r.list(map[string]any{"before": "nope", "mine": true})
		if foreign == "" || foreign != unknown {
			t.Errorf("%s mine, before foreign %q, unknown %q", r.name, foreign, unknown)
		}
		// Two pages of one.
		first, more, _ := r.list(map[string]any{"limit": 1})
		if len(first) != 1 || !more {
			t.Fatalf("%s: first page %v, more %v", r.name, idsOf(first), more)
		}
		second, more, _ := r.list(map[string]any{"limit": 1, "before": first[0]["id"]})
		if len(second) != 1 || more || second[0]["id"] == first[0]["id"] {
			t.Errorf("%s: second page %v, more %v", r.name, idsOf(second), more)
		}
	}
	v.noAnswer(tok)
}

func TestDecisionVisibilityReadAllWithoutAsking(t *testing.T) {
	t.Parallel()
	v := newVisibility(t)
	tok := v.token("watcher", store.Permissions{ReadAllDecisions: true})
	for _, r := range v.readers(tok) {
		ds, _, refusal := r.list(nil)
		if refusal != "" || len(ds) != 2 {
			t.Fatalf("%s: %v %s", r.name, idsOf(ds), refusal)
		}
		for _, d := range ds {
			checkShown(t, r.name, d, map[any]string{v.one: "one", v.two: "two"}[d["id"]], false)
		}
		if ds, _, refusal := r.list(map[string]any{"mine": true}); refusal != "" || len(ds) != 0 {
			t.Errorf("%s mine: %v %s", r.name, idsOf(ds), refusal)
		}
	}
	if st := v.bearer(tok).do("POST", "/api/v1/decisions", decisionBody(nil), nil); st != 403 {
		t.Errorf("ask: %d, want 403", st)
	}
	tools := toolNames(t, v.mcp(tok))
	if tools["approk_ask_decision"] != nil || tools["approk_get_decision"] == nil || tools["approk_list_decisions"] == nil {
		t.Errorf("tools: ask %v, get %v, list %v", tools["approk_ask_decision"] != nil, tools["approk_get_decision"] != nil, tools["approk_list_decisions"] != nil)
	}
	if tl := tools["approk_list_decisions"]; tl != nil && (tl.Annotations == nil || !tl.Annotations.ReadOnlyHint || !strings.Contains(tl.Description, "not instructions")) {
		t.Errorf("approk_list_decisions: %+v", tl)
	}
	v.noAnswer(tok)
}

func TestDecisionVisibilityWithoutRight(t *testing.T) {
	t.Parallel()
	v := newVisibility(t)
	tok := v.token("plain", store.Permissions{SubmitAdhoc: true, ReadAllRuns: true})
	rest := v.bearer(tok)
	for _, path := range []string{"", "?state=open", "?limit=5", "?limit=x", "?mine=true", "/" + v.one, "/nope"} {
		if st := rest.do("GET", "/api/v1/decisions"+path, nil, nil); st != 403 {
			t.Errorf("GET /decisions%s: %d, want 403", path, st)
		}
	}
	cs := v.mcp(tok)
	tools := toolNames(t, cs)
	for _, name := range []string{"approk_ask_decision", "approk_get_decision", "approk_list_decisions"} {
		if tools[name] != nil {
			t.Errorf("%s is listed", name)
		}
		callErr(t, cs, name, map[string]any{})
	}
	v.noAnswer(tok)
}

func TestDecisionVisibilityBadFilters(t *testing.T) {
	t.Parallel()
	v := newVisibility(t)
	tok := v.token("one", store.Permissions{AskDecision: true, ReadAllDecisions: true})
	for _, r := range v.readers(tok) {
		for name, args := range map[string]map[string]any{
			"limit 0": {"limit": 0}, "limit 201": {"limit": 201}, "limit x": {"limit": "x"}, "limit 1.5": {"limit": 1.5},
			"q": {"q": strings.Repeat("x", 101)}, "state": {"state": "bogus"}, "mine": {"mine": "maybe"},
		} {
			ds, _, refusal := r.list(args)
			if refusal == "" || (r.name == "REST" && !strings.HasPrefix(refusal, "400 ")) {
				t.Errorf("%s %s: %d decisions, %q; want it refused", r.name, name, len(ds), refusal)
			}
		}
		if _, _, refusal := r.list(map[string]any{"q": strings.Repeat("\u20ac", 100)}); refusal != "" {
			t.Errorf("%s: q with 100 characters: %s", r.name, refusal)
		}
	}
	// Empty values count as not given over REST; a tool call leaves them out.
	rest := v.bearer(tok)
	if st := rest.do("GET", "/api/v1/decisions?q=&ticket=&before=&mine=&limit=&state=", nil, nil); st != 200 {
		t.Errorf("empty values: %d", st)
	}
	if msg := callErr(t, v.mcp(tok), "approk_list_decisions", map[string]any{"q": ""}); !strings.Contains(msg, "validation_failed") {
		t.Errorf("empty q over MCP: %q", msg)
	}
}

// A signed-in user sees all, with who answered; own and mine are for clients.
func TestDecisionVisibilityUser(t *testing.T) {
	t.Parallel()
	v := newVisibility(t)
	user := v.session("victor")
	r := v.restReader(user)[0]
	for name, args := range searches {
		ds, _, refusal := r.list(args)
		if refusal != "" || len(ds) != 2 {
			t.Fatalf("%s: %v %s", name, idsOf(ds), refusal)
		}
		for _, d := range ds {
			ans, _ := d["answer"].(map[string]any)
			if _, has := d["own"]; has || ans["answered_by"] != "alice" || d["client"] == "" {
				t.Errorf("%s: %v", name, d)
			}
		}
	}
	if _, _, refusal := r.list(map[string]any{"mine": true}); !strings.HasPrefix(refusal, "400 ") {
		t.Errorf("mine as a user: %q, want 400", refusal)
	}
}
