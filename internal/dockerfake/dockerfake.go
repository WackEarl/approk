// Package dockerfake is a fake Docker Engine API for tests. It implements
// the few endpoints the docker executor uses and records every request.
package dockerfake

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// Container is the state of one fake container.
type Container struct {
	ID      string
	Image   string
	Running bool
	Health  string // "" means no healthcheck
	// Logs are the stdout lines of the container, oldest first, for
	// GET /containers/{id}/logs. Stderr lines are sent on stream 2.
	Logs, StderrLogs []string
	// Env is part of the inspect answer, like in real Docker; tests check
	// that approk never prints it.
	Env          []string
	RestartCount int
	ExitCode     int
}

// Result is what an exec of a command produces.
type Result struct {
	Stdout, Stderr string
	Exit           int
	// Hang keeps the output stream open until the client goes away.
	Hang bool
	// Truncate announces a stdout frame of this many bytes but sends only
	// Stdout and then ends the stream, like a proxy that cuts the output.
	Truncate int
	// CutAfterFrames ends the stream after the complete frames, with the
	// first n bytes of one more frame header (a partial header).
	CutAfterFrames int
}

// Server is a fake Docker Engine API.
type Server struct {
	*httptest.Server

	mu sync.Mutex
	// APIVersion is sent in the Api-Version header of /_ping ("" sends none).
	APIVersion string
	Containers map[string]*Container
	// Exec returns the result of an exec; nil exits with 0 and no output.
	Exec func(cmd []string) Result
	// Status forces an answer for "METHOD /path" (without the version
	// prefix), for example to simulate a proxy that refuses a request.
	Status map[string]int
	// Body is the body sent with a forced status.
	Body string
	// AfterInspect, if set, runs after a container inspect was answered and
	// before the handler returns, while the mutex is held. Tests use it to
	// replace a container between the lookup and the following action.
	AfterInspect func()
	// InspectStatus, if set, is called for every container inspect with its
	// 1-based number and returns a status to force (0 answers normally).
	InspectStatus func(n int) int
	// StartStatus, if set, refuses every exec start with this status.
	StartStatus int

	inspects int

	requests  []string
	execs     map[string]execInstance
	execBody  []map[string]any
	versioned []string
}

type execInstance struct {
	container string
	cmd       []string
	exit      int
}

var (
	versionRE = regexp.MustCompile(`^/v(1\.[0-9]+)(/.*)$`)
	routeRE   = regexp.MustCompile(`^/(containers|exec)/([^/]+)/([a-z]+)$`)
)

// New starts a fake API on a local TCP port.
func New(tb testing.TB) *Server {
	tb.Helper()
	s := newServer()
	s.Server = httptest.NewServer(s)
	tb.Cleanup(s.Close)
	return s
}

// NewUnix starts a fake API on a unix socket at path.
func NewUnix(tb testing.TB, path string) *Server {
	tb.Helper()
	s := newServer()
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "unix", path)
	if err != nil {
		tb.Fatal(err)
	}
	s.Server = httptest.NewUnstartedServer(s)
	s.Listener.Close()
	s.Listener = l
	s.Start()
	tb.Cleanup(s.Close)
	return s
}

// NewTLS starts a fake API with TLS (httptest's certificate).
func NewTLS(tb testing.TB) *Server {
	tb.Helper()
	s := newServer()
	s.Server = httptest.NewTLSServer(s)
	tb.Cleanup(s.Close)
	return s
}

func newServer() *Server {
	return &Server{APIVersion: "1.57", Containers: map[string]*Container{}, execs: map[string]execInstance{}}
}

// Add creates a container.
func (s *Server) Add(name string, c Container) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.ID == "" {
		c.ID = newID()
	}
	s.Containers[name] = &c
}

// Get returns a copy of a container's state.
func (s *Server) Get(name string) Container {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.Containers[name]
}

// Requests lists every request as "METHOD /path?query" without the
// version prefix.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Versions lists the API version prefix of every versioned request.
func (s *Server) Versions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.versioned...)
}

// ExecBodies returns the bodies of all exec create requests.
func (s *Server) ExecBodies() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.execBody...)
}

func newID() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func msg(w http.ResponseWriter, status int, m string) {
	writeJSON(w, status, map[string]string{"message": m})
}

// lookup resolves a reference like Docker does: full ID, then exact name,
// then ID prefix.
func (s *Server) lookup(ref string) (string, *Container) {
	if len(ref) == 64 {
		for name, c := range s.Containers {
			if c.ID == ref {
				return name, c
			}
		}
	}
	if c, ok := s.Containers[ref]; ok {
		return ref, c
	}
	for name, c := range s.Containers {
		if strings.HasPrefix(c.ID, ref) {
			return name, c
		}
	}
	return "", nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	s.mu.Lock()
	if m := versionRE.FindStringSubmatch(path); m != nil {
		s.versioned = append(s.versioned, m[1])
		path = m[2]
	}
	key := r.Method + " " + path
	rec := key
	if r.URL.RawQuery != "" {
		rec += "?" + r.URL.RawQuery
	}
	s.requests = append(s.requests, rec)
	if code, ok := s.Status[key]; ok {
		body := s.Body
		s.mu.Unlock()
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
		return
	}
	if key == "GET /_ping" {
		v := s.APIVersion
		s.mu.Unlock()
		if v != "" {
			w.Header().Set("Api-Version", v)
		}
		_, _ = w.Write([]byte("OK"))
		return
	}
	m := routeRE.FindStringSubmatch(path)
	if m == nil {
		s.mu.Unlock()
		msg(w, http.StatusNotFound, "page not found")
		return
	}
	kind, ref, verb := m[1], m[2], m[3]
	if kind == "exec" {
		s.execRoute(w, r, ref, verb) // unlocks
		return
	}
	name, c := s.lookup(ref)
	if c == nil {
		s.mu.Unlock()
		msg(w, http.StatusNotFound, "No such container: "+ref)
		return
	}
	defer s.mu.Unlock()
	switch r.Method + " " + verb {
	case "GET json":
		s.inspects++
		if s.InspectStatus != nil {
			if code := s.InspectStatus(s.inspects); code != 0 {
				msg(w, code, "inspect refused by the test proxy")
				return
			}
		}
		st := map[string]any{"Status": map[bool]string{true: "running", false: "exited"}[c.Running], "Running": c.Running,
			"ExitCode": c.ExitCode, "StartedAt": "2026-01-01T10:00:00Z", "FinishedAt": "0001-01-01T00:00:00Z"}
		if c.Health != "" {
			st["Health"] = map[string]any{"Status": c.Health, "FailingStreak": 0,
				"Log": []map[string]any{{"ExitCode": 0, "End": "2026-01-01T10:00:05Z", "Output": "ok\n"}}}
		}
		writeJSON(w, 200, map[string]any{"Id": c.ID, "Name": "/" + name, "Created": "2025-12-31T09:00:00Z", "RestartCount": c.RestartCount,
			"Config":     map[string]any{"Image": c.Image, "Env": c.Env, "Cmd": []string{"serve", "--token=cmd-secret"}, "Labels": map[string]string{"k": "label-secret"}},
			"HostConfig": map[string]any{"RestartPolicy": map[string]any{"Name": "unless-stopped"}},
			"NetworkSettings": map[string]any{"Ports": map[string]any{"80/tcp": []map[string]string{{"HostIp": "0.0.0.0", "HostPort": "8080"}}},
				"Networks": map[string]any{"bridge": map[string]any{}}},
			"Mounts": []map[string]any{{"Type": "bind", "Destination": "/usr/share/nginx/html", "RW": false}},
			"State":  st})
		if s.AfterInspect != nil {
			s.AfterInspect()
		}
	case "GET logs":
		tail := len(c.Logs) + len(c.StderrLogs)
		if t := r.URL.Query().Get("tail"); t != "" && t != "all" {
			n := 0
			for _, ch := range t {
				n = n*10 + int(ch-'0')
			}
			tail = n
		}
		lines := append([]string(nil), c.Logs...)
		if tail < len(lines) {
			lines = lines[len(lines)-tail:]
		}
		errs := append([]string(nil), c.StderrLogs...)
		w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
		w.WriteHeader(http.StatusOK)
		for _, l := range lines {
			frame(w, 1, l+"\n")
		}
		for _, l := range errs {
			frame(w, 2, l+"\n")
		}
	case "POST start":
		if c.Running {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		c.Running = true
		w.WriteHeader(http.StatusNoContent)
	case "POST stop":
		if !c.Running {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		c.Running = false
		w.WriteHeader(http.StatusNoContent)
	case "POST restart":
		c.Running = true
		w.WriteHeader(http.StatusNoContent)
	case "POST exec":
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			msg(w, http.StatusBadRequest, "bad body")
			return
		}
		s.execBody = append(s.execBody, body)
		if !c.Running {
			msg(w, http.StatusConflict, "container "+c.ID+" is not running")
			return
		}
		var cmd []string
		for _, a := range body["Cmd"].([]any) {
			cmd = append(cmd, a.(string))
		}
		id := newID()
		s.execs[id] = execInstance{container: name, cmd: cmd, exit: -1}
		writeJSON(w, http.StatusCreated, map[string]string{"Id": id})
	default:
		msg(w, http.StatusNotFound, "page not found")
	}
}

func (s *Server) execRoute(w http.ResponseWriter, r *http.Request, id, verb string) {
	inst, ok := s.execs[id]
	run := s.Exec
	if !ok {
		s.mu.Unlock()
		msg(w, http.StatusNotFound, "No such exec instance: "+id)
		return
	}
	switch r.Method + " " + verb {
	case "GET json":
		s.mu.Unlock()
		res := map[string]any{"Running": inst.exit < 0, "ExitCode": inst.exit}
		writeJSON(w, 200, res)
	case "POST start":
		refuse := s.StartStatus
		s.mu.Unlock()
		if refuse != 0 {
			msg(w, refuse, "start refused")
			return
		}
		res := Result{}
		if run != nil {
			res = run(inst.cmd)
		}
		w.Header().Set("Content-Type", "application/vnd.docker.multiplexed-stream")
		w.WriteHeader(http.StatusOK)
		if res.Truncate > 0 {
			hdr := make([]byte, 8)
			hdr[0] = 1
			binary.BigEndian.PutUint32(hdr[4:], uint32(res.Truncate)) //nolint:gosec // test value is small
			_, _ = w.Write(append(hdr, res.Stdout...))
		} else {
			frame(w, 1, res.Stdout)
		}
		frame(w, 2, res.Stderr)
		if res.CutAfterFrames > 0 {
			_, _ = w.Write(make([]byte, res.CutAfterFrames))
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if res.Hang {
			<-r.Context().Done()
			return
		}
		s.mu.Lock()
		inst.exit = res.Exit
		s.execs[id] = inst
		s.mu.Unlock()
	default:
		s.mu.Unlock()
		msg(w, http.StatusNotFound, "page not found")
	}
}

func frame(w http.ResponseWriter, stream byte, data string) {
	if data == "" {
		return
	}
	hdr := make([]byte, 8)
	hdr[0] = stream
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(data))) //nolint:gosec // test output is far below 4 GiB
	_, _ = w.Write(append(hdr, data...))
}
