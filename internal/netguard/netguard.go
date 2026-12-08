// Package netguard makes outbound HTTP requests to addresses that the
// operator did not configure (callback and push endpoints) safe against
// server-side request forgery: every dialed address is checked after DNS
// resolution, proxies are ignored and redirects are never followed.
package netguard

import (
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"
)

var cgnat = mustCIDR("100.64.0.0/10")

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// CheckIP enforces the rules for one resolved address: no unspecified,
// multicast or link-local addresses (this covers cloud metadata), loopback
// only when allowed, and with plainHTTP only private (LAN or CGNAT)
// addresses.
func CheckIP(ip net.IP, plainHTTP, allowLoopback bool) error {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	switch {
	case ip.IsLoopback():
		if !allowLoopback {
			return fmt.Errorf("target %s is a loopback address", ip)
		}
		return nil
	case ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		return fmt.Errorf("target %s is not allowed", ip)
	case ip.To4() != nil && ip[0] == 0:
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
			if v4 := ip.To4(); v4 != nil {
				ip = v4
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
