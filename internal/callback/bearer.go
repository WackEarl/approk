package callback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/WackEarl/approk/internal/config"
)

// HeaderAuthorization carries the optional fixed bearer token of a client.
const HeaderAuthorization = "Authorization"

// maxBearerLen bounds a token; real ones are far shorter.
const maxBearerLen = 4096

// bearerSource says where the bearer token of one client comes from. The
// value itself is never kept: an environment variable is read when needed and
// a file is read again for every delivery attempt, so rotating the token
// needs no restart and a removed file is never used from memory. Errors name
// the source, never the value.
type bearerSource struct {
	env, file string
}

func newBearerSource(c config.CallbackClient) bearerSource {
	return bearerSource{env: c.BearerTokenEnv, file: c.BearerTokenFile}
}

// read returns the current token.
func (b bearerSource) read() (string, error) {
	var v string
	if b.env != "" {
		v = os.Getenv(b.env)
		if v == "" {
			return "", fmt.Errorf("environment variable %s is empty or not set", b.env)
		}
	} else {
		// The cause (for example "permission denied") is kept with %w. It
		// comes from the operating system and names the path, never the
		// content of the file.
		f, err := os.Open(b.file)
		if err != nil {
			return "", fmt.Errorf("cannot read the token file: %w", err)
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, maxBearerLen+1024))
		if err != nil {
			return "", fmt.Errorf("cannot read the token file: %w", err)
		}
		v = strings.TrimRight(string(raw), "\r\n")
		if v == "" {
			return "", fmt.Errorf("file %s is empty", b.file)
		}
	}
	if err := checkBearer(v); err != nil {
		return "", err
	}
	return v, nil
}

// checkBearer accepts what fits into a header value after "Bearer ": visible
// ASCII without spaces.
func checkBearer(v string) error {
	if len(v) > maxBearerLen {
		return errors.New("the bearer token is too long")
	}
	for i := range len(v) {
		if c := v[i]; c <= ' ' || c > '~' {
			return errors.New("the bearer token contains a space, a line break or another character that a header cannot carry")
		}
	}
	return nil
}

// redact hides token in s, for errors that may echo a request.
func redact(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "[secret]")
}

// loadBearers builds the bearer sources of the configuration and reads each
// once, so that a missing variable or file stops the start.
func loadBearers(cfg *config.Config) (map[string]bearerSource, error) {
	out := make(map[string]bearerSource, len(cfg.Callbacks.Clients))
	for name, c := range cfg.Callbacks.Clients {
		if c.BearerTokenEnv == "" && c.BearerTokenFile == "" {
			continue
		}
		src := newBearerSource(c)
		if _, err := src.read(); err != nil {
			return nil, fmt.Errorf("callbacks.clients.%s: %w", name, err)
		}
		out[name] = src
	}
	return out, nil
}

// UnknownClients returns the names in callbacks.clients that match no API
// client, for example a typo. Their settings are then never used.
func (d *Dispatcher) UnknownClients(ctx context.Context) ([]string, error) {
	cs, err := d.st.Clients(ctx)
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(cs))
	for _, c := range cs {
		known[c.Name] = true
	}
	var out []string
	for name := range d.cfg.Callbacks.Clients {
		if !known[name] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}
