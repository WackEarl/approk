package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/config"
	"github.com/WackEarl/approk/internal/executor"
	"github.com/WackEarl/approk/internal/provision"
	"github.com/WackEarl/approk/internal/sandbox"
)

// sandboxOptions resolves the sandbox settings for this process.
func sandboxOptions(cfg *config.Config) (executor.SandboxOptions, error) {
	runAs, err := sandbox.ParseRunAs(cfg.Sandbox.RunAs, os.Geteuid())
	if err != nil {
		return executor.SandboxOptions{}, err
	}
	l := cfg.Sandbox.Limits
	return executor.SandboxOptions{Required: cfg.Sandbox.Required, AllowUnconfined: cfg.Sandbox.AllowUnconfined, RunAs: runAs,
		ReadPaths: cfg.Sandbox.ReadPaths, WritePaths: cfg.Sandbox.WritePaths,
		Limits: sandbox.ResolveLimits(l.Processes, l.OpenFiles, l.FileSizeMB, runAs.Set)}, nil
}

// protectedPaths are files and directories scripts must never read.
func protectedPaths(cfg *config.Config) []string {
	paths := []string{cfg.Paths.Data, filepath.Join(cfg.Paths.Data, "approk.db"), cfg.Paths.Archive}
	for _, env := range []string{"APPROK_SECRET_KEY_FILE", "APPROK_BOOTSTRAP_PASSWORD_FILE", "APPROK_METRICS_TOKEN_FILE"} {
		if f := os.Getenv(env); f != "" {
			paths = append(paths, f)
		}
	}
	if cfg.Push.VAPIDKeyFile != "" {
		paths = append(paths, cfg.Push.VAPIDKeyFile)
	}
	for _, u := range cfg.Provision.Users {
		paths = append(paths, u.SecretFile)
	}
	for _, c := range cfg.Provision.Clients {
		paths = append(paths, c.TokenFile)
	}
	for _, alias := range sortedAliases(cfg) {
		e := cfg.Executors[alias]
		if e.KeyFile != "" {
			paths = append(paths, e.KeyFile)
		}
		if e.TLS.KeyFile != "" {
			paths = append(paths, e.TLS.KeyFile)
		}
		paths = append(paths, headerFiles(e.Headers)...)
		for _, name := range slices.Sorted(maps.Keys(e.Requests)) {
			paths = append(paths, headerFiles(e.Requests[name].Headers)...)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Callbacks.Clients)) {
		if f := cfg.Callbacks.Clients[name].BearerTokenFile; f != "" {
			paths = append(paths, f)
		}
	}
	return paths
}

// headerFiles lists the files that hold the values of secret headers.
func headerFiles(headers map[string]config.HTTPHeader) []string {
	var files []string
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if f := headers[name].File; f != "" {
			files = append(files, f)
		}
	}
	return files
}

// provisionReport prints what provisioning would warn about and refuse,
// without touching the database, and returns the number of problems. It
// prints paths and reasons, never a secret.
func provisionReport(out io.Writer, cfg *config.Config, so executor.SandboxOptions) int {
	warnings, problems := provision.Check(provisionOptions(cfg, so, os.Getenv))
	for _, w := range warnings {
		fmt.Fprintf(out, "warning: %s\n", w)
	}
	for _, err := range problems {
		fmt.Fprintf(out, "FAIL provisioning: %v\n", err)
	}
	return len(problems)
}

func sortedAliases(cfg *config.Config) []string {
	var out []string
	for a := range cfg.Executors {
		out = append(out, a)
	}
	sort.Strings(out)
	return out
}

func hasScriptExecutor(cfg *config.Config) bool {
	for _, e := range cfg.Executors {
		if e.Type == "script" {
			return true
		}
	}
	return false
}

// noneUnconfinedWarning says that sandbox none without a separate script user
// and without sandbox.allow_unconfined makes the script executor refuse its
// parts. doctor, the start-up log and validate use the same words.
func noneUnconfinedWarning(alias string) string {
	return fmt.Sprintf("executor %s: sandbox none without a separate script user leaves scripts unconfined, so script parts are refused; run approk as root with sandbox.run_as, or set sandbox.allow_unconfined: true if the container or host around approk is the isolation", alias)
}

// scriptSpec is what sandbox.Refusals needs to know about a script executor.
func scriptSpec(e config.Executor, so executor.SandboxOptions) sandbox.Spec {
	return sandbox.Spec{Profile: sandbox.Profile(e.Sandbox), Network: sandbox.Network(e.Network),
		Required: so.Required, AllowUnconfined: so.AllowUnconfined, RunAs: so.RunAs}
}

// sandboxWarnings lists what is not enforced for script executors. It never
// fails: a kernel without Landlock must not stop the service unless
// sandbox.required asks for it, and then the script executor refuses parts.
func sandboxWarnings(cfg *config.Config, so executor.SandboxOptions, abi int) []string {
	if !hasScriptExecutor(cfg) {
		return nil
	}
	var w []string
	if !so.RunAs.Set {
		risk := "they can read approk's data directory, keys and process environment"
		if abi > 0 {
			risk = "only Landlock keeps them away from approk's data directory, keys and process environment"
		}
		w = append(w, fmt.Sprintf("scripts run as the approk user itself (uid %d): %s; run approk as root with sandbox.run_as auto or UID:GID (see docs/deployment.md)", os.Geteuid(), risk))
	}
	for _, alias := range sortedAliases(cfg) {
		e := cfg.Executors[alias]
		if e.Type != "script" {
			continue
		}
		// Without a separate user the script is the supervisor's user and
		// only Landlock ABI 6 keeps it from killing the supervisor, which
		// would leave detached processes behind.
		refusals := sandbox.Refusals(scriptSpec(e, so), abi)
		refused := func(kind error) bool {
			return slices.ContainsFunc(refusals, func(err error) bool { return errors.Is(err, kind) })
		}
		switch {
		case so.RunAs.Set || (e.Sandbox != string(sandbox.None) && abi >= 6):
		case refused(sandbox.ErrSignalsUnscoped):
			w = append(w, fmt.Sprintf("executor %s: scripts run as the supervisor's user and Landlock ABI %d cannot scope signals (needs 6) and sandbox.required is on: script parts are refused; run approk as root with sandbox.run_as", alias, abi))
		case e.Sandbox == string(sandbox.None) || abi > 0 || !so.Required:
			w = append(w, fmt.Sprintf("executor %s: scripts run as the supervisor's user and nothing scopes signals (profile %s, Landlock ABI %d, needs 6): a script can kill the supervisor and leave processes behind; run approk as root with sandbox.run_as", alias, e.Sandbox, abi))
		}
		if e.Sandbox == string(sandbox.None) {
			if refused(sandbox.ErrNoneUnconfined) {
				w = append(w, noneUnconfinedWarning(alias))
			}
			continue
		}
		switch {
		case refused(sandbox.ErrUnconfined):
			w = append(w, fmt.Sprintf("executor %s: no Landlock in this kernel and no separate script user: nothing would confine scripts, so script parts are refused; run approk as root with sandbox.run_as, or set sandbox.allow_unconfined: true if the container or host around approk is the isolation", alias))
		case refused(sandbox.ErrUnavailable):
			w = append(w, fmt.Sprintf("executor %s: Landlock is not available in this kernel and sandbox.required is on: script parts are refused", alias))
		case abi == 0:
			guard := "nothing protects approk's files from scripts"
			if so.RunAs.Set {
				guard = "only the separate user protects approk's files"
			}
			w = append(w, fmt.Sprintf("executor %s: Landlock is not available in this kernel: profile %s is NOT enforced (%s)", alias, e.Sandbox, guard))
		case refused(sandbox.ErrNetworkUnenforced):
			w = append(w, fmt.Sprintf("executor %s: network deny cannot be enforced (Landlock ABI %d < 4) and sandbox.required is on: script parts are refused", alias, abi))
		case e.Network == string(sandbox.NetDeny) && abi < 4:
			w = append(w, fmt.Sprintf("executor %s: network deny is NOT enforced (Landlock ABI %d < 4)", alias, abi))
		}
		if e.Network == string(sandbox.NetDeny) && abi >= 4 && abi < 10 {
			w = append(w, fmt.Sprintf("executor %s: network deny blocks TCP only (Landlock ABI %d < 10): a script can still send UDP, for example DNS queries", alias, abi))
		}
	}
	for _, p := range append(slices.Clone(so.ReadPaths), so.WritePaths...) {
		if _, err := os.Stat(p); err != nil {
			w = append(w, fmt.Sprintf("sandbox path %s does not exist: Landlock skips it", p))
		}
	}
	spec := sandbox.Spec{ReadPaths: so.ReadPaths}
	for _, p := range protectedPaths(cfg) {
		if abi > 0 {
			if d, in := sandbox.Within(p, spec.ReadDirs()); in {
				w = append(w, fmt.Sprintf("protected path %s lies inside the sandbox read path %s: Landlock does not hide it", p, d))
			}
		}
		if so.RunAs.Set {
			if ok, err := sandbox.Readable(p, so.RunAs.UID, so.RunAs.GID); err == nil && ok {
				w = append(w, fmt.Sprintf("protected path %s is readable by the script user %s: restrict its permissions", p, so.RunAs))
			}
		}
	}
	if len(so.WritePaths) > 0 {
		for _, alias := range sortedAliases(cfg) {
			if e := cfg.Executors[alias]; e.Type == "script" && e.Sandbox != string(sandbox.Workdir) {
				w = append(w, fmt.Sprintf("executor %s: sandbox.write_paths are ignored (profile %s, only workdir grants them)", alias, e.Sandbox))
			}
		}
	}
	return w
}

// dockerWarnings flags docker executors that talk to the raw Docker socket
// (the raw socket grants root on the host) and endpoints that carry the
// Docker API unencrypted: tcp:// without tls and http://. Such endpoints stay
// allowed, because a socket proxy on an internal network is a normal setup.
func dockerWarnings(cfg *config.Config) []string {
	var w []string
	for _, alias := range sortedAliases(cfg) {
		e := cfg.Executors[alias]
		if e.Type != "docker" {
			continue
		}
		if p, ok := strings.CutPrefix(e.Endpoint, "unix://"); ok && filepath.Base(p) == "docker.sock" {
			w = append(w, fmt.Sprintf("executor %s: endpoint %s looks like the raw Docker socket; use a socket proxy that only allows the needed endpoints (docs/docker-executor.md)", alias, e.Endpoint))
		}
		if plaintextDockerEndpoint(e) {
			w = append(w, fmt.Sprintf("executor %s: endpoint %s is unencrypted (no TLS); anyone on the way to the socket proxy can read the Docker API traffic; use https:// or tcp:// with tls, or a unix socket, or keep it on an internal network (docs/docker-executor.md)", alias, e.Endpoint))
		}
	}
	return w
}

// baseURLWarning flags a server.base_url that points at this machine: the
// default http://localhost:8080, localhost, a loopback or an unspecified
// address. approk puts it into every approval, run and document link it hands
// out (also to clients and in callbacks), so those links would only open on
// the approk host itself. It also flags a plain http:// address on another
// machine: HSTS is only sent when base_url starts with https://, and the
// sign-in cookie is only marked Secure then, over TLS, or when a proxy in
// server.trusted_proxies sends X-Forwarded-Proto: https. A TLS-terminating
// proxy in front of approk needs the https:// address here, and without a
// proxy the passwords and tokens cross the network in clear text. These are
// warnings, not errors: a local trial on one machine or a plain-HTTP lab
// network is a normal setup.
func baseURLWarning(cfg *config.Config) string {
	u, err := url.Parse(cfg.Server.BaseURL)
	if err != nil {
		return ""
	}
	if thisMachine(u.Hostname()) {
		return fmt.Sprintf("server.base_url %s points at this machine, so approval and run links (also those handed to clients and sent in callbacks) only open on the approk host; set it to the address that approvers open (docs/deployment.md)", cfg.Server.BaseURL)
	}
	if strings.EqualFold(u.Scheme, "http") {
		return fmt.Sprintf("server.base_url %s is plain http://: the sign-in cookie is not marked Secure (unless a proxy listed in server.trusted_proxies sends X-Forwarded-Proto: https) and no HSTS header is sent, so passwords and session cookies cross the network in clear text without TLS; put TLS in front of approk and set base_url to its https:// address (docs/deployment.md)", cfg.Server.BaseURL)
	}
	return ""
}

// thisMachine reports whether host names the local machine.
func thisMachine(host string) bool {
	h := strings.ToLower(host)
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// plaintextWarnings flags http executors whose base_url and mcp executors whose
// url is unencrypted (http://): requests, parameters and secret headers
// cross the network in clear text. Such targets stay allowed, like
// plaintext docker endpoints, because a service on an internal network is
// a normal setup.
func plaintextWarnings(cfg *config.Config) []string {
	var w []string
	for _, alias := range sortedAliases(cfg) {
		e := cfg.Executors[alias]
		field, u, doc := "base_url", e.BaseURL, "docs/http-executor.md"
		switch e.Type {
		case "http":
		case "mcp":
			field, u, doc = "url", e.URL, "docs/mcp-executor.md"
		default:
			continue
		}
		if !strings.HasPrefix(strings.ToLower(u), "http://") {
			continue
		}
		msg := fmt.Sprintf("executor %s: %s %s is unencrypted (no TLS); anyone on the way can read the requests", alias, field, u)
		if httpHasSecretHeaders(e) {
			msg += " and the secret headers"
		}
		w = append(w, msg+"; use https:// or keep the target on an internal network ("+doc+")")
	}
	return w
}

func httpHasSecretHeaders(e config.Executor) bool {
	for _, h := range e.Headers {
		if h.Secret() {
			return true
		}
	}
	for _, r := range e.Requests {
		for _, h := range r.Headers {
			if h.Secret() {
				return true
			}
		}
	}
	return false
}

// plaintextDockerEndpoint reports whether the endpoint uses tcp:// without
// tls or http://. https:// and tcp:// with tls are encrypted.
func plaintextDockerEndpoint(e config.Executor) bool {
	u, err := url.Parse(e.Endpoint)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "http":
		return true
	case "tcp":
		return !e.TLS.Enabled()
	}
	return false
}

// doctor reports what the sandbox enforces on this host. It exits with 1
// when script parts would be refused.
func (a *app) doctor(args []string) error {
	if err := a.noArgs("doctor", args); err != nil {
		return err
	}
	if err := removedBootstrapPassword(os.LookupEnv); err != nil {
		return err
	}
	cfg, err := a.config()
	if err != nil {
		return err
	}
	so, err := sandboxOptions(cfg)
	if err != nil {
		return err
	}
	out := a.out
	abi := sandbox.ABI()
	if abi == 0 {
		fmt.Fprintln(out, "Landlock: not available (landlock_create_ruleset reports no ABI: not compiled in or not enabled at boot)")
	} else {
		fmt.Fprintf(out, "Landlock: ABI %d\n", abi)
	}
	for _, f := range sandbox.Features(abi) {
		mark := "no "
		if f.Enforced {
			mark = "yes"
		}
		fmt.Fprintf(out, "  %s  %s (ABI %d)\n", mark, f.Name, f.MinABI)
	}
	fmt.Fprintf(out, "Process: uid %d, gid %d\n", os.Geteuid(), os.Getegid())
	fmt.Fprintf(out, "sandbox.run_as: %s -> scripts run as %s\n", cfg.Sandbox.RunAs, so.RunAs)
	fmt.Fprintf(out, "sandbox.required: %v\n", so.Required)
	fmt.Fprintf(out, "sandbox.allow_unconfined: %v\n", so.AllowUnconfined)
	fmt.Fprintf(out, "sandbox.limits: %s\n", so.Limits)
	failed := false
	for _, alias := range sortedAliases(cfg) {
		ec := cfg.Executors[alias]
		if ec.Type != "script" {
			fmt.Fprintf(out, "Executor %s (%s): not confined by approk\n", alias, ec.Type)
			continue
		}
		fmt.Fprintf(out, "Executor %s (script): profile %s, network %s\n", alias, ec.Sandbox, ec.Network)
		got, err := probe(cfg, alias, ec, so)
		if err != nil {
			failed = true
			fmt.Fprintf(out, "  probe failed: %v\n", err)
			continue
		}
		fmt.Fprintf(out, "  enforced: %s\n", got)
	}
	w := append(sandboxWarnings(cfg, so, abi), dockerWarnings(cfg)...)
	w = append(w, plaintextWarnings(cfg)...)
	if bw := baseURLWarning(cfg); bw != "" {
		w = append(w, bw)
	}
	w = append(w, removedEnvWarnings(os.Getenv)...)
	mw, merr := metricsSettingsWarnings(cfg, so)
	w = append(w, mw...)
	if merr != nil {
		w = append(w, "metrics: "+merr.Error()+" (approk serve would not start)")
	}
	pw, pp := provision.Check(provisionOptions(cfg, so, os.Getenv))
	w = append(w, pw...)
	for _, err := range pp {
		w = append(w, "provisioning would stop the server from starting: "+err.Error())
	}
	if len(w) == 0 {
		fmt.Fprintln(out, "No warnings.")
	}
	for _, s := range w {
		fmt.Fprintln(out, "WARNING:", s)
	}
	if failed {
		return errors.New("script parts would not run")
	}
	return nil
}

// probe runs "true" through the executor in a scratch work directory and
// returns what the helper reported.
func probe(cfg *config.Config, alias string, ec config.Executor, so executor.SandboxOptions) (string, error) {
	ex, err := executor.New(alias, ec, executor.Options{DataDir: cfg.Paths.Data, KillGrace: time.Second, Sandbox: so, Version: version})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := ex.Prepare(ctx, "doctor-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err != nil {
		return "", err
	}
	defer s.Close(ctx, true)
	res, err := s.Exec(ctx, executor.ExecRequest{Mode: executor.ModeRun, Part: "probe", Language: "sh", Code: "true", Timeout: 20 * time.Second}, io.Discard)
	if err != nil {
		return res.Sandbox, err
	}
	if !res.OK() {
		return res.Sandbox, fmt.Errorf("probe script exited with %d", res.ExitCode)
	}
	return res.Sandbox, nil
}
