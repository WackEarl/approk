// Package ticket reads the ticket of a request: the ID of a ticket in the
// tracker of the configuration (tickets.base_url), an absolute https URL, or
// any other text. Every form is accepted and stored as it was sent; only the
// first two can be a link.
package ticket

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"github.com/WackEarl/approk/internal/action"
)

// idRE has no character that could leave the path of the base URL (dot,
// slash, percent sign) or start another part of the URL.
var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// IsID reports whether s is a ticket ID such as 888 or ABC-12.
func IsID(s string) bool { return idRE.MatchString(s) }

// Normalize returns the form of a ticket that is stored: without the spaces
// around it, and an ID without the # in front of it. Other text stays as it is.
func Normalize(s string) string {
	s = strings.TrimSpace(s)
	if id, ok := strings.CutPrefix(s, "#"); ok && IsID(id) {
		return id
	}
	return s
}

// ParseURL returns s as a URL when it can be a link: it starts with https://,
// has a host, and has no user info, no space and no invisible character. The
// value is not trusted, so everything else is text.
func ParseURL(s string) (*url.URL, bool) {
	if !strings.HasPrefix(s, "https://") || strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || action.IsShownAsCode(r)
	}) {
		return nil, false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return nil, false
	}
	return u, true
}

// Link returns the address of a stored ticket: an https URL as it is, an ID
// below base, and "" for other text and for an ID without a base.
func Link(base, stored string) string {
	if _, ok := ParseURL(stored); ok {
		return stored
	}
	if base != "" && IsID(stored) {
		return base + stored
	}
	return ""
}

// Forms returns the stored values that name the same ticket as s: with a base
// an ID is also the URL base + ID, and the other way round. Everything else is
// only itself.
func Forms(base, s string) []string {
	n := Normalize(s)
	if n == "" {
		return []string{s} // spaces only: no stored ticket is that, so it finds nothing
	}
	if base == "" {
		return []string{n}
	}
	if IsID(n) {
		return []string{n, base + n}
	}
	if id, ok := strings.CutPrefix(n, base); ok && IsID(id) {
		return []string{n, id}
	}
	return []string{n}
}

// Base checks the base URL of the configuration and returns it with a slash at
// the end, so that an ID can be appended. An empty one stays empty.
func Base(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if _, ok := ParseURL(s); !ok || strings.ContainsAny(s, "?#") {
		return "", errors.New("must be an absolute https:// URL without user info, query, fragment, spaces and invisible characters")
	}
	if !strings.HasSuffix(s, "/") {
		s += "/"
	}
	return s, nil
}
