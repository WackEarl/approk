// Package provision creates users and API clients at start from files, so
// that an operator can hand secrets to approk (container secrets, a mounted
// directory) without running a command in the container and without copying
// a value out of it.
//
// Provisioning only creates. A user or client that exists is left as it is,
// so it is safe at every start and never undoes what "approk user
// reset-password" or "approk client rotate" or "revoke" did. One exception,
// off by default: with Options.ReconcilePermissions the rights of an existing
// client that is not revoked and has the token of its file are set to those
// of the file. Secret values
// are never logged, printed or returned in an error, and neither is any part
// of a token.
package provision

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/auth"
	"github.com/WackEarl/approk/internal/store"
)

// Actor is the audit actor of everything provisioning creates.
const Actor = "provision"

// Bootstrap is the first admin of an empty installation:
// APPROK_BOOTSTRAP_USER and its password. It is only used while the database
// has no users at all, so it can stay set for good.
type Bootstrap struct {
	// User is the username (APPROK_BOOTSTRAP_USER).
	User string
	// SecretFile is the file with the password
	// (APPROK_BOOTSTRAP_PASSWORD_FILE).
	SecretFile string
}

// User is a user to create.
type User struct {
	Name, Role, SecretFile string
}

// Client is an API client to create.
type Client struct {
	Name, TokenFile string
	Permissions     store.Permissions
}

// Options say what to provision.
type Options struct {
	Bootstrap Bootstrap
	Users     []User
	Clients   []Client
	// ReconcilePermissions sets the rights of existing clients to those of
	// the file (provision.reconcile_permissions).
	ReconcilePermissions bool
	// Script is the user that scripts run as, for the permission warnings.
	Script ScriptUser
}

// plan is Options with the files read and checked.
type plan struct {
	bootstrap *userPlan
	users     []userPlan
	clients   []clientPlan
}

type userPlan struct {
	name, role, file, password string
}

type clientPlan struct {
	name, file, token, prefix, hash string
	perms                           store.Permissions
}

// Names of the settings in messages.
const (
	bootstrapFileSetting = "APPROK_BOOTSTRAP_PASSWORD_FILE"
)

// prepare reads and checks every file. It returns all warnings and all
// problems, so that one run shows everything that is wrong; a plan is only
// usable when there is no problem. The bootstrap is only looked at when
// bootstrapDue (the database has no users); a problem with its file is a
// warning when advisory (validate and doctor do not know whether it is due).
func prepare(opts Options, bootstrapDue, advisory bool) (p plan, warnings []string, problems []error) {
	if b := opts.Bootstrap; bootstrapDue && b.User != "" && b.SecretFile != "" {
		up, w, errs := prepareBootstrap(b, opts.Script)
		warnings = append(warnings, w...)
		for _, err := range errs {
			if advisory {
				warnings = append(warnings, err.Error()+" (this only matters while the database has no users)")
			} else {
				problems = append(problems, err)
			}
		}
		if len(errs) == 0 {
			p.bootstrap = &up
		}
	}
	for _, u := range opts.Users {
		label := "provision.users." + u.Name + ".password_file"
		secret, warning, err := ReadSecretFile(u.SecretFile, opts.Script)
		if err == nil {
			err = auth.ValidatePassword(secret)
		}
		if warning != "" {
			warnings = append(warnings, label+": "+warning)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", label, err))
			continue
		}
		p.users = append(p.users, userPlan{name: u.Name, role: u.Role, file: u.SecretFile, password: secret})
	}
	owner := map[string]string{} // token hash -> client
	for _, c := range opts.Clients {
		label := "provision.clients." + c.Name + ".token_file"
		secret, warning, err := ReadSecretFile(c.TokenFile, opts.Script)
		var prefix, hash string
		if err == nil {
			prefix, hash, err = auth.ParseToken(secret)
		}
		if warning != "" {
			warnings = append(warnings, label+": "+warning)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", label, tokenError(err)))
			continue
		}
		if first, dup := owner[hash]; dup {
			problems = append(problems, fmt.Errorf("%s: the token is the same as the one of client %q; every client needs its own", label, first))
			continue
		}
		owner[hash] = c.Name
		perms := c.Permissions // a copy: the list of the caller stays as it is
		if perms.Actions, err = admin.CheckActions(perms.Actions); err != nil {
			problems = append(problems, fmt.Errorf("provision.clients.%s: %w", c.Name, err))
			continue
		}
		p.clients = append(p.clients, clientPlan{name: c.Name, file: c.TokenFile, token: secret, prefix: prefix, hash: hash, perms: perms})
	}
	return p, warnings, problems
}

// tokenError explains a malformed token without showing it.
func tokenError(err error) error {
	if errors.Is(err, auth.ErrBadToken) {
		return errors.New(`not a valid token: expected "apk_", 8 and 48 lowercase hex characters separated by "_"`)
	}
	return err
}

func prepareBootstrap(b Bootstrap, script ScriptUser) (up userPlan, warnings []string, problems []error) {
	if !admin.ValidName(b.User) {
		problems = append(problems, errors.New("APPROK_BOOTSTRAP_USER: letters, digits, '.', '_' and '-' only"))
	}
	setting, file := bootstrapFileSetting, b.SecretFile
	password, warning, err := ReadSecretFile(file, script)
	if warning != "" {
		warnings = append(warnings, setting+": "+warning)
	}
	if err != nil {
		return up, warnings, append(problems, fmt.Errorf("%s: %w", setting, err))
	}
	if err := auth.ValidatePassword(password); err != nil {
		problems = append(problems, fmt.Errorf("%s: %w", setting, err))
	}
	return userPlan{name: b.User, role: auth.RoleAdmin, file: file, password: password}, warnings, problems
}

// Check reads the files without touching the database and returns what Run
// would warn about and what would make it fail. Neither contains a secret.
func Check(opts Options) (warnings []string, problems []error) {
	_, warnings, problems = prepare(opts, true, true)
	return warnings, problems
}

// Run provisions the bootstrap admin, the users and the clients. Nothing is
// created when any file is unusable or conflicts with what exists: the error
// lists every problem. It logs what it did (never a value).
func Run(ctx context.Context, log *slog.Logger, st *store.Store, opts Options) error {
	n, err := st.CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("provisioning: %w", err)
	}
	p, warnings, problems := prepare(opts, n == 0, false)
	problems = append(problems, conflicts(ctx, st, p)...)
	for _, w := range warnings {
		log.Warn(w)
	}
	if len(problems) > 0 {
		return errors.Join(problems...)
	}
	if p.bootstrap != nil {
		if _, err := admin.CreateUser(ctx, st, Actor, p.bootstrap.name, p.bootstrap.password, auth.RoleAdmin); err != nil {
			return fmt.Errorf("bootstrap user: %w", err)
		}
		log.Info("bootstrap admin created", "user", p.bootstrap.name)
	}
	for _, u := range p.users {
		if err := provisionUser(ctx, log, st, u); err != nil {
			return err
		}
	}
	for _, c := range p.clients {
		if err := provisionClient(ctx, log, st, c, opts.ReconcilePermissions); err != nil {
			return err
		}
	}
	if n, err := st.CountUsers(ctx); err == nil && n == 0 {
		log.Warn("no users yet: create one with 'approk user add <name> admin' or set APPROK_BOOTSTRAP_USER and APPROK_BOOTSTRAP_PASSWORD_FILE")
	}
	return nil
}

// conflicts finds what the database would refuse, before anything is
// created: a new client whose token has the prefix of another client.
func conflicts(ctx context.Context, st *store.Store, p plan) []error {
	if len(p.clients) == 0 {
		return nil
	}
	existing, err := st.Clients(ctx)
	if err != nil {
		return []error{fmt.Errorf("provisioning: %w", err)}
	}
	byName := map[string]bool{}
	byPrefix := map[string]string{}
	for _, c := range existing {
		byName[c.Name] = true
		byPrefix[c.TokenPrefix] = c.Name
	}
	var out []error
	for _, c := range p.clients {
		if byName[c.name] {
			continue
		}
		if other, taken := byPrefix[c.prefix]; taken {
			out = append(out, fmt.Errorf("provision.clients.%s.token_file: the token belongs to the client %q (its token prefix is taken); make a new token", c.name, other))
		}
	}
	return out
}

func provisionUser(ctx context.Context, log *slog.Logger, st *store.Store, u userPlan) error {
	existing, err := st.UserByName(ctx, u.name)
	switch {
	case err == nil && existing.Deleted:
		log.Warn("user was deleted; not created again", "user", u.name, "file", u.file)
		return nil
	case err == nil:
		if auth.CheckPassword(existing.PasswordHash, u.password) {
			log.Info("user already exists, skipping", "user", u.name, "file", u.file)
		} else {
			log.Warn(`user already exists with another password than its file; not changed (use "approk user reset-password" or fix the file)`, "user", u.name, "file", u.file)
		}
		return nil
	case !errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("provisioning user %s: %w", u.name, err)
	}
	if _, err := admin.CreateUser(ctx, st, Actor, u.name, u.password, u.role); err != nil {
		return fmt.Errorf("provisioning user %s: %w", u.name, err)
	}
	log.Info("user created with the password from its file", "user", u.name, "role", u.role, "file", u.file)
	return nil
}

func provisionClient(ctx context.Context, log *slog.Logger, st *store.Store, c clientPlan, reconcile bool) error {
	clients, err := st.Clients(ctx)
	if err != nil {
		return fmt.Errorf("provisioning client %s: %w", c.name, err)
	}
	for _, existing := range clients {
		if existing.Name != c.name {
			continue
		}
		switch {
		case !existing.RevokedAt.IsZero():
			log.Warn(`client is revoked; not enabled again (add a new one with "approk client add")`, "client", c.name, "file", c.file)
		case auth.TokenMatches(c.token, existing.TokenHash):
			return reconcileClient(ctx, log, st, c, existing, reconcile)
		default:
			log.Warn(`client already exists with another token than its file; not changed (use "approk client rotate" or fix the file)`, "client", c.name, "file", c.file)
		}
		return nil
	}
	if _, err := admin.CreateClientWithToken(ctx, st, Actor, c.name, c.token, c.perms); err != nil {
		return fmt.Errorf("provisioning client %s: %w", c.name, err)
	}
	log.Info("client created with the token from its file", "client", c.name, "file", c.file)
	return nil
}

// reconcileClient handles a client that exists with the token of its file.
// With reconcile its rights are set to those of the file (one audit entry with
// the actor "provision", none when they are the same); without it a
// difference is only logged, by the names of the rights.
func reconcileClient(ctx context.Context, log *slog.Logger, st *store.Store, c clientPlan, existing *store.Client, reconcile bool) error {
	want := c.perms
	if !reconcile {
		if diff := admin.DiffPermissions(existing.Permissions, want); len(diff) > 0 {
			log.Info("client already exists, skipping; its rights differ from its file (set provision.reconcile_permissions: true to apply the file)", "client", c.name, "file", c.file, "differences", diff)
		} else {
			log.Info("client already exists, skipping", "client", c.name, "file", c.file)
		}
		return nil
	}
	_, changes, err := admin.UpdateClientPermissions(ctx, st, Actor, existing.ID, func(p *store.Permissions) error {
		*p = want
		p.Actions = slices.Clone(want.Actions)
		return nil
	})
	if err != nil {
		return fmt.Errorf("provisioning client %s: %w", c.name, err)
	}
	if len(changes) == 0 {
		log.Info("client already exists with the rights of its file, skipping", "client", c.name, "file", c.file)
		return nil
	}
	log.Info("client rights set to those of its file", "client", c.name, "changes", changes)
	return nil
}
