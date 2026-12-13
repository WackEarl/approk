package server

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"
)

// Build says which build of approk is running. Version, Commit and Date come
// from the linker flags of a release build (see .goreleaser.yaml and the
// Dockerfile); what is missing is read from the build information that go
// build stores in the binary.
type Build struct {
	Version string
	Commit  string
	Date    string
}

// NewBuild completes the linker values with the build information of the
// binary: the revision and the commit time of the working tree it was built
// from. Empty values stay empty when the binary has no such information.
func NewBuild(version, commit, date string) Build {
	b := Build{Version: version, Commit: commit, Date: date}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch {
			case s.Key == "vcs.revision" && b.Commit == "":
				b.Commit = s.Value
			case s.Key == "vcs.time" && b.Date == "":
				b.Date = s.Value
			}
		}
	}
	return b
}

// SetBuild sets what the footer and the status page show about the build.
// Call it before the server handles requests.
func (s *Server) SetBuild(b Build) {
	if b.Version == "" {
		b.Version = s.version
	}
	s.build = b
}

var hexRE = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// shortCommit is the part of a commit hash that is shown; anything that is
// not a hash is shown as "unknown".
func shortCommit(c string) string {
	if !hexRE.MatchString(c) {
		return "unknown"
	}
	return c[:min(len(c), 12)]
}

// buildDate shows the build time the way the other times of the interface
// are shown (UTC, to the minute); an unreadable value is "unknown".
func buildDate(d string) string {
	t, err := time.Parse(time.RFC3339, d)
	if err != nil {
		return "unknown"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// uptime writes a duration for people: "5 min 3 s", "3 h 12 min", "2 d 4 h".
func uptime(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d d %d h", int(d.Hours()/24), int(d.Hours())%24)
}

// statusCheck is one light of the status page: ok (green), failed (red) or
// off (grey: the feature is not switched on, which is no fault).
type statusCheck struct {
	Label string
	State string
	Text  string
}

// statusPage is what the status page shows.
type statusPage struct {
	Version string
	Commit  string
	Built   string
	Started string
	Uptime  string
	Checks  []statusCheck
	// Updates is nil when the update check is off.
	Updates *updateStatus
}

// databaseReady reports whether startup has finished and the database
// answers a ping in time: the condition of /readyz.
func (s *Server) databaseReady(ctx context.Context) bool {
	if !s.e.Started() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	return s.st.Ping(ctx) == nil
}

// checks are the lights of the status page: the database, with the same
// condition as /readyz, and Web Push.
func (s *Server) checks(ctx context.Context) []statusCheck {
	db := statusCheck{Label: "Database", State: "ok", Text: "ok"}
	if !s.databaseReady(ctx) {
		db.State, db.Text = "failed", "not ready"
	}
	push := statusCheck{Label: "Web Push", State: "off", Text: "off"}
	if s.pusher != nil {
		push.State, push.Text = "ok", "on"
	}
	return []statusCheck{db, push}
}

func (s *Server) webStatus(w http.ResponseWriter, r *http.Request, p *principal) error {
	page := statusPage{
		Version: strings.TrimSpace(s.build.Version),
		Commit:  shortCommit(s.build.Commit),
		Built:   buildDate(s.build.Date),
		Started: s.started.UTC().Format("2006-01-02 15:04:05 UTC"),
		Uptime:  uptime(time.Since(s.started)),
		Checks:  s.checks(r.Context()),
	}
	if s.update != nil {
		page.Updates = s.update.status(page.Version)
	}
	s.render(w, r, p, http.StatusOK, "status", "Status", page)
	return nil
}
