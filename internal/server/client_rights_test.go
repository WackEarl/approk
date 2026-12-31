package server

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/store"
)

// clientRow creates a client with the given rights and returns it and its token.
func (en *env) clientRow(name string, perms store.Permissions) (*store.Client, string) {
	en.t.Helper()
	c, tok, err := admin.CreateClient(en.t.Context(), en.st, "test", name, perms)
	if err != nil {
		en.t.Fatal(err)
	}
	return c, tok
}

func (en *env) rights(id string) store.Permissions {
	en.t.Helper()
	c, err := en.st.ClientByID(en.t.Context(), id)
	if err != nil {
		en.t.Fatal(err)
	}
	return c.Permissions
}

func (en *env) rightsAudit() []store.AuditEntry {
	en.t.Helper()
	es, err := en.st.SearchAudit(en.t.Context(), store.AuditFilter{Event: admin.RightsEvent, Limit: 100})
	if err != nil {
		en.t.Fatal(err)
	}
	return es
}

type patchReply struct {
	Client  *store.Client `json:"client"`
	Changes []string      `json:"changes"`
}

// PATCH /api/v1/admin/clients/{id}: only the rights that are named change.
func TestAPIPatchClient(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c, tok := en.clientRow("bot", store.Permissions{Actions: []string{"a", "b"}, Cancel: true, AskDecision: true, SubmitAdhoc: true})
	adm := en.session("admin")
	path := "/api/v1/admin/clients/" + c.ID

	var got patchReply
	if st := adm.do("PATCH", path, map[string]any{"confirm_password": password, "permissions": map[string]any{"ask_decision": false}}, &got); st != 200 ||
		!slices.Equal(got.Changes, []string{"-ask_decision"}) || got.Client == nil || got.Client.Name != "bot" {
		t.Fatalf("patch: %d %+v", st, got)
	}
	want := store.Permissions{Actions: []string{"a", "b"}, Cancel: true, SubmitAdhoc: true}
	if p := en.rights(c.ID); p.AskDecision || !p.Cancel || !p.SubmitAdhoc || !slices.Equal(p.Actions, want.Actions) {
		t.Errorf("rights now %+v, want the others unchanged", p)
	}

	// actions replaces the list; false and true are both fine
	if st := adm.do("PATCH", path, map[string]any{"confirm_password": password, "permissions": map[string]any{"actions": []string{"z"}, "review": true}}, &got); st != 200 ||
		!slices.Equal(got.Changes, []string{"+review", "actions+=z", "actions-=a,b"}) {
		t.Fatalf("actions: %d %+v", st, got)
	}
	if p := en.rights(c.ID); !slices.Equal(p.Actions, []string{"z"}) || !p.Review {
		t.Errorf("rights now %+v", p)
	}
	// no change: 200 with an empty list (not null) and no audit entry
	n := len(en.rightsAudit())
	var raw map[string]any
	if st := adm.do("PATCH", path, map[string]any{"confirm_password": password, "permissions": map[string]any{"review": true}}, &raw); st != 200 {
		t.Fatal(st)
	}
	if ch, ok := raw["changes"].([]any); !ok || len(ch) != 0 || len(en.rightsAudit()) != n {
		t.Errorf("unchanged: %v, %d audit entries (was %d)", raw["changes"], len(en.rightsAudit()), n)
	}

	for name, body := range map[string]any{
		"unknown right": map[string]any{"permissions": map[string]any{"admin": true}},
		"name":          map[string]any{"name": "other"},
		"name inside":   map[string]any{"permissions": map[string]any{"name": "other"}},
		"token":         map[string]any{"token": "apk_x"},
		"token inside":  map[string]any{"permissions": map[string]any{"token": "apk_x"}},
		"empty body":    map[string]any{},
		"empty rights":  map[string]any{"permissions": map[string]any{}},
		"wrong type":    map[string]any{"permissions": map[string]any{"cancel": "yes"}},
		"null":          map[string]any{"permissions": map[string]any{"cancel": nil}},
		"empty entry":   map[string]any{"permissions": map[string]any{"actions": []string{"a", ""}}},
		"duplicate":     map[string]any{"permissions": map[string]any{"actions": []string{"a", "a"}}},
	} {
		before := en.rights(c.ID)
		if st := adm.do("PATCH", path, body, nil); st != 400 {
			t.Errorf("%s: status %d, want 400", name, st)
		}
		if after := en.rights(c.ID); !slices.Equal(after.Actions, before.Actions) || after.Cancel != before.Cancel || after.Review != before.Review {
			t.Errorf("%s: the rights changed on a refused request", name)
		}
	}
	if cl, _ := en.st.ClientByID(t.Context(), c.ID); cl.Name != "bot" {
		t.Errorf("the name changed: %s", cl.Name)
	}

	if st := adm.do("PATCH", "/api/v1/admin/clients/nobody", map[string]any{"confirm_password": password, "permissions": map[string]any{"cancel": true}}, nil); st != 404 {
		t.Errorf("unknown client: %d, want 404", st)
	}
	rev, _ := en.clientRow("gone", store.Permissions{})
	if err := admin.RevokeClient(t.Context(), en.st, "test", rev.ID); err != nil {
		t.Fatal(err)
	}
	if st := adm.do("PATCH", "/api/v1/admin/clients/"+rev.ID, map[string]any{"confirm_password": password, "permissions": map[string]any{"cancel": true}}, nil); st != 409 {
		t.Errorf("revoked client: %d, want 409", st)
	}
	if en.rights(rev.ID).Cancel {
		t.Error("the rights of a revoked client changed")
	}

	// The token is the same one after all of this.
	if cl, _ := en.st.ClientByID(t.Context(), c.ID); cl.TokenPrefix != c.TokenPrefix || cl.TokenHash != c.TokenHash || tok == "" {
		t.Error("the token changed")
	}

	// Audit: the REST change is recorded with the user.
	es := en.rightsAudit()
	if len(es) != 2 || es[0].Actor != "user:admin" || es[1].Actor != "user:admin" || es[1].Details != "client=bot -ask_decision" ||
		es[0].Details != "client=bot +review actions+=z actions-=a,b" {
		t.Errorf("audit %+v", es)
	}
	for _, e := range es {
		if strings.Contains(e.Details, tok) || strings.Contains(e.Details, c.TokenHash) {
			t.Errorf("the audit details hold a secret: %q", e.Details)
		}
	}
}

// Nobody but a user session of an admin can change rights: not a client
// token with every right (no self-service), not an approver or a viewer.
func TestAPIPatchClientOnlyAnAdminSession(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	victim, _ := en.clientRow("victim", store.Permissions{})
	all := store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, SubmitAction: true, ShareDocument: true, ReadAllRuns: true, ReadAudit: true,
		Cancel: true, RequestRevert: true, Review: true, AskDecision: true, ReadAllDecisions: true}
	strong, strongTok := en.clientRow("strong", all)
	body := map[string]any{"confirm_password": password, "permissions": map[string]any{"cancel": true, "actions": []string{"*"}}}

	for name, c := range map[string]*caller{
		"client with every right": en.bearer(strongTok),
		"approver":                en.session("alice"),
		"viewer":                  en.session("victor"),
	} {
		for _, id := range []string{victim.ID, strong.ID} { // also its own rights
			if st := c.do("PATCH", "/api/v1/admin/clients/"+id, body, nil); st != 403 {
				t.Errorf("%s: PATCH %d, want 403", name, st)
			}
		}
	}
	if st := en.bearer("").do("PATCH", "/api/v1/admin/clients/"+victim.ID, body, nil); st != 401 {
		t.Errorf("anonymous: %d, want 401", st)
	}
	// An admin session without the CSRF token.
	if st := withoutCSRF(en.session("admin")).do("PATCH", "/api/v1/admin/clients/"+victim.ID, body, nil); st != 403 {
		t.Errorf("without CSRF: %d, want 403", st)
	}
	if p := en.rights(victim.ID); p.Cancel || len(p.Actions) != 0 {
		t.Errorf("the rights of the victim changed: %+v", p)
	}
	if p := en.rights(strong.ID); !slices.Equal(p.Actions, []string{"*"}) {
		t.Errorf("the rights of the strong client changed: %+v", p)
	}
	if len(en.rightsAudit()) != 0 {
		t.Errorf("a refused request wrote audit entries")
	}
}

// No MCP tool changes a client, its rights or its token, whatever the rights
// of the caller are.
func TestMCPHasNoClientAdminTool(t *testing.T) {
	t.Parallel()
	en := newEnv(t, hello())
	_, tok := en.clientRow("strong", store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, SubmitAction: true, ShareDocument: true,
		ReadAllRuns: true, ReadAudit: true, Cancel: true, RequestRevert: true, Review: true, AskDecision: true, ReadAllDecisions: true})
	names := toolNames(t, en.mcp(tok))
	if len(names) == 0 || names["approk_ask_decision"] == nil {
		t.Fatalf("tools %v", names)
	}
	for name := range names {
		low := strings.ToLower(name)
		for _, bad := range []string{"client", "right", "permission", "token", "admin", "grant", "rotate", "revoke", "user"} {
			if strings.Contains(low, bad) {
				t.Errorf("tool %q looks like an administration tool (%q)", name, bad)
			}
		}
	}
}

// The change applies to the next request with the same token: ask, take the
// right away (the open decision stays), give it back.
func TestRightsChangeAppliesNextRequest(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c, tok := en.clientRow("bot", store.Permissions{AskDecision: true})
	bot := en.bearer(tok)
	adm, alice := en.session("admin"), en.session("alice")
	set := func(on bool) {
		t.Helper()
		if st := adm.do("PATCH", "/api/v1/admin/clients/"+c.ID, map[string]any{"confirm_password": password, "permissions": map[string]any{"ask_decision": on}}, nil); st != 200 {
			t.Fatalf("patch %v: %d", on, st)
		}
	}

	var made decisionCreated
	if st := bot.do("POST", "/api/v1/decisions", decisionBody(nil), &made); st != 201 {
		t.Fatalf("ask: %d", st)
	}
	if _, has := toolNames(t, en.mcp(tok))["approk_ask_decision"]; !has {
		t.Error("tools/list lacks approk_ask_decision while the right is on")
	}

	set(false)
	if st := bot.do("POST", "/api/v1/decisions", decisionBody(nil), nil); st != 403 {
		t.Fatalf("ask after the right was taken: %d, want 403", st)
	}
	if _, has := toolNames(t, en.mcp(tok))["approk_ask_decision"]; has {
		t.Error("tools/list shows approk_ask_decision after the right was taken")
	}
	// The open decision stays open and a person can still answer it; the
	// client cannot read it any more.
	if st := bot.do("GET", "/api/v1/decisions/"+made.ID, nil, nil); st != 403 {
		t.Errorf("GET by the client without the right: %d, want 403", st)
	}
	var read decisionRead
	if st := alice.do("GET", "/api/v1/decisions/"+made.ID, nil, &read); st != 200 || read.State != "open" {
		t.Fatalf("the person sees: %d %+v", st, read)
	}
	if st := alice.do("POST", "/api/v1/decisions/"+made.ID+"/answer", map[string]any{"key": "a"}, &read); st != 200 || read.State != "answered" {
		t.Errorf("answer: %d %+v", st, read)
	}

	set(true)
	if st := bot.do("POST", "/api/v1/decisions", decisionBody(nil), nil); st != 201 {
		t.Fatalf("ask after the right was given back: %d, want 201", st)
	}
	if _, has := toolNames(t, en.mcp(tok))["approk_ask_decision"]; !has {
		t.Error("tools/list lacks approk_ask_decision after the right was given back")
	}
}

// ask_decision is on for a new client unless it is switched off: REST and the
// form of the admin page.
func TestAskDecisionDefaultServer(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	adm := en.session("admin")
	var made struct {
		Client *store.Client `json:"client"`
	}
	for _, tc := range []struct {
		name string
		body map[string]any
		want bool
	}{
		{"rest-no-permissions", map[string]any{"confirm_password": password, "name": "rest-no-permissions"}, true},
		{"rest-no-key", map[string]any{"confirm_password": password, "name": "rest-no-key", "permissions": map[string]any{"actions": []string{"x"}}}, true},
		{"rest-true", map[string]any{"confirm_password": password, "name": "rest-true", "permissions": map[string]any{"ask_decision": true}}, true},
		{"rest-false", map[string]any{"confirm_password": password, "name": "rest-false", "permissions": map[string]any{"ask_decision": false}}, false},
	} {
		if st := adm.do("POST", "/api/v1/admin/clients", tc.body, &made); st != 201 || made.Client.Permissions.AskDecision != tc.want {
			t.Errorf("%s: %d, ask_decision = %v, want %v", tc.name, st, made.Client.Permissions.AskDecision, tc.want)
		}
	}

	web := webLogin(t, en, "admin")
	// the form of the admin page has the box checked
	_, page := web.page("/admin")
	if !strings.Contains(page, `name="ask_decision" checked`) {
		t.Error("the box ask_decision of the form New client is not checked")
	}
	// a box that is left out of the post (unchecked) turns it off, a checked one on
	for name, want := range map[string]bool{"form-on": true, "form-off": false} {
		v := url.Values{"confirm_password": {password}, "name": {name}}
		if want {
			v.Set("ask_decision", "on")
		}
		if st, _, _ := web.form("/admin/clients", v); st != 200 {
			t.Fatalf("%s: %d", name, st)
		}
		c, err := admin.FindClient(t.Context(), en.st, name)
		if err != nil || c.Permissions.AskDecision != want {
			t.Errorf("%s: %+v, %v; want ask_decision %v", name, c, err, want)
		}
	}
}

// The page "Edit rights" of the admin pages.
func TestAdminClientRights(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c, tok := en.clientRow("bot", store.Permissions{Actions: []string{"a", "group:g"}, Cancel: true, AskDecision: true})
	web := webLogin(t, en, "admin")
	edit := "/admin/clients/" + c.ID + "/edit"

	// The admin page links to it; the page shows the state of every right.
	if _, page := web.page("/admin"); !strings.Contains(page, `href="`+edit+`"`) {
		t.Error("the admin page has no link Edit rights")
	}
	st, page := web.page(edit)
	if st != 200 {
		t.Fatalf("GET edit: %d", st)
	}
	for _, name := range admin.RightNames() {
		on := name == "cancel" || name == "ask_decision"
		has := strings.Contains(page, `name="`+name+`" checked>`)
		if strings.Contains(page, `name="`+name+`"`) == false || has != on {
			t.Errorf("right %s: checked = %v, want %v", name, has, on)
		}
	}
	for _, want := range []string{`value="a, group:g"`, "apk_" + c.TokenPrefix + "_", `action="/admin/clients/` + c.ID + `/rights"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, tok) || strings.Contains(page, c.TokenHash) {
		t.Error("the page shows the token")
	}

	// Save: ask_decision off (box not sent), review on, actions replaced.
	stt, loc, _ := web.form("/admin/clients/"+c.ID+"/rights", url.Values{"confirm_password": {password}, "cancel": {"on"}, "review": {"on"}, "actions": {"a, new-*"}})
	if stt != 303 || !strings.HasPrefix(loc, "/admin?msg=") {
		t.Fatalf("POST: %d %q", stt, loc)
	}
	msg, _ := url.QueryUnescape(strings.TrimPrefix(loc, "/admin?msg="))
	if !strings.Contains(msg, "-ask_decision") || !strings.Contains(msg, "+review") || !strings.Contains(msg, "actions+=new-*") || !strings.Contains(msg, "actions-=group:g") {
		t.Errorf("the message does not name the changes: %q", msg)
	}
	p := en.rights(c.ID)
	if p.AskDecision || !p.Review || !p.Cancel || !slices.Equal(p.Actions, []string{"a", "new-*"}) {
		t.Errorf("rights now %+v", p)
	}
	if cl, _ := en.st.ClientByID(t.Context(), c.ID); cl.TokenHash != c.TokenHash || cl.TokenPrefix != c.TokenPrefix || cl.Name != "bot" {
		t.Error("token or name changed")
	}
	if es := en.rightsAudit(); len(es) != 1 || es[0].Actor != "user:admin" || es[0].Details != "client=bot -ask_decision +review actions+=new-* actions-=group:g" {
		t.Errorf("audit %+v", es)
	}

	// Saving the same again changes nothing and writes nothing.
	web.form("/admin/clients/"+c.ID+"/rights", url.Values{"confirm_password": {password}, "cancel": {"on"}, "review": {"on"}, "actions": {"a new-*"}})
	if len(en.rightsAudit()) != 1 {
		t.Error("an unchanged save wrote an audit entry")
	}

	// A list with a duplicate is refused and nothing changes.
	if st, _, _ := web.form("/admin/clients/"+c.ID+"/rights", url.Values{"confirm_password": {password}, "actions": {"x, x"}}); st != 400 {
		t.Errorf("duplicate action: %d, want 400", st)
	}
	if got := en.rights(c.ID); !slices.Equal(got.Actions, p.Actions) || !got.Cancel {
		t.Errorf("a refused save changed the rights: %+v", got)
	}

	// No CSRF token: 403 and nothing changes.
	before := en.rights(c.ID)
	if st, _, _ := web.form("/admin/clients/"+c.ID+"/rights", url.Values{"confirm_password": {password}, "csrf": {"bad"}, "review": {"on"}, "actions": {"zzz"}}); st != 403 {
		t.Errorf("bad CSRF: %d, want 403", st)
	}
	if got := en.rights(c.ID); !slices.Equal(got.Actions, before.Actions) {
		t.Errorf("a post without CSRF changed the rights: %+v", got)
	}
}

func TestAdminClientRightsRefusals(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	c, tok := en.clientRow("bot", store.Permissions{Actions: []string{"a"}})
	rev, _ := en.clientRow("gone", store.Permissions{})
	if err := admin.RevokeClient(t.Context(), en.st, "test", rev.ID); err != nil {
		t.Fatal(err)
	}
	edit, save := "/admin/clients/"+c.ID+"/edit", "/admin/clients/"+c.ID+"/rights"
	form := url.Values{"confirm_password": {password}, "cancel": {"on"}, "ask_decision": {"on"}, "actions": {"hijack"}}
	unchanged := func(what string) {
		t.Helper()
		if p := en.rights(c.ID); p.Cancel || p.AskDecision || !slices.Equal(p.Actions, []string{"a"}) {
			t.Errorf("%s: the rights changed: %+v", what, p)
		}
		if len(en.rightsAudit()) != 0 {
			t.Errorf("%s: an audit entry was written", what)
		}
	}

	// approver and viewer: forbidden
	for _, user := range []string{"alice", "victor"} {
		w := webLogin(t, en, user)
		if st, _ := w.page(edit); st != 403 {
			t.Errorf("%s GET edit: %d, want 403", user, st)
		}
		if st, _, _ := w.form(save, form); st != 403 {
			t.Errorf("%s POST: %d, want 403", user, st)
		}
	}
	// no session: redirect to the sign-in page
	anon := &caller{en: en, hc: webLogin(t, en, "admin").hc}
	anon.hc.Jar = nil
	if resp := anon.req("GET", edit, nil, ""); resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Errorf("anonymous GET: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if st, loc, _ := anon.form(save, form); st != 303 || !strings.HasPrefix(loc, "/login") {
		t.Errorf("anonymous POST: %d %s", st, loc)
	}
	// a client token, even one with every right, is not a session
	strong, strongTok := en.clientRow("strong", store.Permissions{Actions: []string{"*"}, SubmitAdhoc: true, AskDecision: true})
	for name, token := range map[string]string{"client token": tok, "strong client token": strongTok} {
		cl := en.bearer(token)
		cl.hc = &http.Client{CheckRedirect: noRedirects}
		if resp := cl.req("GET", edit, nil, ""); resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
			t.Errorf("%s GET: %d %s", name, resp.StatusCode, resp.Header.Get("Location"))
		}
		if st, _, _ := cl.form(save, form); st != 303 {
			t.Errorf("%s POST: %d, want a redirect to the sign-in page", name, st)
		}
		if st, _, _ := cl.form("/admin/clients/"+strong.ID+"/rights", form); st != 303 {
			t.Errorf("%s POST for itself: %d", name, st)
		}
	}
	unchanged("refused callers")
	if p := en.rights(strong.ID); !p.SubmitAdhoc || !slices.Equal(p.Actions, []string{"*"}) {
		t.Errorf("the strong client changed: %+v", p)
	}

	// a revoked client: a message on the admin page, no change
	adm := webLogin(t, en, "admin")
	for name, do := range map[string]func() (int, string){
		"GET": func() (int, string) {
			r := adm.req("GET", "/admin/clients/"+rev.ID+"/edit", nil, "")
			return r.StatusCode, r.Header.Get("Location")
		},
		"POST": func() (int, string) {
			st, loc, _ := adm.form("/admin/clients/"+rev.ID+"/rights", url.Values{"confirm_password": {password}, "cancel": {"on"}})
			return st, loc
		},
	} {
		if st, loc := do(); st != 303 || !strings.HasPrefix(loc, "/admin?msg=") || !strings.Contains(loc, "revoked") {
			t.Errorf("revoked client %s: %d %q", name, st, loc)
		}
	}
	if en.rights(rev.ID).Cancel || len(en.rightsAudit()) != 0 {
		t.Error("the rights of a revoked client changed")
	}
	if st, _ := adm.page("/admin/clients/nobody/edit"); st != 404 {
		t.Errorf("unknown client: %d, want 404", st)
	}
}

// The admin page and the API: read_all_decisions is off unless it is given.
func TestReadAllDecisionsRightServer(t *testing.T) {
	t.Parallel()
	en := newEnv(t)
	web := webLogin(t, en, "admin")
	_, page := web.page("/admin")
	contains(t, page, `name="read_all_decisions">`)
	lacks(t, page, `<li class="chip">read_all_decisions</li>`)
	for name, want := range map[string]bool{"form-off": false, "form-on": true} {
		v := url.Values{"confirm_password": {password}, "name": {name}, "ask_decision": {"on"}}
		if want {
			v.Set("read_all_decisions", "on")
		}
		if st, _, _ := web.form("/admin/clients", v); st != 200 {
			t.Fatalf("%s: %d", name, st)
		}
		if c, err := admin.FindClient(t.Context(), en.st, name); err != nil || c.Permissions.ReadAllDecisions != want {
			t.Errorf("%s: %+v, %v", name, c, err)
		}
	}
	_, page = web.page("/admin")
	contains(t, page, `<li class="chip">read_all_decisions</li>`)

	adm := en.session("admin")
	var made struct {
		Client *store.Client `json:"client"`
	}
	if st := adm.do("POST", "/api/v1/admin/clients", map[string]any{"confirm_password": password, "name": "rest"}, &made); st != 201 || made.Client.Permissions.ReadAllDecisions {
		t.Fatalf("create: %d %+v", st, made.Client)
	}
	for _, on := range []bool{true, false} {
		if st := adm.do("PATCH", "/api/v1/admin/clients/"+made.Client.ID, map[string]any{"confirm_password": password, "permissions": map[string]any{"read_all_decisions": on}}, nil); st != 200 || en.rights(made.Client.ID).ReadAllDecisions != on {
			t.Errorf("patch %v: %d", on, st)
		}
	}
}
