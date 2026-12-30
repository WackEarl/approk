package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/store"
)

// Changing the rights of a client without a new token (#548). Only a user
// session of an admin can do it (the web page and the REST call); a client
// token never can, not even one that has every right, and there is no MCP
// tool for it. The change is audited as client_rights_changed.

func (s *Server) routesClientRights() {
	m := s.mux
	m.HandleFunc("PATCH /api/v1/admin/clients/{id}", s.api(adminReq, s.apiPatchClient))
	m.HandleFunc("GET /admin/clients/{id}/edit", s.web(adminReq, s.webEditClientRights))
	m.HandleFunc("POST /admin/clients/{id}/rights", s.web(adminReq, s.webSaveClientRights))
}

// permsFromForm reads the rights of the forms "New client" and "Edit rights":
// one checkbox per on/off right and the list of actions (commas, spaces or
// lines).
func permsFromForm(r *http.Request) store.Permissions {
	var p store.Permissions
	flags := map[string]bool{}
	for _, name := range admin.RightNames() {
		flags[name] = r.PostFormValue(name) != ""
	}
	// Apply cannot fail here: the names are known and there is no list.
	_ = admin.RightsChange{Flags: flags}.Apply(&p)
	p.Actions = strings.FieldsFunc(r.PostFormValue("actions"), func(c rune) bool { return c == ',' || c == ' ' || c == '\n' || c == '\r' || c == '\t' })
	return p
}

// apiPatchClient is PATCH /api/v1/admin/clients/{id}: body
// {"permissions": {...}} and the confirmation. Only the rights that are named change; "actions"
// replaces the list. An unknown key, name, token or an empty body is 400,
// an unknown client 404, a revoked one 409.
func (s *Server) apiPatchClient(w http.ResponseWriter, r *http.Request, p *principal) error {
	var in struct {
		Permissions map[string]json.RawMessage `json:"permissions"`
		confirmation
	}
	if err := decodeJSON(r, &in); err != nil {
		return err
	}
	ch, err := admin.ParseRightsJSON(in.Permissions)
	if err != nil {
		return err
	}
	c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if !c.RevokedAt.IsZero() {
		return store.ErrClientRevoked
	}
	if err := ch.Apply(&c.Permissions); err != nil { // c is a copy; this only checks the change
		return err
	}
	if err := s.confirmAdmin(r.Context(), p, "change_rights", in.confirmation); err != nil {
		return err
	}
	c, changes, err := admin.UpdateClientPermissions(r.Context(), s.st, p.actor(), c.ID, ch.Apply)
	if err != nil {
		return err
	}
	if changes == nil {
		changes = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"client": c, "changes": changes})
	return nil
}

// rightsPage is the data of the page "Edit rights".
type rightsPage struct {
	Client  *store.Client
	Rights  []rightField
	Actions string
	Error   string // why the change was not confirmed
}

type rightField struct {
	Name string
	On   bool
}

// webEditClientRights shows the form with the current rights. A revoked
// client has none to edit: the admin page says so.
func (s *Server) webEditClientRights(w http.ResponseWriter, r *http.Request, p *principal) error {
	c, err := s.st.ClientByID(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	if !c.RevokedAt.IsZero() {
		redirectKind(w, r, "/admin", kindNote, "Client "+c.Name+" is revoked: its rights cannot be changed.")
		return nil
	}
	return s.renderClientRights(w, r, p, http.StatusOK, c, c.Permissions, strings.Join(c.Permissions.Actions, ", "), "")
}

// renderClientRights shows the form with the rights of perms and the text of
// the field "Allowed actions".
func (s *Server) renderClientRights(w http.ResponseWriter, r *http.Request, p *principal, status int, c *store.Client, perms store.Permissions, actions, refused string) error {
	cur := admin.RightsOf(perms)
	page := rightsPage{Client: c, Actions: actions, Error: refused}
	for _, name := range admin.RightNames() {
		page.Rights = append(page.Rights, rightField{Name: name, On: cur.Flags[name]})
	}
	s.render(w, r, p, status, "clientrights", "Edit rights of "+c.Name, page)
	return nil
}

// webSaveClientRights saves the form: every right of the form is set (a box
// that is not checked turns the right off) and the list of actions is
// replaced. It never touches the token, the callback or the name.
func (s *Server) webSaveClientRights(w http.ResponseWriter, r *http.Request, p *principal) error {
	id := r.PathValue("id")
	c, err := s.st.ClientByID(r.Context(), id)
	if err != nil {
		return err
	}
	if !c.RevokedAt.IsZero() {
		redirectKind(w, r, "/admin", kindNote, "Client "+c.Name+" is revoked: its rights were not changed.")
		return nil
	}
	perms := permsFromForm(r)
	ch := admin.RightsOf(perms)
	if _, err := admin.CheckActions(perms.Actions); err != nil {
		return err
	}
	err = s.confirmAdmin(r.Context(), p, "change_rights", formConfirmation(r))
	if ae := refusal(err); ae != nil {
		return s.renderClientRights(w, r, p, ae.status, c, perms, r.PostFormValue("actions"), ae.msg)
	}
	if err != nil {
		return err
	}
	c, changes, err := admin.UpdateClientPermissions(r.Context(), s.st, p.actor(), id, ch.Apply)
	if err != nil {
		return err
	}
	msg, kind := "Rights of "+c.Name+" unchanged.", kindNote
	if len(changes) > 0 {
		msg, kind = "Rights of "+c.Name+" changed: "+strings.Join(changes, " "), ""
	}
	redirectKind(w, r, "/admin", kind, msg)
	return nil
}
