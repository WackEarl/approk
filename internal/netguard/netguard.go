// Package netguard makes outbound HTTP requests to addresses that the
// operator did not configure (callback and push endpoints) safe against
// server-side request forgery: every dialed address is checked after DNS
// resolution, proxies are ignored and redirects are never followed.
package netguard

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var cgnat = mustCIDR("100.64.0.0/10")

// IPv6 ranges that carry an IPv4 address: a NAT64 gateway or a 6to4 relay
// forwards a packet to that address, so it is checked as the IPv4 address.
var (
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// reserved lists ranges that are not part of the public internet and have no
// use as a callback or push target: the local-use NAT64 prefix (it embeds
// the address in a way that depends on the prefix length), Teredo, site-local
// IPv6, the IETF protocol assignments, the benchmarking range and the
// reserved class E block (which includes the broadcast address).
var reserved = []netip.Prefix{
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// canonical returns the address that a packet to ip finally reaches: the
// IPv4 form of an IPv4-mapped address, and the embedded IPv4 address of a
// NAT64 or 6to4 address, so that the IPv4 rules apply to them as well.
func canonical(ip net.IP) net.IP {
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return ip
	}
	b := addr.As16()
	switch {
	case nat64.Contains(addr):
		return net.IP(b[12:16])
	case sixToFour.Contains(addr):
		return net.IP(b[2:6])
	}
	return ip
}

func isReserved(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	for _, p := range reserved {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// CheckIP enforces the rules for one resolved address: no unspecified,
// multicast or link-local addresses (this covers cloud metadata), no
// reserved ranges, loopback only when allowed, and with plainHTTP only
// private (LAN or CGNAT) addresses. A NAT64 or 6to4 address is judged by the
// IPv4 address it embeds.
func CheckIP(ip net.IP, plainHTTP, allowLoopback bool) error {
	ip = canonical(ip)
	switch {
	case ip.IsLoopback():
		if !allowLoopback {
			return fmt.Errorf("target %s is a loopback address", ip)
		}
		return nil
	case ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		return fmt.Errorf("target %s is not allowed", ip)
	case ip.To4() != nil && ip[0] == 0, isReserved(ip):
		return fmt.Errorf("target %s is not allowed", ip)
	}
	if plainHTTP && !ip.IsPrivate() && !cgnat.Contains(ip) {
		return fmt.Errorf("plain http is only allowed to private addresses, not %s", ip)
	}
	return nil
}

// CheckPublicIP allows only addresses on the public internet: everything
// CheckIP refuses, plus loopback, private (RFC 1918, unique local) and
// CGNAT addresses.
func CheckPublicIP(ip net.IP) error {
	ip = canonical(ip)
	if err := CheckIP(ip, false, false); err != nil {
		return err
	}
	if ip.IsPrivate() || cgnat.Contains(ip) {
		return fmt.Errorf("target %s is not a public address", ip)
	}
	return nil
}

// NewHTTPClient returns a client that checks every dialed address (also
// after DNS resolution, so rebinding cannot bypass it), ignores proxy
// settings and never follows redirects.
func NewHTTPClient(timeout time.Duration, plainHTTP, allowLoopback bool) *http.Client {
	return newClient(timeout, func(ip net.IP) error { return CheckIP(ip, plainHTTP, allowLoopback) })
}

// NewPublicHTTPClient is like NewHTTPClient but only reaches public
// addresses, for endpoints that users choose (Web Push).
func NewPublicHTTPClient(timeout time.Duration) *http.Client {
	return newClient(timeout, CheckPublicIP)
}

func newClient(timeout time.Duration, check func(net.IP) error) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("unexpected address %q", address)
			}
			return check(ip)
		},
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          4,
			IdleConnTimeout:       30 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
