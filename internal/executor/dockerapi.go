package executor

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/WackEarl/approk/internal/config"
)

// Docker Engine API versions approk speaks. Everything it uses exists in
// every version of this range; the highest version both sides support is
// negotiated through /_ping unless api_version pins one.
const (
	dockerMinAPI = 40 // 1.40, the oldest version current engines accept
	dockerMaxAPI = 57 // 1.57, Docker Engine 29.10
)

const maxAPIBody = 1 << 20 // JSON responses and error bodies

// dockerAPI is a small client for the documented Docker Engine API. It only
// knows the handful of endpoints the docker executor needs.
type dockerAPI struct {
	base   string // scheme and host, e.g. "http://docker" for a unix socket
	client *http.Client

	pingTimeout time.Duration // bounds the version negotiation through /_ping

	mu      sync.Mutex
	version string // "1.N"; fixed by config or negotiated once
}

// apiError is a non-success answer of the Docker API.
type apiError struct {
	Op      string // what approk tried, e.g. "restart container web"
	Status  int
	Message string // the daemon's message, sanitized and shortened
}

func (e *apiError) Error() string {
	switch e.Status {
	case http.StatusNotFound:
		return fmt.Sprintf("%s: not found (404)%s", e.Op, e.suffix())
	case http.StatusConflict:
		return fmt.Sprintf("%s: conflict (409)%s", e.Op, e.suffix())
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("%s: refused by the endpoint (%d): the socket proxy does not allow this request, see the permissions in docs/docker-executor.md", e.Op, e.Status)
	}
	return fmt.Sprintf("%s: Docker API answered %d%s", e.Op, e.Status, e.suffix())
}

func (e *apiError) suffix() string {
	if e.Message == "" {
		return ""
	}
	return ": " + e.Message
}

func newDockerAPI(alias string, c config.Executor, connectTimeout time.Duration) (*dockerAPI, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || c.Endpoint == "" {
		return nil, fmt.Errorf("executor %s: endpoint must be tcp://host:port, http(s)://host:port or unix:///path", alias)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("executor %s: endpoint must not contain credentials, a query or a fragment", alias)
	}
	dialer := &net.Dialer{Timeout: connectTimeout}
	tr := &http.Transport{
		Proxy:                 nil, // never route the Docker API through HTTP_PROXY
		TLSHandshakeTimeout:   connectTimeout,
		ResponseHeaderTimeout: 0, // exec streams; the part timeout bounds every call
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   2,
		DisableCompression:    true,
		// The exec stream is a hijacked HTTP/1.1 connection; HTTP/2 would break it.
		TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	d := &dockerAPI{client: &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the Docker API endpoint must not redirect")
		},
	}, version: c.APIVersion, pingTimeout: connectTimeout}
	useTLS := false
	switch u.Scheme {
	case "unix":
		if u.Host != "" || !strings.HasPrefix(u.Path, "/") {
			return nil, fmt.Errorf("executor %s: unix endpoint must be unix:///absolute/path", alias)
		}
		if c.TLS.Enabled() {
			return nil, fmt.Errorf("executor %s: tls does not apply to a unix socket", alias)
		}
		path := u.Path
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", path)
		}
		d.base = "http://docker"
	case "tcp", "http", "https":
		if u.Host == "" || u.Port() == "" || (u.Path != "" && u.Path != "/") {
			return nil, fmt.Errorf("executor %s: endpoint must be %s://host:port", alias, u.Scheme)
		}
		if u.Scheme == "http" && c.TLS.Enabled() {
			return nil, fmt.Errorf("executor %s: tls needs a tcp:// or https:// endpoint", alias)
		}
		useTLS = u.Scheme == "https" || c.TLS.Enabled()
		tr.DialContext = dialer.DialContext
		scheme := "http"
		if useTLS {
			scheme = "https"
		}
		d.base = scheme + "://" + u.Host
	default:
		return nil, fmt.Errorf("executor %s: endpoint scheme must be tcp, http, https or unix", alias)
	}
	if useTLS {
		tc, err := dockerTLS(c.TLS)
		if err != nil {
			return nil, fmt.Errorf("executor %s: tls: %w", alias, err)
		}
		tr.TLSClientConfig = tc
	}
	return d, nil
}

// dockerTLS builds the client TLS configuration. Errors name the setting,
// never the file content.
func dockerTLS(t config.DockerTLS) (*tls.Config, error) {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("ca_file: no PEM certificate found")
		}
		tc.RootCAs = pool
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return nil, errors.New("cert_file and key_file must be set together")
	}
	if t.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, errors.New("cert_file/key_file: cannot load the key pair")
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	return tc, nil
}

// parseAPIVersion returns N of "1.N".
func parseAPIVersion(v string) (int, bool) {
	minor, ok := strings.CutPrefix(v, "1.")
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(minor)
	return n, err == nil && n >= 0
}

// apiVersion returns the API version to use, negotiating it on first use.
// The mutex only protects the stored version: the ping runs outside it, so a
// proxy that accepts the connection but never answers cannot make other runs
// wait past their own timeout. Concurrent first calls may ping more than
// once, which is harmless. The ping itself is bounded by pingTimeout (the
// connect timeout) as well as by ctx.
func (d *dockerAPI) apiVersion(ctx context.Context) (string, error) {
	if v := d.knownVersion(); v != "" {
		return v, nil
	}
	pctx, cancel := ctx, context.CancelFunc(func() {})
	if d.pingTimeout > 0 {
		pctx, cancel = context.WithTimeout(ctx, d.pingTimeout)
	}
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, d.base+"/_ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("docker API: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIBody))
	if resp.StatusCode != http.StatusOK {
		return "", &apiError{Op: "ping the Docker API", Status: resp.StatusCode}
	}
	n, ok := parseAPIVersion(resp.Header.Get("Api-Version"))
	switch {
	case !ok:
		n = dockerMaxAPI // no header (some proxies drop it): assume a current engine
	case n < dockerMinAPI:
		return "", fmt.Errorf("docker API 1.%d is older than the supported 1.%d", n, dockerMinAPI)
	}
	v := "1." + strconv.Itoa(min(n, dockerMaxAPI))
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.version == "" {
		d.version = v
	}
	return d.version, nil
}

func (d *dockerAPI) knownVersion() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.version
}

// do sends one request. A non-2xx status (other than 304) becomes an
// *apiError; the caller closes the body of a successful response.
func (d *dockerAPI) do(ctx context.Context, op, method, path string, query url.Values, body any) (*http.Response, error) {
	v, err := d.apiVersion(ctx)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	u := d.base + "/v" + v + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if resp.StatusCode/100 == 2 || resp.StatusCode == http.StatusNotModified {
		return resp, nil
	}
	defer resp.Body.Close()
	return nil, &apiError{Op: op, Status: resp.StatusCode, Message: apiMessage(resp)}
}

// apiMessage extracts {"message": "..."} from an error response. Other
// bodies (for example a proxy's HTML page) are not repeated.
func apiMessage(resp *http.Response) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxAPIBody)).Decode(&e) != nil {
		return ""
	}
	msg := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(e.Message))
	if r := []rune(msg); len(r) > 300 {
		msg = string(r[:300]) + "…"
	}
	return msg
}

func (d *dockerAPI) getJSON(ctx context.Context, op, path string, out any) error {
	resp, err := d.do(ctx, op, http.MethodGet, path, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIBody)).Decode(out); err != nil {
		return fmt.Errorf("%s: invalid answer: %w", op, err)
	}
	return nil
}

// containerInfo is the part of GET /containers/{name}/json approk uses. The
// environment, the command and the labels of the container are left out on
// purpose: they can hold secrets and are never decoded, let alone printed.
type containerInfo struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"` // with a leading slash
	Created      string `json:"Created"`
	RestartCount int    `json:"RestartCount"`
	Config       struct {
		Image string `json:"Image"`
	} `json:"Config"`
	State struct {
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		Paused     bool   `json:"Paused"`
		Restarting bool   `json:"Restarting"`
		OOMKilled  bool   `json:"OOMKilled"`
		ExitCode   int    `json:"ExitCode"`
		Error      string `json:"Error"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
		Health     *struct {
			Status        string `json:"Status"`
			FailingStreak int    `json:"FailingStreak"`
			Log           []struct {
				ExitCode int    `json:"ExitCode"`
				End      string `json:"End"`
				Output   string `json:"Output"`
			} `json:"Log"`
		} `json:"Health"`
	} `json:"State"`
	HostConfig struct {
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"Ports"`
		Networks map[string]json.RawMessage `json:"Networks"`
	} `json:"NetworkSettings"`
	Mounts []struct {
		Type        string `json:"Type"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
}

// inspectView is what the operation "inspect" prints: the state of a
// container for tests and diagnosis, without anything that can hold a secret.
type inspectView struct {
	Name          string            `json:"name"`
	ID            string            `json:"id"`
	Image         string            `json:"image"`
	Created       string            `json:"created,omitempty"`
	State         string            `json:"state"`
	Running       bool              `json:"running"`
	Paused        bool              `json:"paused,omitempty"`
	Restarting    bool              `json:"restarting,omitempty"`
	OOMKilled     bool              `json:"oom_killed,omitempty"`
	ExitCode      int               `json:"exit_code"`
	Error         string            `json:"error,omitempty"`
	StartedAt     string            `json:"started_at,omitempty"`
	FinishedAt    string            `json:"finished_at,omitempty"`
	RestartCount  int               `json:"restart_count"`
	RestartPolicy string            `json:"restart_policy,omitempty"`
	Health        string            `json:"health"`
	FailingStreak int               `json:"health_failing_streak,omitempty"`
	LastCheck     *healthCheckView  `json:"health_last_check,omitempty"`
	Ports         map[string]string `json:"ports,omitempty"`
	Networks      []string          `json:"networks,omitempty"`
	Mounts        []string          `json:"mounts,omitempty"`
}

type healthCheckView struct {
	ExitCode int    `json:"exit_code"`
	End      string `json:"end,omitempty"`
	Output   string `json:"output,omitempty"`
}

// maxHealthOutput bounds the output of the last health check in the view.
const maxHealthOutput = 200

// view builds the printable details of the container.
func (c containerInfo) view() inspectView {
	v := inspectView{
		Name: strings.TrimPrefix(c.Name, "/"), ID: c.ID[:12], Image: c.Config.Image, Created: c.Created,
		State: c.State.Status, Running: c.State.Running, Paused: c.State.Paused, Restarting: c.State.Restarting,
		OOMKilled: c.State.OOMKilled, ExitCode: c.State.ExitCode, Error: oneLine(c.State.Error, maxHealthOutput),
		StartedAt: c.State.StartedAt, FinishedAt: c.State.FinishedAt, RestartCount: c.RestartCount,
		RestartPolicy: c.HostConfig.RestartPolicy.Name, Health: c.health(),
	}
	if h := c.State.Health; h != nil {
		v.FailingStreak = h.FailingStreak
		if n := len(h.Log); n > 0 {
			last := h.Log[n-1]
			v.LastCheck = &healthCheckView{ExitCode: last.ExitCode, End: last.End, Output: oneLine(last.Output, maxHealthOutput)}
		}
	}
	for port, binds := range c.NetworkSettings.Ports {
		var to []string
		for _, b := range binds {
			to = append(to, net.JoinHostPort(b.HostIP, b.HostPort))
		}
		if v.Ports == nil {
			v.Ports = map[string]string{}
		}
		slices.Sort(to)
		v.Ports[port] = strings.Join(to, ", ")
	}
	v.Networks = slices.Sorted(maps.Keys(c.NetworkSettings.Networks))
	for _, m := range c.Mounts {
		mode := "ro"
		if m.RW {
			mode = "rw"
		}
		v.Mounts = append(v.Mounts, m.Type+" "+m.Destination+" "+mode)
	}
	slices.Sort(v.Mounts)
	return v
}

// oneLine shortens s to n runes on one line.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// health returns the health status or "none" without a healthcheck.
func (c containerInfo) health() string {
	if c.State.Health == nil || c.State.Health.Status == "" {
		return "none"
	}
	return c.State.Health.Status
}

// inspect looks a container up by its exact name. Docker also resolves ID
// prefixes; checking the returned name makes sure an allowlisted name never
// reaches a different container. The returned info carries the full
// container ID, which later calls use so that they reach exactly this
// container even if it is removed or renamed in between.
func (d *dockerAPI) inspect(ctx context.Context, name string) (containerInfo, error) {
	c, err := d.inspectRef(ctx, name, name)
	if err != nil {
		return c, err
	}
	if strings.TrimPrefix(c.Name, "/") != name {
		return c, &apiError{Op: "inspect container " + name, Status: http.StatusNotFound, Message: "no container with exactly this name"}
	}
	if !execIDRE.MatchString(c.ID) {
		return c, fmt.Errorf("inspect container %s: invalid answer: no full container ID", name)
	}
	return c, nil
}

// inspectID looks a container up by the full ID from an earlier inspect and
// checks that the answer is that container. name is only used in messages.
func (d *dockerAPI) inspectID(ctx context.Context, id, name string) (containerInfo, error) {
	c, err := d.inspectRef(ctx, id, name)
	if err != nil {
		return c, err
	}
	if c.ID != id {
		return c, fmt.Errorf("inspect container %s: invalid answer: different container ID", name)
	}
	return c, nil
}

func (d *dockerAPI) inspectRef(ctx context.Context, ref, name string) (containerInfo, error) {
	var c containerInfo
	err := d.getJSON(ctx, "inspect container "+name, "/containers/"+url.PathEscape(ref)+"/json", &c)
	return c, err
}

// capWriter passes on at most left bytes and drops the rest, but always
// reports a full write, so that a stream copy goes on to the end.
type capWriter struct {
	w    io.Writer
	left int
	cut  bool
}

func (c *capWriter) Write(p []byte) (int, error) {
	full := len(p)
	if full > c.left {
		c.cut = true
		p = p[:c.left]
	}
	n, err := c.w.Write(p)
	c.left -= n
	if err != nil {
		return n, err
	}
	return full, nil
}

// containerLogs copies the last lines of the log of the container with the
// full ID id (stdout and stderr, with timestamps) to w, at most
// maxDockerLogBytes of them. name is only used in messages.
func (d *dockerAPI) containerLogs(ctx context.Context, id, name string, lines int, w io.Writer) error {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}, "tail": {strconv.Itoa(lines)}}
	resp, err := d.do(ctx, "read the logs of container "+name, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", q, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	cw := &capWriter{w: w, left: maxDockerLogBytes}
	if err := demux(cw, resp.Body); err != nil && ctx.Err() == nil {
		return fmt.Errorf("logs of container %s: %w", name, err)
	}
	if cw.cut {
		fmt.Fprintf(w, "\n[approk: log output cut after %d KiB]\n", maxDockerLogBytes>>10)
	}
	return ctx.Err()
}

// containerAction posts start, stop or restart to the container with the
// full ID id. name is only used in messages. changed is false when Docker
// reports 304 (already started or stopped).
func (d *dockerAPI) containerAction(ctx context.Context, verb, id, name string, stopTimeout time.Duration) (changed bool, err error) {
	var q url.Values
	if verb != "start" {
		q = url.Values{"t": {strconv.Itoa(int((stopTimeout + time.Second - 1) / time.Second))}}
	}
	resp, err := d.do(ctx, verb+" container "+name, http.MethodPost, "/containers/"+url.PathEscape(id)+"/"+verb, q, nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAPIBody))
	return resp.StatusCode != http.StatusNotModified, nil
}

// execCreate creates an exec instance for a configured command in the
// container with the full ID id.
func (d *dockerAPI) execCreate(ctx context.Context, id string, cmd config.DockerCommand) (string, error) {
	body := map[string]any{
		"AttachStdin": false, "AttachStdout": true, "AttachStderr": true, "Tty": false,
		"Cmd": cmd.Command, "User": cmd.User, "WorkingDir": cmd.WorkDir,
	}
	op := "create exec in container " + cmd.Container
	resp, err := d.do(ctx, op, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, body)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		ID string `json:"Id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAPIBody)).Decode(&out); err != nil || !execIDRE.MatchString(out.ID) {
		return "", fmt.Errorf("%s: invalid answer", op)
	}
	return out.ID, nil
}

// execStart starts an exec instance and copies its output to w until the
// command ends or ctx is done.
func (d *dockerAPI) execStart(ctx context.Context, id string, w io.Writer) error {
	resp, err := d.do(ctx, "start exec", http.MethodPost, "/exec/"+id+"/start", nil, map[string]bool{"Detach": false, "Tty": false})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := demux(w, resp.Body); err != nil && ctx.Err() == nil {
		return fmt.Errorf("exec output: %w", err)
	}
	return ctx.Err()
}

// execResult reads the exit code of a finished exec instance. The stream can
// end a moment before Docker records the exit code, so it waits briefly.
func (d *dockerAPI) execResult(ctx context.Context, id string) (int, error) {
	for i := 0; ; i++ {
		var st struct {
			Running  bool `json:"Running"`
			ExitCode *int `json:"ExitCode"`
		}
		if err := d.getJSON(ctx, "inspect exec", "/exec/"+id+"/json", &st); err != nil {
			return -1, err
		}
		if !st.Running && st.ExitCode != nil {
			return *st.ExitCode, nil
		}
		if i == 20 {
			return -1, errors.New("exec output ended but the command still runs")
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// errTruncatedStream means the exec stream ended inside a frame, so the
// output in the log is incomplete.
var errTruncatedStream = errors.New("output cut off: the stream ended inside a frame")

// demux copies a multiplexed exec stream (8-byte frame headers: stream type,
// three zero bytes, big-endian length) to w. A stream that does not start
// with a frame header (a TTY stream) is copied as is. A stream that ends
// inside a frame returns errTruncatedStream.
func demux(w io.Writer, r io.Reader) error {
	var hdr [8]byte
	for first := true; ; first = false {
		n, err := io.ReadFull(r, hdr[:])
		switch {
		case errors.Is(err, io.EOF):
			return nil
		case errors.Is(err, io.ErrUnexpectedEOF):
			if first { // less than a header: short TTY output
				_, _ = w.Write(hdr[:n])
				return nil
			}
			return errTruncatedStream
		case err != nil:
			return err
		}
		if hdr[0] > 2 || hdr[1] != 0 || hdr[2] != 0 || hdr[3] != 0 {
			if !first {
				return errors.New("invalid stream frame")
			}
			_, _ = w.Write(hdr[:])
			_, err = io.Copy(w, r)
			return err
		}
		if _, err := io.CopyN(w, r, int64(binary.BigEndian.Uint32(hdr[4:]))); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return errTruncatedStream
			}
			return err
		}
	}
}
