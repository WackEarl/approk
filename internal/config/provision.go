package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Provision lists accounts that approk creates at start from files, so that
// secrets can be handed to a container as files (container secrets, a
// mounted directory) without a command in the container and without a value
// that is copied out of it. It only ever creates: an existing user or client
// is left as it is (see internal/provision).
type Provision struct {
	// ReconcilePermissions makes the file the truth for the rights of the
	// clients that exist: at start the rights of a client that is not
	// revoked and whose token is the one of its file are set to exactly
	// those of the file (also a right that is taken away; the list of
	// actions is replaced). Off by default: an existing client is left as
	// it is and a difference is only logged.
	ReconcilePermissions bool `yaml:"reconcile_permissions"`
	// Users are local users, keyed by username.
	Users map[string]ProvisionUser `yaml:"users"`
	// Clients are API clients, keyed by client name.
	Clients map[string]ProvisionClient `yaml:"clients"`
}

// ProvisionUser is a user to create.
type ProvisionUser struct {
	// Role is admin, approver or viewer.
	Role string `yaml:"role"`
	// SecretFile is a file with the password: one line of at least 12
	// characters.
	SecretFile string `yaml:"password_file"`
}

// ProvisionClient is an API client to create with a token from a file. The
// rights are those of "approk client add".
type ProvisionClient struct {
	// TokenFile is a file with the token, "apk_" + 8 + "_" + 48 lowercase
	// hex characters (how to make one: docs/deployment.md).
	TokenFile     string   `yaml:"token_file"`
	Actions       []string `yaml:"actions"`
	SubmitAdhoc   bool     `yaml:"submit_adhoc"`
	SubmitAction  bool     `yaml:"submit_action"`
	ShareDocument bool     `yaml:"share_document"`
	ReadAllRuns   bool     `yaml:"read_all_runs"`
	ReadAudit     bool     `yaml:"read_audit"`
	Cancel        bool     `yaml:"cancel"`
	RequestRevert bool     `yaml:"request_revert"`
	Review        bool     `yaml:"review"`
	// AskDecision is on when the key is missing (nil); false turns it off.
	AskDecision *bool `yaml:"ask_decision"`
	// ReadAllDecisions is off when the key is missing.
	ReadAllDecisions bool `yaml:"read_all_decisions"`
}

func (c *Config) checkProvision() []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(c.Provision.Users)) {
		u, label := c.Provision.Users[name], "provision.users."+name
		if !clientNameRE.MatchString(name) { // the same rule as for client names
			out = append(out, fmt.Sprintf("provision.users: %q is not a username (letters, digits, '.', '_' and '-' only)", name))
		}
		if u.Role != "admin" && u.Role != "approver" && u.Role != "viewer" {
			out = append(out, label+".role: must be admin, approver or viewer")
		}
		if strings.TrimSpace(u.SecretFile) == "" {
			out = append(out, label+".password_file: is required")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Provision.Clients)) {
		cl, label := c.Provision.Clients[name], "provision.clients."+name
		if !clientNameRE.MatchString(name) {
			out = append(out, fmt.Sprintf("provision.clients: %q is not a client name (letters, digits, '.', '_' and '-' only)", name))
		}
		if strings.TrimSpace(cl.TokenFile) == "" {
			out = append(out, label+".token_file: is required")
		}
		seen := map[string]bool{}
		for _, a := range cl.Actions {
			a = strings.TrimSpace(a) // as admin.CheckActions
			switch {
			case a == "":
				out = append(out, label+".actions: contains an empty entry")
			case seen[a]:
				out = append(out, fmt.Sprintf("%s.actions: %q is listed twice", label, a))
			}
			seen[a] = true
		}
	}
	return out
}
