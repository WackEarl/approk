// Package config loads the server configuration file.
package config

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/WackEarl/approk/internal/action"
	"github.com/WackEarl/approk/internal/sandbox"
	"github.com/WackEarl/approk/internal/ticket"
	"github.com/WackEarl/approk/internal/yamlerr"
	"gopkg.in/yaml.v3"
)

// Duration aliases action.Duration for YAML.
type Duration = action.Duration

// Config is the server configuration.
type Config struct {
	Server struct {
		Listen  string `yaml:"listen"`
		BaseURL string `yaml:"base_url"`
		MCPPath string `yaml:"mcp_path"`
		// TrustedProxies lists the reverse proxies (IP addresses or CIDR
		// ranges) whose X-Forwarded-For header names the client address.
		// Empty: the client address is the TCP peer.
		TrustedProxies []string `yaml:"trusted_proxies"`
	} `yaml:"server"`
	Paths struct {
		Data    string `yaml:"data"`
		Actions string `yaml:"actions"`
		Archive string `yaml:"archive"`
	} `yaml:"paths"`
	Actions struct {
		// InstallExamples puts the example actions into an actions directory
		// that has no action file at start. It is on unless it is set to
		// false; a pointer tells an unset value from an explicit false.
		InstallExamples *bool `yaml:"install_examples"`
	} `yaml:"actions"`
	Limits struct {
		Parts struct {
			MaxCount       int `yaml:"max_count"`
			SoftLimitChars int `yaml:"soft_limit_chars"`
			HardLimitChars int `yaml:"hard_limit_chars"`
		} `yaml:"parts"`
		MaxFileBytes        int      `yaml:"max_file_bytes"`
		MaxValueBytes       int      `yaml:"max_value_bytes"`
		MaxLogBytes         int      `yaml:"max_log_bytes"`
		PartTimeoutDefault  Duration `yaml:"part_timeout_default"`
		PartTimeoutMax      Duration `yaml:"part_timeout_max"`
		RunTimeoutMax       Duration `yaml:"run_timeout_max"`
		MaxParallelRuns     int      `yaml:"max_parallel_runs"`
		MaxPendingPerClient int      `yaml:"max_pending_per_client"`
		KillGrace           Duration `yaml:"kill_grace"`
		// RestartWait is how long a run that restarts approk itself
		// (restarts_approk) may take from the stop of approk until the test
		// of the restarting part passed. After that the run is interrupted.
		RestartWait Duration `yaml:"restart_wait"`
		// QueuedMaxAge is how long a run may stay queued (waiting for a
		// slot, or for the start after a restart of approk) before it ends
		// as queued_timeout. The age counts from the decision.
		QueuedMaxAge Duration `yaml:"queued_max_age"`
		// DiffMaxLines and DiffMaxBytes bound the diff in the hint about
		// similar earlier approvals (templates.hints). A diff above either
		// limit is left out altogether, in favour of a short summary: a
		// diff cut off would look complete. 0 is the default (200 lines,
		// 16384 bytes). The approval is bound to the full code either way.
		DiffMaxLines int `yaml:"diff_max_lines"`
		DiffMaxBytes int `yaml:"diff_max_bytes"`
	} `yaml:"limits"`
	Approvals struct {
		TTL Duration `yaml:"ttl"`
		// MinApprovals is how many different users must approve a request
		// (a run or a storage review) before it counts as approved (the
		// four-eyes principle). Only this setting decides: no request and no
		// client can change it. 1 is the default; the requester's own vote
		// does not count when it is above 1.
		MinApprovals int `yaml:"min_approvals"`
	} `yaml:"approvals"`
	// Decisions are the questions with a few options that a client with the
	// ask_decision right puts to a person (docs/api.md, Decisions).
	Decisions struct {
		// DefaultTTL is how long a decision stays open when the client sends
		// no ttl; MaxTTL is the longest ttl a client can ask for.
		DefaultTTL Duration `yaml:"default_ttl"`
		MaxTTL     Duration `yaml:"max_ttl"`
		// MaxOpenPerClient is how many open decisions one client can have.
		MaxOpenPerClient int `yaml:"max_open_per_client"`
		// MaxPerClientPerHour is how many decisions one client can ask in an
		// hour. A withdrawn decision frees its place among the open ones, so
		// without it asking and withdrawing had no end.
		MaxPerClientPerHour int `yaml:"max_per_client_per_hour"`
		// UndoWindow is how long a person can take back an answer; until then
		// nobody is told about it. A pointer tells an unset value (see
		// Config.UndoWindow) from 0, which sends every answer at once.
		UndoWindow *Duration `yaml:"undo_window"`
	} `yaml:"decisions"`
	// Tickets is the tracker that the tickets of runs and decisions are in.
	Tickets struct {
		// BaseURL is what a ticket ID is appended to for its link; after Parse
		// it ends with a slash. Empty: an ID is shown without a link.
		BaseURL string `yaml:"base_url"`
	} `yaml:"tickets"`
	// Review asks API clients (bots) for a second opinion about a run before
	// a person decides. The opinion is a hint; it never approves or blocks.
	Review struct {
		// RequiredFor lists what gets a review request when it is created:
		// "adhoc", "fixed" or "revert" (the kind of the run), or an action id
		// pattern ("deploy-*", "group:maintenance").
		RequiredFor []string `yaml:"required_for"`
		// Reviewers are the names of the clients that are asked. Each needs
		// the client right "review".
		Reviewers []string `yaml:"reviewers"`
		// HoldUntilAnswered keeps a request that asked for reviews (the
		// policy above) away from the approvers, in the inbox and as a
		// notification, until every asked review is answered or HoldTimeout
		// has passed. On by default; a pointer tells an unset value from an
		// explicit false, which shows the request at once as before. It
		// does nothing without RequiredFor and Reviewers.
		HoldUntilAnswered *bool `yaml:"hold_until_answered"`
		// HoldTimeout is the longest time a request is held (default 10m,
		// between MinHoldTimeout and MaxHoldTimeout). The deadline of the
		// approval does not move: the hold counts against it, so a request
		// with a short deadline is held for less or, at one minute, not at
		// all (engine.holdFor).
		HoldTimeout Duration `yaml:"hold_timeout"`
	} `yaml:"review"`
	// Templates controls the hints about ad-hoc scripts that a person
	// approved several times. They are shown to the approver; they never
	// approve, skip or weaken an approval.
	Templates struct {
		// Hints turns the hints off when it is set to false. It is on by
		// default; a pointer tells an unset value from an explicit false.
		Hints *bool `yaml:"hints"`
		// MinSimilar is how many earlier approvals of a similar script of the
		// same client make approk suggest a template (default 3).
		MinSimilar int `yaml:"min_similar"`
		// MaxDistance is the largest difference between two scripts, in bits
		// of their 64-bit SimHash, that still counts as similar (default 8).
		MaxDistance int `yaml:"max_distance"`
	} `yaml:"templates"`
	Locks struct {
		WaitTimeout Duration `yaml:"wait_timeout"`
	} `yaml:"locks"`
	Retention struct {
		Archive Duration `yaml:"archive"`
		Audit   Duration `yaml:"audit"`
		Workdir Duration `yaml:"workdir"`
	} `yaml:"retention"`
	UI struct {
		WarnPaths    []string `yaml:"warn_paths"`
		SafePatterns []string `yaml:"safe_patterns"`
		// UpdateCheck lets the status page ask GitHub, now and then, for the
		// latest release. It is on unless it is set to false; a pointer tells
		// an unset value from an explicit false.
		UpdateCheck *UpdateFlag `yaml:"update_check"`
	} `yaml:"ui"`
	Lint struct {
		Shellcheck *bool `yaml:"shellcheck"`
	} `yaml:"lint"`
	Auth struct {
		SessionTTL Duration `yaml:"session_ttl"`
	} `yaml:"auth"`
	Callbacks struct {
		Timeout  Duration `yaml:"timeout"`
		Attempts int      `yaml:"attempts"`
		Backoff  Duration `yaml:"backoff"` // first retry delay, doubled each time
		// AllowLoopback permits callback targets on loopback addresses
		// (off by default, useful for tests and single-host setups).
		AllowLoopback bool `yaml:"allow_loopback"`
		// Clients holds per-client delivery settings, keyed by client name.
		Clients map[string]CallbackClient `yaml:"clients"`
	} `yaml:"callbacks"`
	// Push configures Web Push notifications to the PWA (docs/push.md).
	Push struct {
		// Disabled turns Web Push off. The Notifications section of the
		// account page then says so.
		Disabled bool `yaml:"disabled"`
		// Subject is the contact the push services get with every message
		// (RFC 8292), "mailto:ops@example.org" or an https:// URL. It
		// defaults to server.base_url when that is https://; without
		// either, push stays off.
		Subject string `yaml:"subject"`
		// VAPIDKeyFile is a PEM file with the P-256 private key. Default:
		// vapid.pem in the data directory, created on first start (0600).
		VAPIDKeyFile string   `yaml:"vapid_key_file"`
		Timeout      Duration `yaml:"timeout"`  // per delivery attempt
		Attempts     int      `yaml:"attempts"` // attempts per notification and device
		Backoff      Duration `yaml:"backoff"`  // first retry delay, quadrupled each time
	} `yaml:"push"`
	Documents struct {
		// MaxBytes limits the text of a document (default 1 MiB).
		MaxBytes int `yaml:"max_bytes"`
		// MaxImageBytes limits each image (default 2 MiB, 64 KiB to 16 MiB)
		// and MaxImages the images of one document (default 6, 1 to 20).
		MaxImageBytes int `yaml:"max_image_bytes"`
		MaxImages     int `yaml:"max_images"`
		// ImportDir is a directory approk only reads from (mount it
		// read-only). A client may name images below <import_dir>/<client>/
		// by path. Empty: path attachments are off.
		ImportDir string   `yaml:"import_dir"`
		Retention Duration `yaml:"retention"`
	} `yaml:"documents"`
	Sandbox   Sandbox             `yaml:"sandbox"`
	Executors map[string]Executor `yaml:"executors"`
	// Provision creates users and API clients at start from files.
	Provision Provision `yaml:"provision"`

	// SafeRegexps is compiled from UI.SafePatterns.
	SafeRegexps []*regexp.Regexp `yaml:"-"`
	// TrustedProxyNets is parsed from Server.TrustedProxies.
	TrustedProxyNets []netip.Prefix `yaml:"-"`
}

// Sandbox configures how the script executor confines scripts.
type Sandbox struct {
	// Required refuses script parts whose Landlock profile the kernel
	// cannot enforce. Off by default: many kernels ship without Landlock,
	// and the separate user (RunAs) still protects approk's own files.
	Required bool `yaml:"required"`
	// AllowUnconfined lets scripts run when nothing confines them: no
	// Landlock in the kernel and no separate script user. Off by default:
	// that combination is refused (fail closed). Set it only when the host
	// or container around approk is the isolation (for example a container
	// that is thrown away, or a host that holds nothing a script could use).
	AllowUnconfined bool `yaml:"allow_unconfined"`
	// RunAs is "auto" (default), "none" or "UID:GID" (see sandbox.ParseRunAs).
	RunAs string `yaml:"run_as"`
	// ReadPaths and WritePaths extend the Landlock rules.
	// Files or directories; missing paths are skipped (approk doctor warns).
	ReadPaths  []string `yaml:"read_paths"`
	WritePaths []string `yaml:"write_paths"`
	// Limits are resource limits for every script.
	Limits SandboxLimits `yaml:"limits"`
}

// SandboxLimits are setrlimit values for scripts. 0 (or unset) means the
// default, -1 means no limit (see sandbox.ResolveLimits).
type SandboxLimits struct {
	// Processes (RLIMIT_NPROC) counts all processes of the script user.
	// Default 512 with a separate script user, otherwise no limit.
	Processes int `yaml:"processes"`
	// OpenFiles (RLIMIT_NOFILE), default 1024.
	OpenFiles int `yaml:"open_files"`
	// FileSizeMB (RLIMIT_FSIZE) caps each written file, default no limit.
	FileSizeMB int `yaml:"file_size_mb"`
}

// Executor configures one executor alias. Fields are type specific.
type Executor struct {
	Type       string `yaml:"type"`
	AllowAdhoc bool   `yaml:"allow_adhoc"`
	// script
	WorkDir string `yaml:"work_dir"`
	Sandbox string `yaml:"sandbox"` // none, workdir (default), readonly
	Network string `yaml:"network"` // allow (default), deny
	// ssh
	Host           string   `yaml:"host"`
	Port           int      `yaml:"port"`
	User           string   `yaml:"user"`
	KeyFile        string   `yaml:"key_file"`
	KnownHosts     string   `yaml:"known_hosts"`
	Wrapper        string   `yaml:"wrapper"`
	ConnectTimeout Duration `yaml:"connect_timeout"` // ssh, docker, http and mcp
	// TLS applies to docker, http and mcp.
	TLS DockerTLS `yaml:"tls"`
	// docker
	Endpoint    string   `yaml:"endpoint"`     // socket proxy: tcp://, http://, https:// or unix://
	APIVersion  string   `yaml:"api_version"`  // e.g. "1.47"; empty negotiates with the daemon
	StopTimeout Duration `yaml:"stop_timeout"` // grace period for stop and restart
	// Containers maps each container name to the operations allowed on it
	// (start, stop, restart, status).
	Containers map[string][]string `yaml:"containers"`
	// Commands are the only commands an action can exec, by name.
	Commands map[string]DockerCommand `yaml:"commands"`
	// http
	// BaseURL is the origin (and optional path prefix) of every request.
	BaseURL string `yaml:"base_url"`
	// Headers are sent with every request of the alias (http and mcp).
	Headers map[string]HTTPHeader `yaml:"headers"`
	// Requests are the only requests an action can send, by name.
	Requests map[string]HTTPRequest `yaml:"requests"`
	// FollowRedirects follows redirects to the origin of BaseURL and to
	// RedirectHosts; any other redirect is refused. Off by default: a
	// redirect is then the response.
	FollowRedirects bool     `yaml:"follow_redirects"`
	RedirectHosts   []string `yaml:"redirect_hosts"`
	// MaxResponseBytes caps how much of a response body is read (http and
	// mcp).
	MaxResponseBytes int `yaml:"max_response_bytes"`
	// mcp
	// URL is the Streamable HTTP endpoint of the MCP server.
	URL string `yaml:"url"`
	// Calls are the only tool calls an action can make, by name.
	Calls map[string]MCPCall `yaml:"calls"`
	// Probes are the read-only checks that actions can show as live status
	// (docker, http and mcp executors).
	Probes map[string]Probe `yaml:"probes"`
}

// Limits of a status probe.
const (
	DefaultProbeTimeout = 5 * time.Second
	MaxProbeTimeout     = 30 * time.Second
	DefaultProbeCache   = 15 * time.Second
	MinProbeCache       = 5 * time.Second
	MaxProbeCache       = time.Hour
)

// Probe is a read-only check of a target that fixed actions show as live
// status. Code is code of the executor's language, limited to checks:
// docker "status", "running" and "healthy", and http requests with
// read_only. A probe needs no approval and never changes anything.
type Probe struct {
	// Title is the label shown next to an action (default: the name).
	Title string `yaml:"title"`
	Code  string `yaml:"code"`
	// Timeout bounds one run of the probe (default 5s, at most 30s).
	Timeout Duration `yaml:"timeout"`
	// Cache is how long a result is reused before the target is probed
	// again (default 15s, 2s to 1h).
	Cache Duration `yaml:"cache"`
}

// MaxCallbackLogLines is the most lines of the log that a callback can carry.
const MaxCallbackLogLines = 200

// MaxMinApprovals is the highest value of approvals.min_approvals.
const MaxMinApprovals = 10

// CallbackClient configures how approk delivers the callbacks of one API
// client. Besides the signature, approk can send a fixed
// "Authorization: Bearer <token>" header. The token is never part of the
// configuration file or the database: at most one of BearerTokenEnv (the name
// of an environment variable) and BearerTokenFile (a file whose content is
// the token) names where approk reads it. LogLines adds the last lines of the
// run log to the payload.
type CallbackClient struct {
	BearerTokenEnv  string `yaml:"bearer_token_env"`
	BearerTokenFile string `yaml:"bearer_token_file"`
	// LogLines is how many of the last log lines a run callback carries
	// (0 = none, at most MaxCallbackLogLines).
	LogLines int `yaml:"log_lines"`
	// Events limits which events the client gets a callback for, for example
	// [run_finished, denied, expired]. Empty means every callback event.
	Events []string `yaml:"events"`
}

// CallbackEvents are the events a callback can carry. They are the events of
// the engine except action_submission_requested, which is only for local
// listeners; a test keeps the two lists in step.
var CallbackEvents = []string{
	"approval_requested", "approved", "denied", "expired", "run_finished",
	"action_submission_approved", "action_submission_denied", "action_submission_expired",
	"review_requested", "decision_answered", "decision_expired",
}

// HTTPHeader is a header value of the http executor: either a plain Value
// (shown in the approval view) or a secret read from approk's environment
// (Env) or from a file (File), optionally after a Prefix such as "Bearer ".
// A plain string in YAML is a Value.
type HTTPHeader struct {
	Value  string `yaml:"value" json:"value,omitempty"`
	Env    string `yaml:"env" json:"env,omitempty"`
	File   string `yaml:"file" json:"file,omitempty"`
	Prefix string `yaml:"prefix" json:"prefix,omitempty"`
}

// Secret reports whether the header value comes from env or a file.
func (h HTTPHeader) Secret() bool { return h.Env != "" || h.File != "" }

// UnmarshalYAML accepts a plain string as a Value.
func (h *HTTPHeader) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		h.Value = n.Value
		return nil
	}
	type plain HTTPHeader
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*h = HTTPHeader(p)
	return nil
}

// HTTPRequest is a request an action may send through the http executor.
// Path, query values, form values and string values of the JSON body may
// contain ${name} placeholders for action parameters.
type HTTPRequest struct {
	Method  string                `yaml:"method" json:"method"`
	Path    string                `yaml:"path" json:"path"`
	Query   map[string]string     `yaml:"query" json:"query,omitempty"`
	Headers map[string]HTTPHeader `yaml:"headers" json:"headers,omitempty"`
	JSON    any                   `yaml:"json" json:"json,omitempty"`
	Form    map[string]string     `yaml:"form" json:"form,omitempty"`
	// ReadOnly marks a GET or HEAD request that changes nothing; only
	// such requests are sent in a dry run.
	ReadOnly bool       `yaml:"read_only" json:"read_only,omitempty"`
	Expect   HTTPExpect `yaml:"expect" json:"expect"`
}

// HTTPExpect is what a response must look like for the call to succeed.
type HTTPExpect struct {
	// Status lists accepted status codes; empty means any 2xx.
	Status []int           `yaml:"status" json:"status,omitempty"`
	JSON   []HTTPJSONCheck `yaml:"json" json:"json,omitempty"`
}

// HTTPJSONCheck checks one value of a JSON response: it must exist, or
// equal a value.
type HTTPJSONCheck struct {
	Path   string `yaml:"path" json:"path"`
	Equals any    `yaml:"equals" json:"equals,omitempty"`
	Exists bool   `yaml:"exists" json:"exists,omitempty"`
}

// MCPCall is a tool call of the mcp executor: a fixed tool on the server of
// the alias with fixed arguments, in which ${name} placeholders in string
// values take action parameters as data.
type MCPCall struct {
	Tool      string `yaml:"tool" json:"tool"`
	Arguments any    `yaml:"arguments" json:"arguments,omitempty"`
	// ReadOnly marks a call that changes nothing; only such calls are made
	// in a dry run and by status probes.
	ReadOnly bool      `yaml:"read_only" json:"read_only,omitempty"`
	Expect   MCPExpect `yaml:"expect" json:"expect"`
}

// MCPExpect is what a tool result must look like for the call to succeed.
// A result that the tool marks as an error never succeeds.
type MCPExpect struct {
	// JSON checks values of the structured result, or of the text result
	// parsed as JSON when the tool returns no structured content.
	JSON []HTTPJSONCheck `yaml:"json" json:"json,omitempty"`
	// TextContains must occur in the text content of the result.
	TextContains string `yaml:"text_contains" json:"text_contains,omitempty"`
}

// DockerTLS configures TLS to the Docker API endpoint. The files stay on
// approk's side; their content is never logged or shown.
type DockerTLS struct {
	CAFile   string `yaml:"ca_file"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// Enabled reports whether any TLS setting is present.
func (t DockerTLS) Enabled() bool { return t.CAFile != "" || t.CertFile != "" || t.KeyFile != "" }

// DockerCommand is a command an action may exec in a running container.
type DockerCommand struct {
	Container string   `yaml:"container"`
	Command   []string `yaml:"command"` // argv, no shell unless the command names one
	User      string   `yaml:"user"`
	WorkDir   string   `yaml:"work_dir"`
}

// DefaultSafePatterns are the expressions of ui.safe_patterns when the file
// has none: hints for code that looks like it changes something. They are
// defined in the action package together with the plain words for them, so
// that a pattern without a name cannot exist.
var DefaultSafePatterns = action.DefaultPatternExprs()

// Load reads and checks a configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse parses configuration YAML and applies defaults.
func Parse(data []byte) (*Config, error) {
	var c Config
	if err := yamlerr.Decode(data, &c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("config: %w", err)
	}
	c.defaults()
	if err := c.absPaths(); err != nil {
		return nil, err
	}
	return &c, c.check()
}

// absPaths resolves every local path against the working directory, so a
// relative path in the file means the same thing for every component.
// Executor wrapper paths are paths on the target host and stay as written.
func (c *Config) absPaths() error {
	var err error
	abs := func(p *string) {
		if *p == "" || err != nil {
			return
		}
		*p, err = filepath.Abs(*p)
	}
	abs(&c.Paths.Data)
	abs(&c.Paths.Actions)
	abs(&c.Paths.Archive)
	abs(&c.Push.VAPIDKeyFile)
	abs(&c.Documents.ImportDir)
	for name, u := range c.Provision.Users {
		u.SecretFile = strings.TrimSpace(u.SecretFile) // a blank value is "missing", not a path
		abs(&u.SecretFile)
		c.Provision.Users[name] = u
	}
	for name, cl := range c.Provision.Clients {
		cl.TokenFile = strings.TrimSpace(cl.TokenFile)
		abs(&cl.TokenFile)
		c.Provision.Clients[name] = cl
	}
	for name, cc := range c.Callbacks.Clients {
		abs(&cc.BearerTokenFile)
		c.Callbacks.Clients[name] = cc
	}
	for name, e := range c.Executors {
		abs(&e.WorkDir)
		abs(&e.KeyFile)
		abs(&e.KnownHosts)
		abs(&e.TLS.CAFile)
		abs(&e.TLS.CertFile)
		abs(&e.TLS.KeyFile)
		if e.Headers != nil {
			hs := make(map[string]HTTPHeader, len(e.Headers))
			for k, h := range e.Headers {
				abs(&h.File)
				hs[k] = h
			}
			e.Headers = hs
		}
		if e.Requests != nil {
			rs := make(map[string]HTTPRequest, len(e.Requests))
			for k, r := range e.Requests {
				if r.Headers != nil {
					hs := make(map[string]HTTPHeader, len(r.Headers))
					for hk, h := range r.Headers {
						abs(&h.File)
						hs[hk] = h
					}
					r.Headers = hs
				}
				rs[k] = r
			}
			e.Requests = rs
		}
		c.Executors[name] = e
	}
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

func dflt[T comparable](v *T, d T) {
	var zero T
	if *v == zero {
		*v = d
	}
}

func (c *Config) defaults() {
	dflt(&c.Server.Listen, ":8080")
	dflt(&c.Server.BaseURL, "http://localhost:8080")
	c.Server.BaseURL = strings.TrimRight(c.Server.BaseURL, "/")
	dflt(&c.Paths.Data, "/data")
	dflt(&c.Paths.Actions, "/actions")
	dflt(&c.Paths.Archive, "/archive")
	l := &c.Limits
	dflt(&l.Parts.MaxCount, 5)
	dflt(&l.Parts.SoftLimitChars, 6000)
	dflt(&l.Parts.HardLimitChars, 10000)
	dflt(&l.MaxFileBytes, 1<<20)
	dflt(&l.MaxValueBytes, 64<<10)
	dflt(&l.MaxLogBytes, 1<<20)
	dflt(&l.PartTimeoutDefault, Duration(5*time.Minute))
	dflt(&l.PartTimeoutMax, Duration(time.Hour))
	dflt(&l.RunTimeoutMax, Duration(3*time.Hour))
	dflt(&l.MaxParallelRuns, 4)
	dflt(&l.MaxPendingPerClient, 20)
	dflt(&l.KillGrace, Duration(10*time.Second))
	dflt(&l.RestartWait, Duration(5*time.Minute))
	dflt(&l.QueuedMaxAge, Duration(3*time.Hour))
	dflt(&l.DiffMaxLines, 200)
	dflt(&l.DiffMaxBytes, 16384)
	dflt(&c.Approvals.TTL, Duration(24*time.Hour))
	dflt(&c.Approvals.MinApprovals, 1)
	dflt(&c.Decisions.DefaultTTL, Duration(24*time.Hour))
	dflt(&c.Decisions.MaxTTL, Duration(168*time.Hour))
	dflt(&c.Decisions.MaxOpenPerClient, 10)
	dflt(&c.Decisions.MaxPerClientPerHour, 60)
	dflt(&c.Review.HoldTimeout, Duration(10*time.Minute))
	dflt(&c.Templates.MinSimilar, 3)
	dflt(&c.Templates.MaxDistance, 8)
	dflt(&c.Locks.WaitTimeout, Duration(10*time.Minute))
	dflt(&c.Retention.Archive, Duration(180*24*time.Hour))
	dflt(&c.Retention.Audit, Duration(365*24*time.Hour))
	dflt(&c.Retention.Workdir, Duration(7*24*time.Hour))
	dflt(&c.Auth.SessionTTL, Duration(12*time.Hour))
	dflt(&c.Server.MCPPath, "/mcp")
	dflt(&c.Callbacks.Timeout, Duration(10*time.Second))
	dflt(&c.Callbacks.Attempts, 5)
	dflt(&c.Callbacks.Backoff, Duration(5*time.Second))
	dflt(&c.Push.Timeout, Duration(10*time.Second))
	dflt(&c.Push.Attempts, 4)
	dflt(&c.Push.Backoff, Duration(2*time.Second))
	dflt(&c.Documents.MaxBytes, 1<<20)
	dflt(&c.Documents.MaxImageBytes, 2<<20)
	dflt(&c.Documents.MaxImages, 6)
	dflt(&c.Documents.Retention, Duration(180*24*time.Hour))
	if c.UI.SafePatterns == nil {
		c.UI.SafePatterns = DefaultSafePatterns
	}
	dflt(&c.Sandbox.RunAs, "auto")
	if c.Executors == nil {
		c.Executors = map[string]Executor{}
	}
	for name, e := range c.Executors {
		if e.Type == "script" {
			dflt(&e.Sandbox, string(sandbox.Workdir))
			dflt(&e.Network, string(sandbox.NetAllow))
			c.Executors[name] = e
		}
	}
}

var aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// parsePrefix parses a CIDR range or a single address (as a /32 or /128).
func parsePrefix(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		return p.Masked(), err
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	a = a.Unmap()
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func (c *Config) check() error {
	var problems []string
	for _, p := range c.UI.SafePatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			problems = append(problems, fmt.Sprintf("ui.safe_patterns: invalid regexp %q", p))
			continue
		}
		c.SafeRegexps = append(c.SafeRegexps, re)
	}
	for _, p := range c.Server.TrustedProxies {
		n, err := parsePrefix(p)
		if err != nil {
			problems = append(problems, fmt.Sprintf("server.trusted_proxies: %q is not an IP address or CIDR range", p))
			continue
		}
		c.TrustedProxyNets = append(c.TrustedProxyNets, n)
	}
	if c.Limits.Parts.MaxCount < 1 || c.Limits.Parts.MaxCount > 100 {
		problems = append(problems, "limits.parts.max_count must be between 1 and 100")
	}
	if w := c.Limits.RestartWait.D(); w < time.Second || w > 24*time.Hour {
		problems = append(problems, "limits.restart_wait must be between 1s and 24h")
	}
	if w := c.Limits.QueuedMaxAge.D(); w < time.Minute || w > 720*time.Hour {
		problems = append(problems, "limits.queued_max_age must be between 1m and 720h")
	}
	if n := c.Limits.DiffMaxLines; n < 10 || n > 5000 {
		problems = append(problems, "limits.diff_max_lines must be between 10 and 5000")
	}
	if n := c.Limits.DiffMaxBytes; n < 1024 || n > 1048576 {
		problems = append(problems, "limits.diff_max_bytes must be between 1024 and 1048576")
	}
	if c.Limits.Parts.SoftLimitChars > c.Limits.Parts.HardLimitChars {
		problems = append(problems, "limits.parts.soft_limit_chars must not exceed hard_limit_chars")
	}
	if c.Limits.PartTimeoutDefault > c.Limits.PartTimeoutMax {
		problems = append(problems, "limits.part_timeout_default must not exceed part_timeout_max")
	}
	problems = append(problems, c.checkLimits()...)
	for name, e := range c.Executors {
		if !aliasRE.MatchString(name) {
			problems = append(problems, fmt.Sprintf("executors: invalid alias %q", name))
		}
		if e.Type == "" {
			problems = append(problems, fmt.Sprintf("executors.%s: type is required", name))
		}
		if e.Type != "docker" && e.Type != "http" && e.Type != "mcp" && e.Probes != nil {
			problems = append(problems, fmt.Sprintf("executors.%s: probes only apply to the docker, http and mcp executors", name))
		}
		for pn, pr := range e.Probes {
			problems = append(problems, checkProbe(name, pn, pr)...)
		}
		if e.Type != "script" && (e.Sandbox != "" || e.Network != "") {
			problems = append(problems, fmt.Sprintf("executors.%s: sandbox and network only apply to the script executor", name))
		}
		if e.Type != "docker" && (e.Endpoint != "" || e.APIVersion != "" || e.StopTimeout != 0 || e.Containers != nil || e.Commands != nil) {
			problems = append(problems, fmt.Sprintf("executors.%s: endpoint, api_version, stop_timeout, containers and commands only apply to the docker executor", name))
		}
		if e.Type != "http" && (e.BaseURL != "" || e.Requests != nil || e.FollowRedirects || e.RedirectHosts != nil) {
			problems = append(problems, fmt.Sprintf("executors.%s: base_url, requests, follow_redirects and redirect_hosts only apply to the http executor", name))
		}
		if e.Type != "http" && e.Type != "mcp" && (e.Headers != nil || e.MaxResponseBytes != 0) {
			problems = append(problems, fmt.Sprintf("executors.%s: headers and max_response_bytes only apply to the http and mcp executors", name))
		}
		if e.Type != "mcp" && (e.URL != "" || e.Calls != nil) {
			problems = append(problems, fmt.Sprintf("executors.%s: url and calls only apply to the mcp executor", name))
		}
		if e.Type != "docker" && e.Type != "http" && e.Type != "mcp" && e.TLS.Enabled() {
			problems = append(problems, fmt.Sprintf("executors.%s: tls only applies to the docker, http and mcp executors", name))
		}
		if e.Type == "script" && !sandbox.Profile(e.Sandbox).Valid() {
			problems = append(problems, fmt.Sprintf("executors.%s: sandbox must be none, workdir or readonly", name))
		}
		if e.Type == "script" && !sandbox.Network(e.Network).Valid() {
			problems = append(problems, fmt.Sprintf("executors.%s: network must be allow or deny", name))
		}
		if e.Type == "script" && e.Sandbox == string(sandbox.None) && e.Network == string(sandbox.NetDeny) {
			problems = append(problems, fmt.Sprintf("executors.%s: network deny needs sandbox workdir or readonly (Landlock enforces it, sandbox none turns Landlock off)", name))
		}
	}
	if l := c.Sandbox.Limits; l.Processes < -1 || l.OpenFiles < -1 || l.FileSizeMB < -1 {
		problems = append(problems, "sandbox.limits: values must be -1 (no limit), 0 (default) or positive")
	}
	if _, err := sandbox.ParseRunAs(c.Sandbox.RunAs, 0); err != nil {
		problems = append(problems, err.Error())
	}
	for _, p := range append(slices.Clone(c.Sandbox.ReadPaths), c.Sandbox.WritePaths...) {
		if !filepath.IsAbs(p) {
			problems = append(problems, fmt.Sprintf("sandbox: path %q must be absolute", p))
		}
	}
	if !strings.HasPrefix(c.Server.BaseURL, "http://") && !strings.HasPrefix(c.Server.BaseURL, "https://") {
		problems = append(problems, "server.base_url must start with http:// or https://")
	}
	if !strings.HasPrefix(c.Server.MCPPath, "/") || strings.HasPrefix(c.Server.MCPPath, "/api/") || c.Server.MCPPath == "/" {
		problems = append(problems, "server.mcp_path must be an absolute path outside /api/")
	}
	if c.Callbacks.Attempts < 1 || c.Callbacks.Attempts > 20 {
		problems = append(problems, "callbacks.attempts must be between 1 and 20")
	}
	for _, name := range slices.Sorted(maps.Keys(c.Callbacks.Clients)) {
		problems = append(problems, checkCallbackClient(name, c.Callbacks.Clients[name])...)
	}
	problems = append(problems, c.checkReview()...)
	if c.Approvals.MinApprovals < 1 || c.Approvals.MinApprovals > MaxMinApprovals {
		problems = append(problems, fmt.Sprintf("approvals.min_approvals must be between 1 and %d", MaxMinApprovals))
	}
	problems = append(problems, c.checkDecisions()...)
	if base, err := ticket.Base(c.Tickets.BaseURL); err != nil {
		problems = append(problems, "tickets.base_url "+err.Error())
	} else {
		c.Tickets.BaseURL = base
	}
	problems = append(problems, c.checkDocuments()...)
	if c.Templates.MinSimilar < 1 || c.Templates.MinSimilar > 1000 {
		problems = append(problems, "templates.min_similar must be between 1 and 1000")
	}
	if c.Templates.MaxDistance < 1 || c.Templates.MaxDistance > 32 {
		problems = append(problems, "templates.max_distance must be between 1 and 32 (bits of a 64-bit hash)")
	}
	problems = append(problems, c.checkProvision()...)
	if c.Push.Attempts < 1 || c.Push.Attempts > 10 {
		problems = append(problems, "push.attempts must be between 1 and 10")
	}
	if sub := c.Push.Subject; sub != "" && !strings.HasPrefix(sub, "mailto:") && !strings.HasPrefix(sub, "https://") {
		problems = append(problems, "push.subject must start with mailto: or https://")
	}
	if len(problems) > 0 {
		return fmt.Errorf("config: %s", strings.Join(problems, "; "))
	}
	return nil
}

var (
	clientNameRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`) // as admin.CreateClient
	envNameRE    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

func checkCallbackClient(name string, cc CallbackClient) []string {
	label := "callbacks.clients." + name
	var out []string
	if !clientNameRE.MatchString(name) {
		out = append(out, fmt.Sprintf("callbacks.clients: %q is not a client name", name))
	}
	if cc.LogLines < 0 || cc.LogLines > MaxCallbackLogLines {
		out = append(out, fmt.Sprintf("%s.log_lines: must be between 0 and %d", label, MaxCallbackLogLines))
	}
	seen := map[string]bool{}
	for _, ev := range cc.Events {
		switch {
		case !slices.Contains(CallbackEvents, ev):
			out = append(out, fmt.Sprintf("%s.events: unknown event %q (known: %s)", label, ev, strings.Join(CallbackEvents, ", ")))
		case seen[ev]:
			out = append(out, fmt.Sprintf("%s.events: %q is listed twice", label, ev))
		}
		seen[ev] = true
	}
	switch {
	case cc.BearerTokenEnv == "" && cc.BearerTokenFile == "" && cc.LogLines == 0 && len(cc.Events) == 0:
		out = append(out, label+": set at least one of bearer_token_env, bearer_token_file, log_lines and events")
	case cc.BearerTokenEnv != "" && cc.BearerTokenFile != "":
		out = append(out, label+": set only one of bearer_token_env and bearer_token_file")
	case cc.BearerTokenEnv != "" && !envNameRE.MatchString(cc.BearerTokenEnv):
		out = append(out, label+".bearer_token_env: must be the name of an environment variable, not the token itself")
	}
	return out
}

var probeNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func checkProbe(alias, name string, p Probe) []string {
	var out []string
	bad := func(format string, args ...any) {
		out = append(out, fmt.Sprintf("executors.%s.probes.%s: ", alias, name)+fmt.Sprintf(format, args...))
	}
	if !probeNameRE.MatchString(name) {
		bad("name must match [a-z0-9][a-z0-9_-]* (max 64)")
	}
	if strings.TrimSpace(p.Code) == "" {
		bad("code is required")
	}
	if len(p.Title) > 100 || strings.ContainsAny(p.Title, "\r\n") {
		bad("title must be one line of at most 100 characters")
	}
	if t := p.Timeout.D(); t < 0 || t > MaxProbeTimeout {
		bad("timeout must be between 0 (default %s) and %s", DefaultProbeTimeout, MaxProbeTimeout)
	}
	if c := p.Cache.D(); c != 0 && (c < MinProbeCache || c > MaxProbeCache) {
		bad("cache must be 0 (default %s) or between %s and %s", DefaultProbeCache, MinProbeCache, MaxProbeCache)
	}
	return out
}

// SecureCookies reports whether base_url is https://: then cookies get the
// Secure flag and responses carry HSTS. A request over TLS or one that a
// trusted proxy marks X-Forwarded-Proto: https also gets Secure cookies
// (Server.secureCookie), but no HSTS.
func (c *Config) SecureCookies() bool { return strings.HasPrefix(c.Server.BaseURL, "https://") }

// ValidateOptions returns action validation options for this config.
func (c *Config) ValidateOptions(linter action.Linter) action.Options {
	ex := map[string]action.ExecutorInfo{}
	for name, e := range c.Executors {
		info := action.ExecutorInfo{AllowAdhoc: e.AllowAdhoc}
		if len(e.Probes) > 0 {
			info.Probes = map[string]bool{}
			for pn := range e.Probes {
				info.Probes[pn] = true
			}
		}
		ex[name] = info
	}
	return action.Options{
		MaxParts:           c.Limits.Parts.MaxCount,
		SoftLimitChars:     c.Limits.Parts.SoftLimitChars,
		HardLimitChars:     c.Limits.Parts.HardLimitChars,
		MaxFileBytes:       c.Limits.MaxFileBytes,
		PartTimeoutDefault: c.Limits.PartTimeoutDefault.D(),
		PartTimeoutMax:     c.Limits.PartTimeoutMax.D(),
		Executors:          ex,
		Linter:             linter,
		SafePatterns:       c.SafeRegexps,
		WarnPaths:          c.UI.WarnPaths,
	}
}

// PushSubject returns the contact sent to the push services: push.subject,
// else server.base_url when it is https://, else "" (push stays off).
func (c *Config) PushSubject() string {
	if c.Push.Subject != "" {
		return c.Push.Subject
	}
	if strings.HasPrefix(c.Server.BaseURL, "https://") {
		return strings.TrimRight(c.Server.BaseURL, "/")
	}
	return ""
}

// InstallExamplesEnabled reports whether approk installs the example actions
// into an actions directory that has none (actions.install_examples, on by
// default).
func (c *Config) InstallExamplesEnabled() bool {
	return c.Actions.InstallExamples == nil || *c.Actions.InstallExamples
}

// Bounds of review.hold_timeout.
const (
	MinHoldTimeout = 10 * time.Second
	MaxHoldTimeout = time.Hour
)

// HoldReviews reports whether a request that asked for reviews stays hidden
// from the approvers until they are answered (review.hold_until_answered, on
// by default).
func (c *Config) HoldReviews() bool {
	return c.Review.HoldUntilAnswered == nil || *c.Review.HoldUntilAnswered
}

// TemplateHintsEnabled reports whether approk shows hints about ad-hoc
// scripts that were approved before (templates.hints, on by default).
func (c *Config) TemplateHintsEnabled() bool {
	return c.Templates.Hints == nil || *c.Templates.Hints
}

// UpdateCheckEnabled reports whether the status page asks GitHub for the
// latest release: on unless ui.update_check is set to false.
func (c *Config) UpdateCheckEnabled() bool {
	return c.UI.UpdateCheck == nil || bool(*c.UI.UpdateCheck)
}

// ReviewKinds are the run kinds that review.required_for accepts besides
// action id patterns.
var ReviewKinds = []string{"adhoc", "fixed", "revert"}

// checkReview checks the review policy.
func (c *Config) checkReview() []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range c.Review.Reviewers {
		switch {
		case !clientNameRE.MatchString(name):
			out = append(out, fmt.Sprintf("review.reviewers: %q is not a client name", name))
		case seen[name]:
			out = append(out, fmt.Sprintf("review.reviewers: %q is listed twice", name))
		}
		seen[name] = true
	}
	for _, p := range c.Review.RequiredFor {
		pat, _ := strings.CutPrefix(p, "group:")
		if strings.TrimSpace(pat) == "" {
			out = append(out, fmt.Sprintf("review.required_for: %q is empty", p))
		} else if _, err := path.Match(pat, ""); err != nil {
			out = append(out, fmt.Sprintf("review.required_for: %q is not a valid pattern", p))
		}
	}
	if h := c.Review.HoldTimeout.D(); h < MinHoldTimeout || h > MaxHoldTimeout {
		out = append(out, fmt.Sprintf("review.hold_timeout must be between %s and %s", MinHoldTimeout, MaxHoldTimeout))
	}
	if len(c.Review.RequiredFor) > 0 && len(c.Review.Reviewers) == 0 {
		out = append(out, "review.required_for: needs review.reviewers (the clients that are asked)")
	}
	if len(c.Review.Reviewers) > 0 && len(c.Review.RequiredFor) == 0 {
		out = append(out, "review.reviewers: set review.required_for too (what is reviewed); reviews can also be requested by hand")
	}
	return out
}

// Limits of the image settings.
const (
	MinMaxImageBytes = 64 << 10
	MaxMaxImageBytes = 16 << 20
	MaxMaxImages     = 20
)

// checkLimits checks the numbers of the limits block that have no range of
// their own. 0 has already become the default.
func (c *Config) checkLimits() []string {
	l := c.Limits
	var out []string
	for _, v := range []struct {
		name string
		n    int
	}{
		{"parts.soft_limit_chars", l.Parts.SoftLimitChars},
		{"parts.hard_limit_chars", l.Parts.HardLimitChars},
		{"max_file_bytes", l.MaxFileBytes},
		{"max_value_bytes", l.MaxValueBytes},
		{"max_log_bytes", l.MaxLogBytes},
		{"max_parallel_runs", l.MaxParallelRuns},
		{"max_pending_per_client", l.MaxPendingPerClient},
	} {
		if v.n < 1 {
			out = append(out, "limits."+v.name+" must be positive")
		}
	}
	return out
}

// checkDocuments checks the documents block.
func (c *Config) checkDocuments() []string {
	d := c.Documents
	var out []string
	if d.MaxBytes < 1 {
		out = append(out, "documents.max_bytes must be positive")
	}
	if d.MaxImageBytes < MinMaxImageBytes || d.MaxImageBytes > MaxMaxImageBytes {
		out = append(out, "documents.max_image_bytes must be between 65536 (64 KiB) and 16777216 (16 MiB)")
	}
	if d.MaxImages < 1 || d.MaxImages > MaxMaxImages {
		out = append(out, fmt.Sprintf("documents.max_images must be between 1 and %d", MaxMaxImages))
	}
	if d.ImportDir != "" {
		if fi, err := os.Stat(d.ImportDir); err != nil || !fi.IsDir() {
			out = append(out, "documents.import_dir must be an existing directory")
		}
	}
	return out
}

// MinDecisionTTL is the shortest time to live of a decision.
const MinDecisionTTL = time.Minute

// The time to take back the answer to a decision when decisions.undo_window is
// not set, and the longest one.
const (
	DefaultUndoWindow = 10 * time.Second
	MaxUndoWindow     = time.Minute
)

// UndoWindow is how long a person can take back the answer to a decision; 0
// is not at all.
func (c *Config) UndoWindow() time.Duration {
	if c.Decisions.UndoWindow == nil {
		return DefaultUndoWindow
	}
	return c.Decisions.UndoWindow.D()
}

// checkDecisions checks the decisions block.
func (c *Config) checkDecisions() []string {
	d := c.Decisions
	var out []string
	if d.MaxTTL.D() < MinDecisionTTL {
		out = append(out, fmt.Sprintf("decisions.max_ttl must be at least %s", MinDecisionTTL))
	}
	if d.DefaultTTL.D() < MinDecisionTTL || d.DefaultTTL.D() > d.MaxTTL.D() {
		out = append(out, fmt.Sprintf("decisions.default_ttl must be between %s and decisions.max_ttl", MinDecisionTTL))
	}
	if d.MaxOpenPerClient < 1 || d.MaxOpenPerClient > 1000 {
		out = append(out, "decisions.max_open_per_client must be between 1 and 1000")
	}
	if d.MaxPerClientPerHour < 1 || d.MaxPerClientPerHour > 10000 {
		out = append(out, "decisions.max_per_client_per_hour must be between 1 and 10000")
	}
	if w := c.UndoWindow(); w < 0 || w > MaxUndoWindow {
		out = append(out, fmt.Sprintf("decisions.undo_window must be between 0 and %s", MaxUndoWindow))
	}
	return out
}
