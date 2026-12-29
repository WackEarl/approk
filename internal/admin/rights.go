package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/WackEarl/approk/internal/store"
)

// RightsEvent is the audit event of a change of the rights of a client.
const RightsEvent = "client_rights_changed"

// maxRightsDetails bounds the audit details of a change, in bytes.
const maxRightsDetails = 500

// flag is one on/off right of a client.
type flag struct {
	name string
	ref  func(*store.Permissions) *bool
}

// flags lists the on/off rights in the order of RightNames.
var flags = []flag{
	{"submit_adhoc", func(p *store.Permissions) *bool { return &p.SubmitAdhoc }},
	{"submit_action", func(p *store.Permissions) *bool { return &p.SubmitAction }},
	{"share_document", func(p *store.Permissions) *bool { return &p.ShareDocument }},
	{"read_all_runs", func(p *store.Permissions) *bool { return &p.ReadAllRuns }},
	{"read_audit", func(p *store.Permissions) *bool { return &p.ReadAudit }},
	{"cancel", func(p *store.Permissions) *bool { return &p.Cancel }},
	{"request_revert", func(p *store.Permissions) *bool { return &p.RequestRevert }},
	{"review", func(p *store.Permissions) *bool { return &p.Review }},
	{"ask_decision", func(p *store.Permissions) *bool { return &p.AskDecision }},
	{"read_all_decisions", func(p *store.Permissions) *bool { return &p.ReadAllDecisions }},
}

// RightNames returns the names of the on/off rights of a client (all of the
// rights except actions), in a fixed order.
func RightNames() []string {
	out := make([]string, len(flags))
	for i, f := range flags {
		out[i] = f.name
	}
	return out
}

// RightsChange says which rights to change. What it does not name stays as
// it is.
type RightsChange struct {
	// Flags sets on/off rights by name (see RightNames).
	Flags map[string]bool
	// Actions replaces the list of allowed actions; nil leaves it.
	Actions *[]string
	// AddActions and RemoveActions change single patterns of the list,
	// after Actions was applied. Removing a pattern that is not there is no
	// error.
	AddActions, RemoveActions []string
}

// Empty reports whether the change names nothing.
func (c RightsChange) Empty() bool {
	return len(c.Flags) == 0 && c.Actions == nil && len(c.AddActions) == 0 && len(c.RemoveActions) == 0
}

// Apply changes p. It refuses an unknown right and an invalid list of actions
// (see CheckActions) and leaves p as it was in that case.
func (c RightsChange) Apply(p *store.Permissions) error {
	out := *p
	out.Actions = slices.Clone(p.Actions)
	for name, on := range c.Flags {
		i := slices.IndexFunc(flags, func(f flag) bool { return f.name == name })
		if i < 0 {
			return invalid(fmt.Sprintf("unknown right %q", name))
		}
		*flags[i].ref(&out) = on
	}
	if c.Actions != nil {
		list, err := CheckActions(*c.Actions)
		if err != nil {
			return err
		}
		out.Actions = list
	}
	if len(c.AddActions) > 0 {
		add, err := CheckActions(c.AddActions)
		if err != nil {
			return err
		}
		for _, a := range add {
			if !slices.Contains(out.Actions, a) {
				out.Actions = append(out.Actions, a)
			}
		}
	}
	if len(c.RemoveActions) > 0 {
		rm, err := CheckActions(c.RemoveActions)
		if err != nil {
			return err
		}
		out.Actions = slices.DeleteFunc(out.Actions, func(a string) bool { return slices.Contains(rm, a) })
	}
	*p = out
	return nil
}

// CheckActions trims a list of action patterns and refuses an empty entry and
// a duplicate (the rules of provision.clients.NAME.actions).
func CheckActions(list []string) ([]string, error) {
	var out []string
	for _, a := range list {
		a = strings.TrimSpace(a)
		switch {
		case a == "":
			return nil, invalid("actions: contains an empty entry")
		case slices.Contains(out, a):
			return nil, invalid(fmt.Sprintf("actions: %q is listed twice", a))
		}
		out = append(out, a)
	}
	return out, nil
}

// ParseRightsJSON reads the "permissions" object of a change request: the
// key "actions" is a list of strings, every other key is an on/off right
// (RightNames) with a boolean. An unknown key, a value of the wrong type and
// an empty object are refused.
func ParseRightsJSON(raw map[string]json.RawMessage) (RightsChange, error) {
	var c RightsChange
	if len(raw) == 0 {
		return c, invalid("permissions: name at least one right to change")
	}
	for key, v := range raw {
		if string(v) == "null" {
			return c, invalid(fmt.Sprintf("permissions.%s: must not be null", key))
		}
		if key == "actions" {
			var list []string
			if err := json.Unmarshal(v, &list); err != nil || list == nil {
				return c, invalid("permissions.actions: must be a list of strings")
			}
			c.Actions = &list
			continue
		}
		if !slices.Contains(RightNames(), key) {
			return c, invalid(fmt.Sprintf("permissions: unknown right %q", key))
		}
		var on bool
		if err := json.Unmarshal(v, &on); err != nil {
			return c, invalid(fmt.Sprintf("permissions.%s: must be true or false", key))
		}
		if c.Flags == nil {
			c.Flags = map[string]bool{}
		}
		c.Flags[key] = on
	}
	return c, nil
}

// RightsOf returns the rights a person sees: the full state of p as a change
// (every right named), used by forms that save all of them.
func RightsOf(p store.Permissions) RightsChange {
	c := RightsChange{Flags: map[string]bool{}}
	for _, f := range flags {
		c.Flags[f.name] = *f.ref(&p)
	}
	list := slices.Clone(p.Actions)
	if list == nil {
		list = []string{}
	}
	c.Actions = &list
	return c
}

// DiffPermissions describes what changed from old to now, sorted: first the
// on/off rights by name ("+name" gained, "-name" lost), then "actions+=a,b"
// and "actions-=c" (sorted patterns). It names rights and patterns only. The
// result is empty when nothing changed.
func DiffPermissions(old, now store.Permissions) []string {
	var out []string
	names := RightNames()
	slices.Sort(names)
	for _, name := range names {
		i := slices.IndexFunc(flags, func(f flag) bool { return f.name == name })
		b, a := *flags[i].ref(&old), *flags[i].ref(&now)
		switch {
		case !b && a:
			out = append(out, "+"+name)
		case b && !a:
			out = append(out, "-"+name)
		}
	}
	var added, removed []string
	for _, a := range now.Actions {
		if !slices.Contains(old.Actions, a) {
			added = append(added, a)
		}
	}
	for _, a := range old.Actions {
		if !slices.Contains(now.Actions, a) {
			removed = append(removed, a)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	if len(added) > 0 {
		out = append(out, "actions+="+strings.Join(added, ","))
	}
	if len(removed) > 0 {
		out = append(out, "actions-="+strings.Join(removed, ","))
	}
	return out
}

// RightsDetails is the text of the audit entry: "client=NAME" and the
// changes, cut to 500 bytes with an ellipsis. Names of rights and action
// patterns only: never a token, a hash or a secret.
func RightsDetails(client string, changes []string) string {
	s := "client=" + client + " " + strings.Join(changes, " ")
	if len(s) <= maxRightsDetails {
		return s
	}
	const ellipsis = "…"
	s = s[:maxRightsDetails-len(ellipsis)]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + ellipsis
}

// UpdateClientPermissions changes the rights of a client that is not revoked
// and writes the audit entry client_rights_changed for actor. mutate gets the
// current rights (see store.ChangeClientPermissions: read, change and write
// in one transaction) and may be RightsChange.Apply. It returns the client
// as it is now and the changes (see DiffPermissions); when nothing changed it
// returns no changes and writes nothing. Token, callback, name and dates are
// never touched. store.ErrNotFound is an unknown client, store.ErrClientRevoked
// a revoked one.
func UpdateClientPermissions(ctx context.Context, st *store.Store, actor, id string, mutate func(*store.Permissions) error) (*store.Client, []string, error) {
	old, now, err := st.ChangeClientPermissions(ctx, id, mutate)
	if err != nil {
		return nil, nil, err
	}
	c, err := st.ClientByID(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	changes := DiffPermissions(old, now)
	if len(changes) > 0 {
		audit(ctx, st, actor, RightsEvent, RightsDetails(c.Name, changes))
	}
	return c, changes, nil
}
