// Command approk runs the approk service and its admin commands.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/WackEarl/approk/examples"
	"github.com/WackEarl/approk/internal/admin"
	"github.com/WackEarl/approk/internal/callback"
	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/engine"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/lint"
	"github.com/WackEarl/approk/internal/provision"
	"github.com/WackEarl/approk/internal/sandbox"
	"github.com/WackEarl/approk/internal/secretbox"
	"github.com/WackEarl/approk/internal/server"
	"github.com/WackEarl/approk/internal/store"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// commit and date are the commit hash and its time (RFC 3339), set the same way.
var (
	commit string
	date   string
)

const usage = `approk – action service with human approval

Usage:
  approk serve                          run the service
  approk validate                       check the configuration and all action files
  approk user add <name> <role>         add a user (role: admin, approver, viewer); password from stdin
  approk user reset-password <name>     set a new password, read from stdin
  approk user disable|enable <name>
  approk user delete <name>             delete a user (its sessions end; runs keep its name)
  approk user disable-totp <name>       remove the second factor (lost device and recovery codes)
  approk client add <name> [flags]      add an API client and print its token once
      --actions a,b,group:x  --submit-adhoc  --submit-action  --read-all-runs  --read-audit  --cancel  --request-revert  --review  --share-document  --ask-decision (on by default; --ask-decision=false turns it off)  --read-all-decisions
  approk client set <name|id> [flags]   change the rights of a client (the token stays); only the flags you give change
      --actions a,b (replaces the list)  --add-actions a,b  --remove-actions a,b  --submit-adhoc=false  --cancel  ... (the flags of client add, each =true or =false)
  approk client list
  approk client rotate <name|id>        print a new token, the old one stops working
  approk client revoke <name|id>
  approk client callback <name|id> <url|->  set the callback URL (prints a new signing secret) or remove it
  approk backup <file>                  write a consistent copy of the database
  approk doctor                         show what the script sandbox enforces on this host
  approk sandbox-exec [flags] -- cmd    internal: confine and run one script (used by the script executor)
  approk version

Global flag:
  -config <path>   configuration file (default: $APPROK_CONFIG or ./config.yaml)

Environment:
  APPROK_CONFIG       configuration file, like -config
  APPROK_LOG_LEVEL    debug, info (default), warn or error
  APPROK_LOG_FORMAT   text (default) or json
`

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

type app struct {
	cfgPath string
	stdin   io.Reader
	out     io.Writer
	errOut  io.Writer
	log     *slog.Logger
}

// audit records a command line change. A failing audit write is logged and
// does not fail the command: the change has already been made.
func (a *app) audit(ctx context.Context, st *store.Store, event, details string) {
	if err := st.Audit(ctx, "cli", event, "", "", details); err != nil {
		a.log.Error("audit write failed", "event", event, "error", err)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("approk", flag.ContinueOnError)
	fs.SetOutput(stderr)
	def := os.Getenv("APPROK_CONFIG")
	if def == "" {
		def = "config.yaml"
	}
	cfgPath := fs.String("config", def, "configuration file")
	fs.Usage = func() {} // run prints the usage itself: to stdout for a help request, to stderr for a mistake
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprint(stderr, usage)
		return 2
	}
	logger, logErr := newLogger(stderr, os.Getenv)
	a := &app{cfgPath: *cfgPath, stdin: stdin, out: stdout, errOut: stderr, log: logger}
	rest := fs.Args()
	if len(rest) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	// A help request never starts the command. sandbox-exec is left out:
	// everything after its "--" belongs to the script.
	if rest[0] != "sandbox-exec" && rest[0] != "help" && wantsHelp(rest[1:]) {
		fmt.Fprint(stdout, commandUsage(rest[0]))
		return 0
	}
	if logErr != nil && !slices.Contains([]string{"version", "help", "sandbox-exec", "-h", "-help", "--help"}, rest[0]) {
		fmt.Fprintln(stderr, "error:", logErr)
		return 1
	}
	var err error
	switch rest[0] {
	case "serve":
		err = a.serve(ctx, rest[1:])
	case "validate":
		err = a.validate(ctx)
	case "user":
		err = a.user(ctx, rest[1:])
	case "client":
		err = a.client(ctx, rest[1:])
	case "backup":
		if len(rest) != 2 {
			err = errUsage
		} else {
			err = a.backup(ctx, rest[1])
		}
	case "doctor":
		err = a.doctor(rest[1:])
	case "sandbox-exec":
		return sandbox.Main(rest[1:])
	case "version":
		fmt.Fprintln(stdout, version)
	case "-h", "-help", "--help":
		fmt.Fprint(stdout, usage)
	case "help":
		if len(rest) > 1 {
			fmt.Fprint(stdout, commandUsage(rest[1]))
		} else {
			fmt.Fprint(stdout, usage)
		}
	default:
		err = errUsage
	}
	if errors.Is(err, errUsage) {
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

var errUsage = errors.New("usage")

// wantsHelp reports whether args ask for help.
func wantsHelp(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool { return a == "-h" || a == "-help" || a == "--help" })
}

// commandUsage returns the part of the usage text that belongs to one
// command: its lines and their continuation lines. For a name that is no
// command it is the whole usage text.
func commandUsage(cmd string) string {
	var out strings.Builder
	in := false
	for line := range strings.Lines(usage) {
		switch {
		case strings.HasPrefix(line, "  approk "+cmd+" ") || strings.TrimSpace(line) == "approk "+cmd:
			in = true
		case strings.HasPrefix(line, "  approk "):
			in = false
		case !strings.HasPrefix(line, "      "):
			in = false
		}
		if in {
			out.WriteString(line)
		}
	}
	if out.Len() == 0 {
		return usage
	}
	return "Usage:\n" + out.String() + "\nGlobal flag:\n  -config <path>   configuration file (default: $APPROK_CONFIG or ./config.yaml)\n"
}

func (a *app) config() (*config.Config, error) {
	return config.Load(a.cfgPath)
}

func openStore(ctx context.Context, cfg *config.Config) (*store.Store, error) {
	if err := os.MkdirAll(cfg.Paths.Data, 0o700); err != nil {
		return nil, err
	}
	return store.Open(ctx, databasePath(cfg))
}

// withStore calls f with the database for the commands that change it next to
// the service. They create a missing database, but leave migrating an existing
// one to the service.
func (a *app) withStore(ctx context.Context, f func(*config.Config, *store.Store) error) error {
	cfg, err := a.config()
	if err != nil {
		return err
	}
	if err := refuseOldSchema(ctx, databasePath(cfg)); err != nil {
		return err
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	return f(cfg, st)
}

func secretKey() (string, error) {
	if k := os.Getenv("APPROK_SECRET_KEY"); k != "" {
		return k, nil
	}
	if f := os.Getenv("APPROK_SECRET_KEY_FILE"); f != "" {
		b, err := os.ReadFile(f) //nolint:gosec // G703: path comes from the operator's environment, not from request data
		if err != nil {
			return "", fmt.Errorf("APPROK_SECRET_KEY_FILE: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return "", nil
}

// minSecretKeyLen is the length below which the key is likely a hand-picked
// passphrase instead of random data. The key is stretched with Argon2id, which
// slows guessing down but does not make a short passphrase safe.
const minSecretKeyLen = 16

// checkSecretKey logs a warning for a missing or short secret key.
func checkSecretKey(log *slog.Logger, key string) {
	switch {
	case key == "":
		log.Warn("APPROK_SECRET_KEY is not set: actions with secret parameters are refused")
	case len(key) < minSecretKeyLen:
		log.Warn("APPROK_SECRET_KEY is short; use random data of at least 32 characters (for example `openssl rand -hex 32`)")
	}
}

func buildEngine(cfg *config.Config, st *store.Store, log *slog.Logger) (*engine.Engine, error) {
	so, err := sandboxOptions(cfg)
	if err != nil {
		return nil, err
	}
	execs := map[string]executor.Executor{}
	for alias, ec := range cfg.Executors {
		ex, err := executor.New(alias, ec, executor.Options{DataDir: cfg.Paths.Data, KillGrace: cfg.Limits.KillGrace.D(), Sandbox: so, Version: version})
		if err != nil {
			return nil, err
		}
		execs[alias] = ex
	}
	key, err := secretKey()
	if err != nil {
		return nil, err
	}
	checkSecretKey(log, key)
	linter := lint.Local{UseShellcheck: cfg.Lint.Shellcheck == nil || *cfg.Lint.Shellcheck}
	return engine.New(cfg, st, execs, linter, secretbox.New(key), log), nil
}

// provisionOptions returns what to create at start: the bootstrap admin of
// the environment and the users and clients of the config, with their
// secret files.
func provisionOptions(cfg *config.Config, so executor.SandboxOptions, getenv func(string) string) provision.Options {
	opts := provision.Options{
		Bootstrap: provision.Bootstrap{
			User:       getenv("APPROK_BOOTSTRAP_USER"),
			SecretFile: absPath(getenv("APPROK_BOOTSTRAP_PASSWORD_FILE")),
		},
		Script:               provision.ScriptUser{UID: so.RunAs.UID, GID: so.RunAs.GID, Set: so.RunAs.Set},
		ReconcilePermissions: cfg.Provision.ReconcilePermissions,
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Provision.Users)) {
		u := cfg.Provision.Users[name]
		opts.Users = append(opts.Users, provision.User{Name: name, Role: u.Role, SecretFile: u.SecretFile})
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Provision.Clients)) {
		c := cfg.Provision.Clients[name]
		opts.Clients = append(opts.Clients, provision.Client{Name: name, TokenFile: c.TokenFile, Permissions: store.Permissions{
			Actions: c.Actions, SubmitAdhoc: c.SubmitAdhoc, SubmitAction: c.SubmitAction, ShareDocument: c.ShareDocument,
			ReadAllRuns: c.ReadAllRuns, ReadAudit: c.ReadAudit, Cancel: c.Cancel, RequestRevert: c.RequestRevert, Review: c.Review, AskDecision: c.AskDecision == nil || *c.AskDecision,
			ReadAllDecisions: c.ReadAllDecisions,
		}})
	}
	return opts
}

// absPath makes a path from the environment absolute, like the paths of the
// config file; "" stays "".
func absPath(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// noArgs parses the arguments of a command that takes none. An unknown flag
// (--test-mode, which no longer exists, for one) is reported by name.
func (a *app) noArgs(name string, args []string) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.errOut)
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return errUsage
	}
	return nil
}

// removedEnvWarnings names the environment variables of the removed test
// mode that are still set. They are ignored: sign-in is always on.
func removedEnvWarnings(getenv func(string) string) []string {
	var out []string
	for _, name := range []string{"APPROK_TEST_MODE", "APPROK_TEST_MODE_ALLOW_EXISTING"} {
		if getenv(name) != "" {
			out = append(out, name+" is set, but test mode was removed in this version: the variable is ignored and sign-in stays on. Remove it from the environment and log in with a real user or a client token")
		}
	}
	return out
}

func (a *app) serve(ctx context.Context, args []string) error {
	// Not dumpable: a script that runs as approk's own user cannot read
	// approk's environment or memory through /proc.
	if err := sandbox.ProtectProcess(); err != nil {
		a.log.Warn("cannot make the approk process non-dumpable", "error", err)
	}
	if err := a.noArgs("serve", args); err != nil {
		return err
	}
	if err := removedBootstrapPassword(os.LookupEnv); err != nil {
		return err
	}
	for _, w := range removedEnvWarnings(os.Getenv) {
		a.log.Warn(w)
	}
	// life is the lifetime of the background services: engine jobs,
	// callback and push delivery, document pruning. It ends when serve
	// returns; the explicit Shutdown and Stop calls keep the shutdown order.
	// Runs that already started are not bound to it (see engine.execute).
	life, endLife := context.WithCancel(ctx)
	defer endLife()
	cfg, err := a.config()
	if err != nil {
		return err
	}
	so, err := sandboxOptions(cfg)
	if err != nil {
		return err
	}
	ms, warnings, err := loadMetricsSettings(os.Getenv, cfg.Server.Listen, provision.ScriptUser{UID: so.RunAs.UID, GID: so.RunAs.GID, Set: so.RunAs.Set})
	if err != nil {
		return fmt.Errorf("metrics: %w", err)
	}
	for _, w := range warnings {
		a.log.Warn("metrics: " + w)
	}
	// Before anything is created: a data directory of another user must stop
	// the start before approk writes a database into it.
	if err := checkDataOwner(cfg, so); err != nil {
		return err
	}
	if so.RunAs.Set {
		syscall.Umask(0o077) // new database and archive files stay private
	}
	for _, d := range []string{cfg.Paths.Actions, cfg.Paths.Archive} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	restoreUmask := privateUmask() // the database files are created private
	st, err := openStore(ctx, cfg)
	restoreUmask()
	if err != nil {
		return dataOpenHint(err, cfg, os.Geteuid())
	}
	defer st.Close()
	protectData(cfg, so, a.log)
	if hasScriptExecutor(cfg) {
		abi := sandbox.ABI()
		a.log.Info("script sandbox", "landlock_abi", abi, "run_as", so.RunAs.String(), "required", so.Required, "allow_unconfined", so.AllowUnconfined)
		for _, w := range sandboxWarnings(cfg, so, abi) {
			a.log.Warn("sandbox: " + w)
		}
	}
	for _, w := range dockerWarnings(cfg) {
		a.log.Warn("docker: " + w)
	}
	for _, w := range plaintextWarnings(cfg) {
		a.log.Warn("plaintext: " + w)
	}
	if w := baseURLWarning(cfg); w != "" {
		a.log.Warn(w)
	}
	if err := provision.Run(ctx, a.log, st, provisionOptions(cfg, so, os.Getenv)); err != nil {
		return fmt.Errorf("provisioning: %w", err)
	}
	e, err := buildEngine(cfg, st, a.log)
	if err != nil {
		return err
	}
	if cfg.InstallExamplesEnabled() {
		a.installExamples(ctx, e)
	}
	cb, err := callback.New(st, cfg, e.Box(), a.log, version)
	if err != nil {
		return err
	}
	if names, err := cb.UnknownClients(ctx); err != nil {
		a.log.Warn("callbacks.clients: cannot check the client names", "error", err)
	} else if len(names) > 0 {
		a.log.Warn(unknownClientsWarning(len(names)), "clients", names)
	}
	if names, err := cb.PlainHTTPBearerClients(ctx); err != nil {
		a.log.Warn("callbacks: cannot check the callback URLs", "error", err)
	} else if len(names) > 0 {
		a.log.Warn(callback.BearerOverHTTPWarning, "clients", names)
	}
	e.OnEvent(cb.Notify)
	var am *approkMetrics
	if ms.enabled() {
		// Before Start, so that events of the restart recovery are counted.
		am = newApprokMetrics(version, st)
		e.OnEvent(am.onEvent)
		cb.SetResultObserver(am.onCallback)
	}
	cb.Start(life)
	defer cb.Stop(deliveryStopGrace)
	pushSvc, err := startPush(life, cfg, st, e, a.log)
	if err != nil {
		return err
	}
	if pushSvc != nil {
		defer pushSvc.Stop(deliveryStopGrace)
	}
	if err := e.Start(life); err != nil {
		return err
	}
	h, err := server.New(e, version, a.log)
	if err != nil {
		return err
	}
	h.SetBuild(server.NewBuild(version, commit, date))
	h.SetUpdateCheck(cfg.UpdateCheckEnabled())
	if pushSvc != nil { // a nil *Service must not become a non-nil Pusher
		h.SetPusher(pushSvc)
	}
	if am != nil {
		h.SetLoginObserver(am.onLogin)
		var main http.Handler
		if ms.listen == "" {
			main = am.reg.Handler(ms.bearer)
		}
		h.SetMetrics(am.handler(http.HandlerFunc(h.Serve), cfg.Server.MCPPath, main))
	}
	ctx, stop := signal.NotifyContext(life, os.Interrupt, syscall.SIGTERM)
	defer stop()
	go pruneDocuments(ctx, h, a.log)
	srv := &http.Server{Addr: cfg.Server.Listen, Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: time.Minute, WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Server.Listen)
	if err != nil {
		e.Shutdown(engineStopGrace)
		return err
	}
	// /metrics on its own address: nothing else is served there, and
	// /metrics is not served on the main address.
	var metricsLn net.Listener
	var metricsSrv *http.Server
	if am != nil && ms.listen != "" {
		if metricsLn, err = (&net.ListenConfig{}).Listen(ctx, "tcp", ms.listen); err != nil {
			_ = ln.Close()
			e.Shutdown(engineStopGrace)
			return fmt.Errorf("metrics listen: %w", err)
		}
		mm := http.NewServeMux()
		mm.Handle("/metrics", am.reg.Handler(ms.bearer))
		metricsSrv = newMetricsServer(mm)
		metricsErr := make(chan error, 1)
		go func() { metricsErr <- metricsSrv.Serve(metricsLn) }()
		go func() {
			if err := <-metricsErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
				a.log.Error("metrics server stopped with an error", "error", err)
			}
		}()
		defer metricsSrv.Close()
		a.log.Info("metrics listening", "addr", metricsLn.Addr().String(), "path", "/metrics", "protected", ms.bearer != "")
		if ms.bearer == "" && !isLoopbackAddr(metricsLn.Addr()) {
			a.log.Warn("metrics are served without a token on a non-loopback address; set APPROK_METRICS_TOKEN or APPROK_METRICS_TOKEN_FILE, or bind to 127.0.0.1")
		}
	} else if am != nil {
		a.log.Info("metrics enabled", "path", "/metrics", "protected", true)
	}
	errc := make(chan error, 1)
	go func() {
		a.log.Info("approk listening", "addr", cfg.Server.Listen, "version", version)
		errc <- srv.Serve(ln)
	}()
	select {
	case err := <-errc:
		e.Shutdown(engineStopGrace)
		return err
	case <-ctx.Done():
	}
	a.log.Info("shutting down")
	began := time.Now()
	stopServing(context.WithoutCancel(ctx), a.log, h, srv, e)
	a.log.Info("service stopped", "took", time.Since(began).Round(time.Millisecond))
	return nil
}

// The pieces of the shutdown budget. Docker sends SIGKILL ten seconds after
// SIGTERM (the container then exits with 137), so everything below adds up to
// less than that in the worst case: 2 s + 3 s + 2 * 1 s = 7 s.
const (
	httpStopGrace     = 2 * time.Second // open requests finish
	engineStopGrace   = 3 * time.Second // runs are stopped and recorded
	deliveryStopGrace = time.Second     // callbacks and push, each
)

// stopServing stops the HTTP side and then the engine. Long-lived responses
// (live log, MCP calls that wait for a run) are ended first, because
// http.Server.Shutdown would wait for them until its timeout. Requests that
// do not finish within httpStopGrace are cut. Runs that are executing are
// stopped and recorded as interrupted with their locks kept.
func stopServing(ctx context.Context, log *slog.Logger, h *server.Server, srv *http.Server, e *engine.Engine) {
	h.BeginShutdown()
	sctx, cancel := context.WithTimeout(ctx, httpStopGrace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("http shutdown: closing connections that are still open", "err", err)
		if err := srv.Close(); err != nil {
			log.Warn("http close", "err", err)
		}
	}
	e.Shutdown(engineStopGrace)
}

// documentPruner removes expired shared documents.
type documentPruner interface {
	PruneDocuments(ctx context.Context) (int, error)
}

// pruneDocuments removes expired shared documents once an hour until ctx is
// cancelled.
func pruneDocuments(ctx context.Context, h documentPruner, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := h.PruneDocuments(ctx); err != nil {
			if ctx.Err() != nil {
				return // the service is going down; the store may be closed already
			}
			log.Error("prune documents", "err", err)
		} else if n > 0 {
			log.Info("expired documents removed", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// copyDatabase copies the database at src to dst without changing it, and
// says whether there was one. The source is opened read-only (no migration,
// no write), so a running service is not disturbed.
func copyDatabase(ctx context.Context, src, dst string) (bool, error) {
	if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	// A service that is stopped has no -wal and -shm file. Reading creates
	// them and a read-only connection cannot remove them again: they would
	// stay, owned by whoever runs validate (root, in a docker exec), and the
	// service could not open its own database with them. What this call
	// created is removed again. A -wal file that holds something is the
	// service's, and stays.
	var created []string
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(src + suffix); errors.Is(err, fs.ErrNotExist) {
			created = append(created, src+suffix)
		}
	}
	defer func() {
		for _, p := range created {
			if fi, err := os.Lstat(p); err == nil && (fi.Size() == 0 || strings.HasSuffix(p, "-shm")) {
				_ = os.Remove(p)
			}
		}
	}()
	ro, err := store.OpenReadOnly(ctx, src)
	if err != nil {
		return false, fmt.Errorf("open database %s: %w", src, err)
	}
	defer ro.Close()
	if err := ro.Backup(ctx, dst); err != nil {
		return false, fmt.Errorf("read database %s: %w", src, err)
	}
	return true, nil
}

func (a *app) validate(ctx context.Context) error {
	if err := removedBootstrapPassword(os.LookupEnv); err != nil {
		return err
	}
	cfg, err := a.config()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "approk-validate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// Validate against a copy of the real database, so that the saved actions
	// are checked the way the service will check them (and the YAML files
	// against their ids). The real database is opened read-only and is not
	// migrated; the copy is migrated, which is what the next start of this
	// version does, and is removed with the scratch directory. What the check
	// writes (audit entries) goes to the copy.
	dbPath := filepath.Join(cfg.Paths.Data, "approk.db")
	scratch := filepath.Join(dir, "v.db")
	copied, err := copyDatabase(ctx, dbPath, scratch)
	if err != nil {
		return err
	}
	if !copied {
		fmt.Fprintf(a.out, "note: no database at %s, saved actions were not checked\n", dbPath)
	}
	st, err := store.Open(ctx, scratch)
	if err != nil {
		return err
	}
	defer st.Close()
	e, err := buildEngine(cfg, st, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	c, err := e.Reload(ctx)
	if err != nil {
		return err
	}
	bad := 0
	for _, l := range c.Loaded {
		if l.Err != nil {
			bad++
			fmt.Fprintf(a.out, "FAIL %s: %v\n", l.Path, l.Err)
			continue
		}
		fmt.Fprintf(a.out, "ok   %s (%s)\n", l.Path, l.Action.ID)
		if l.Result != nil {
			for _, w := range l.Result.Warnings {
				fmt.Fprintf(a.out, "     warning: %s\n", w)
			}
		}
	}
	// A part that is valid on its own is still refused at run time when the
	// executor leaves it unconfined; say so here, not only in doctor.
	if so, err := sandboxOptions(cfg); err == nil {
		for _, alias := range sortedAliases(cfg) {
			if e := cfg.Executors[alias]; e.Type == "script" && errors.Is(sandbox.Refusal(scriptSpec(e, so), sandbox.ABI()), sandbox.ErrNoneUnconfined) {
				fmt.Fprintf(a.out, "warning: %s\n", noneUnconfinedWarning(alias))
			}
		}
	}
	if w := baseURLWarning(cfg); w != "" {
		fmt.Fprintf(a.out, "warning: %s\n", w)
	}
	provisioning := 0
	if so, err := sandboxOptions(cfg); err == nil {
		provisioning = provisionReport(a.out, cfg, so)
	}
	if bad > 0 {
		return fmt.Errorf("%d action(s) failed validation", bad)
	}
	script := provision.ScriptUser{}
	if so, err := sandboxOptions(cfg); err == nil {
		script = provision.ScriptUser{UID: so.RunAs.UID, GID: so.RunAs.GID, Set: so.RunAs.Set}
	}
	metricsProblems := metricsReport(a.out, cfg.Server.Listen, script)
	if provisioning > 0 {
		return fmt.Errorf("%d provisioning problem(s)", provisioning)
	}
	if metricsProblems > 0 {
		return fmt.Errorf("%d metrics problem(s)", metricsProblems)
	}
	return nil
}

func (a *app) readPassword() (string, error) {
	fmt.Fprint(a.errOut, "Password: ")
	line, err := bufio.NewReader(a.stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no password on stdin")
	}
	fmt.Fprintln(a.errOut)
	return strings.TrimRight(line, "\r\n"), nil
}

func (a *app) user(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return errUsage
	}
	return a.withStore(ctx, func(_ *config.Config, st *store.Store) error {
		switch {
		case args[0] == "add" && len(args) == 3:
			pw, err := a.readPassword()
			if err != nil {
				return err
			}
			if _, err := admin.CreateUser(ctx, st, "cli", args[1], pw, args[2]); err != nil {
				return err
			}
			fmt.Fprintln(a.out, "user created:", args[1])
		case args[0] == "delete" && len(args) == 2:
			u, err := st.UserByName(ctx, args[1])
			if err != nil {
				return err
			}
			if u.Deleted {
				return store.ErrNotFound
			}
			if err := admin.DeleteUser(ctx, st, "cli", "", u.ID); err != nil {
				return err
			}
			fmt.Fprintln(a.out, "user deleted:", args[1])
		case args[0] == "reset-password" && len(args) == 2:
			pw, err := a.readPassword()
			if err != nil {
				return err
			}
			if err := admin.ResetPassword(ctx, st, "cli", args[1], pw); err != nil {
				return err
			}
			fmt.Fprintln(a.out, "password changed:", args[1])
		case (args[0] == "disable" || args[0] == "enable") && len(args) == 2:
			u, err := st.UserByName(ctx, args[1])
			if err != nil {
				return err
			}
			if u.Deleted {
				return store.ErrNotFound
			}
			if err := admin.SetUserDisabled(ctx, st, "cli", u.ID, args[0] == "disable"); err != nil {
				return err
			}
			fmt.Fprintf(a.out, "user %sd: %s\n", args[0], args[1])
		case args[0] == "disable-totp" && len(args) == 2:
			u, err := st.UserByName(ctx, args[1])
			if err != nil {
				return err
			}
			if u.Deleted {
				return store.ErrNotFound
			}
			if err := st.DisableTOTP(ctx, u.ID); err != nil {
				return err
			}
			a.audit(ctx, st, "totp_disabled", "user="+u.Username)
			fmt.Fprintln(a.out, "TOTP removed:", u.Username)
		default:
			return errUsage
		}
		return nil
	})
}

// rights formats client permissions for the list output.
func rights(p store.Permissions) string {
	out := []string{"actions=" + strings.Join(p.Actions, ",")}
	for name, on := range map[string]bool{"submit_adhoc": p.SubmitAdhoc, "submit_action": p.SubmitAction,
		"share_document": p.ShareDocument, "read_all_runs": p.ReadAllRuns, "read_audit": p.ReadAudit, "cancel": p.Cancel,
		"request_revert": p.RequestRevert, "review": p.Review, "ask_decision": p.AskDecision,
		"read_all_decisions": p.ReadAllDecisions} {
		if on {
			out = append(out, name)
		}
	}
	sort.Strings(out[1:])
	return strings.Join(out, " ")
}

func (a *app) client(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	return a.withStore(ctx, func(cfg *config.Config, st *store.Store) error {
		switch args[0] {
		case "add":
			fs := flag.NewFlagSet("client add", flag.ContinueOnError)
			fs.SetOutput(a.errOut)
			actions := fs.String("actions", "", "allowed actions")
			var p store.Permissions
			fs.BoolVar(&p.SubmitAdhoc, "submit-adhoc", false, "")
			fs.BoolVar(&p.SubmitAction, "submit-action", false, "")
			fs.BoolVar(&p.ShareDocument, "share-document", false, "")
			fs.BoolVar(&p.ReadAllRuns, "read-all-runs", false, "")
			fs.BoolVar(&p.ReadAudit, "read-audit", false, "")
			fs.BoolVar(&p.Cancel, "cancel", false, "")
			fs.BoolVar(&p.RequestRevert, "request-revert", false, "")
			fs.BoolVar(&p.Review, "review", false, "")
			fs.BoolVar(&p.AskDecision, "ask-decision", true, "")
			fs.BoolVar(&p.ReadAllDecisions, "read-all-decisions", false, "")
			if len(args) < 2 || strings.HasPrefix(args[1], "-") {
				return errUsage
			}
			if err := fs.Parse(args[2:]); err != nil || fs.NArg() > 0 {
				return errUsage
			}
			for s := range strings.SplitSeq(*actions, ",") {
				if s = strings.TrimSpace(s); s != "" {
					p.Actions = append(p.Actions, s)
				}
			}
			_, tok, err := admin.CreateClient(ctx, st, "cli", args[1], p)
			if err != nil {
				return err
			}
			fmt.Fprintln(a.out, tok)
			fmt.Fprintln(a.errOut, "The token is shown only once.")
		case "set":
			return a.clientSet(ctx, st, args[1:])
		case "list":
			cs, err := st.Clients(ctx)
			if err != nil {
				return err
			}
			for _, c := range cs {
				state := "active"
				if !c.RevokedAt.IsZero() {
					state = "revoked"
				}
				cb := c.CallbackURL
				if cb == "" {
					cb = "-"
				}
				fmt.Fprintf(a.out, "%s\t%s\tapk_%s_…\t%s\t%s\t%s\n", c.ID, c.Name, c.TokenPrefix, state, rights(c.Permissions), cb)
			}
		case "callback":
			if len(args) != 3 {
				return errUsage
			}
			c, err := admin.FindClient(ctx, st, args[1])
			if err != nil {
				return fmt.Errorf("client %s: %w", args[1], err)
			}
			if args[2] == "-" {
				if err := st.SetClientCallback(ctx, c.ID, "", ""); err != nil {
					return err
				}
				a.audit(ctx, st, "callback_removed", "client="+c.Name)
				fmt.Fprintln(a.out, "callback removed:", c.Name)
				return nil
			}
			if err := callback.ValidateURL(args[2]); err != nil {
				return err
			}
			key, err := secretKey()
			if err != nil {
				return err
			}
			sealed, secret := "", callback.NewSecret()
			if sealed, err = secretbox.New(key).Seal([]byte(secret)); err != nil {
				return fmt.Errorf("callbacks need APPROK_SECRET_KEY: %w", err)
			}
			if err := st.SetClientCallback(ctx, c.ID, args[2], sealed); err != nil {
				return err
			}
			a.audit(ctx, st, "callback_set", "client="+c.Name)
			fmt.Fprintln(a.out, secret)
			fmt.Fprintln(a.errOut, "The signing secret is shown only once.")
			if callback.BearerOverPlainHTTP(cfg, c.Name, args[2]) {
				fmt.Fprintln(a.errOut, "warning: "+callback.BearerOverHTTPWarning)
			}
		case "rotate", "revoke":
			if len(args) != 2 {
				return errUsage
			}
			c, err := admin.FindClient(ctx, st, args[1])
			if err != nil {
				return fmt.Errorf("client %s: %w", args[1], err)
			}
			if args[0] == "revoke" {
				if err := admin.RevokeClient(ctx, st, "cli", c.ID); err != nil {
					return err
				}
				fmt.Fprintln(a.out, "revoked:", c.Name)
				return nil
			}
			tok, err := admin.RotateClient(ctx, st, "cli", c.ID)
			if err != nil {
				return err
			}
			fmt.Fprintln(a.out, tok)
			fmt.Fprintln(a.errOut, "The token is shown only once.")
		default:
			return errUsage
		}
		return nil
	})
}

// clientSet is "approk client set <name|id> [flags]": it changes the rights of
// a client that is not revoked, and only those that a flag names. Token,
// callback and name stay. The change is audited as the actor "cli".
func (a *app) clientSet(ctx context.Context, st *store.Store, args []string) error {
	fs := flag.NewFlagSet("client set", flag.ContinueOnError)
	fs.SetOutput(a.errOut)
	actions := fs.String("actions", "", "allowed actions (replaces the list)")
	addActions := fs.String("add-actions", "", "actions to add")
	removeActions := fs.String("remove-actions", "", "actions to remove")
	vals := map[string]*bool{}
	for _, name := range admin.RightNames() {
		vals[name] = fs.Bool(strings.ReplaceAll(name, "_", "-"), false, "")
	}
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return errUsage
	}
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() > 0 {
		return errUsage
	}
	var ch admin.RightsChange
	split := func(s string) []string {
		var out []string
		for part := range strings.SplitSeq(s, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		return out
	}
	named := false
	fs.Visit(func(f *flag.Flag) {
		named = true
		switch f.Name {
		case "actions":
			list := split(*actions)
			if list == nil {
				list = []string{}
			}
			ch.Actions = &list
		case "add-actions":
			ch.AddActions = split(*addActions)
		case "remove-actions":
			ch.RemoveActions = split(*removeActions)
		default:
			if ch.Flags == nil {
				ch.Flags = map[string]bool{}
			}
			name := strings.ReplaceAll(f.Name, "-", "_")
			ch.Flags[name] = *vals[name]
		}
	})
	if !named {
		return errUsage
	}
	c, err := admin.FindClient(ctx, st, args[0])
	if err != nil {
		return fmt.Errorf("client %s: %w", args[0], err)
	}
	c, changes, err := admin.UpdateClientPermissions(ctx, st, "cli", c.ID, ch.Apply)
	if err != nil {
		return fmt.Errorf("client %s: %w", args[0], err)
	}
	if len(changes) == 0 {
		fmt.Fprintf(a.out, "unchanged: %s\t%s\n", c.Name, rights(c.Permissions))
		return nil
	}
	fmt.Fprintf(a.out, "%s\t%s\n", c.Name, rights(c.Permissions))
	return nil
}

// unknownClientsWarning is the log message for callbacks.clients entries that
// match no API client, in the singular or the plural.
func unknownClientsWarning(n int) string {
	if n == 1 {
		return "callbacks.clients names a client that is no API client; its settings are not used"
	}
	return "callbacks.clients names clients that are no API clients; their settings are not used"
}

// removedBootstrapPassword reports an error when the removed plain variable
// APPROK_BOOTSTRAP_PASSWORD is still set (also when it is empty), so that a
// leftover setting is not silently ignored. The value is never shown.
func removedBootstrapPassword(lookup func(string) (string, bool)) error {
	if _, ok := lookup("APPROK_BOOTSTRAP_PASSWORD"); ok {
		return errors.New("APPROK_BOOTSTRAP_PASSWORD is no longer supported: put the password in a file, set APPROK_BOOTSTRAP_PASSWORD_FILE to its path and remove APPROK_BOOTSTRAP_PASSWORD from the environment")
	}
	return nil
}

// installExamples puts the example actions into an actions directory that has
// none, before the engine loads it. A failure is only logged: approk starts
// without the examples, for example when the directory is a read-only mount.
func (a *app) installExamples(ctx context.Context, e *engine.Engine) {
	res, err := e.InstallExamples(examples.Actions())
	if len(res.Skipped) > 0 {
		files := make([]string, len(res.Skipped))
		for i, s := range res.Skipped {
			files[i] = s.File
		}
		a.log.Info("example actions skipped: this configuration has no executor or probe they need (docs/deployment.md, Example actions)", "files", files)
	}
	if err != nil {
		// A read-only mount or a directory of another user is a normal setup
		// (the Compose example mounts ./actions read-only): no warning.
		level := slog.LevelWarn
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			level = slog.LevelInfo
		}
		a.log.Log(ctx, level, "example actions: not installed (set actions.install_examples: false to stop trying)", "dir", e.Config().Paths.Actions, "error", err)
		return
	}
	if len(res.Installed) > 0 {
		a.log.Info("example actions installed into the empty actions directory", "dir", e.Config().Paths.Actions, "files", res.Installed)
	}
}
