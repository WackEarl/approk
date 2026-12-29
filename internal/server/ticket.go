package server

import (
	"strings"

	"github.com/WackEarl/approk/internal/ticket"
)

// ticketTextRunes cuts the visible text of a ticket URL on the page of a
// decision.
const ticketTextRunes = 48

// ticketView is a ticket as the pages show it (template "ticket"). Without
// Href it is text.
type ticketView struct {
	Href, Text string
}

// ticketProp is the schema of a ticket, the same in every MCP tool that takes
// one. It does not name the base URL.
func (s *Server) ticketProp() obj {
	if s.cfg.Tickets.BaseURL == "" {
		return str("optional; an absolute https:// URL (the page links it), a ticket ID, for example 888, or other text, shown without a link")
	}
	return str("optional; ticket ID, for example 888 (the page links it), or an absolute https:// URL; other text is shown without a link")
}

// newTicketView is the one place that decides what the page of an approval, a
// run and a decision shows for a stored ticket; nil without a ticket. The value
// is not trusted: only an https URL and an ID below tickets.base_url are links
// (ticket.Link), and a URL is never shown as an ID, so a link to another place
// cannot pass for a ticket number. short shows a URL as host and
// path, or all of it when the host has no dot.
func (s *Server) newTicketView(stored string, short bool) *ticketView {
	if stored == "" {
		return nil
	}
	v := &ticketView{Href: ticket.Link(s.cfg.Tickets.BaseURL, stored), Text: stored}
	if u, ok := ticket.ParseURL(stored); ok && short {
		if strings.Contains(strings.TrimRight(u.Hostname(), "."), ".") {
			v.Text = u.Hostname() + u.EscapedPath()
		}
		if r := []rune(v.Text); len(r) > ticketTextRunes {
			v.Text = string(r[:ticketTextRunes-1]) + "…"
		}
	}
	return v
}
