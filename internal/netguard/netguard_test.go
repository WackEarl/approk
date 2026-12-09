package netguard

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCheckIP(t *testing.T) {
	cases := []struct {
		ip              string
		plain, loopback bool
		ok              bool
	}{
		{"127.0.0.1", false, false, false},
		{"127.0.0.1", false, true, true},
		{"::1", false, false, false},
		{"169.254.169.254", false, false, false},
		{"fe80::1", false, false, false},
		{"0.0.0.0", false, false, false},
		{"224.0.0.1", false, false, false},
		{"8.8.8.8", false, false, true},
		{"8.8.8.8", true, false, false},
		{"172.16.5.5", true, false, true},
		{"10.1.2.3", true, false, true},
		{"100.100.1.1", true, false, true},
		{"fd00::1", true, false, true},
		{"::ffff:169.254.169.254", false, false, false},
	}
	for _, c := range cases {
		if err := CheckIP(net.ParseIP(c.ip), c.plain, c.loopback); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestCheckPublicIP(t *testing.T) {
	for ip, ok := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true,
		"127.0.0.1": false, "::1": false, "10.0.0.1": false, "192.168.1.1": false, "172.16.0.1": false,
		"100.64.0.1": false, "fd00::1": false, "169.254.169.254": false, "0.0.0.0": false,
		"::ffff:192.168.1.1": false,
	} {
		if err := CheckPublicIP(net.ParseIP(ip)); (err == nil) != ok {
			t.Errorf("%s: %v", ip, err)
		}
	}
}

// Review stage 2, B1: IPv6 ranges that a NAT64 gateway or a 6to4 relay
// forwards to an IPv4 address, and reserved ranges, must not count as public.
func TestIPv6TranslationAndReservedRanges(t *testing.T) {
	cases := []struct {
		ip     string
		public bool // allowed by CheckPublicIP
		plain  bool // allowed by CheckIP for plain HTTP
	}{
		// NAT64 (64:ff9b::/96) is judged by the embedded IPv4 address.
		{"64:ff9b::a9fe:a9fe", false, false}, // 169.254.169.254
		{"64:ff9b::c0a8:1", false, true},     // 192.168.0.1
		{"64:ff9b::a00:1", false, true},      // 10.0.0.1
		{"64:ff9b::7f00:1", false, false},    // 127.0.0.1
		{"64:ff9b::808:808", true, false},    // 8.8.8.8
		{"64:ff9b:1::c0a8:1", false, false},  // local-use prefix: not decodable, refused
		// 6to4 (2002::/16).
		{"2002:c0a8:1::1", false, true},     // 192.168.0.1
		{"2002:a9fe:a9fe::1", false, false}, // 169.254.169.254
		{"2002:808:808::1", true, false},    // 8.8.8.8
		// Teredo and site-local IPv6.
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", false, false},
		{"fec0::1", false, false},
		// Reserved IPv4 ranges.
		{"198.18.0.1", false, false},
		{"198.19.255.255", false, false},
		{"240.0.0.1", false, false},
		{"255.255.255.255", false, false},
		{"192.0.0.8", false, false},
		{"::ffff:198.18.0.1", false, false},
		// Neighbours of the reserved ranges stay reachable.
		{"198.17.255.255", true, false},
		{"198.20.0.1", true, false},
		{"239.255.255.255", false, false}, // multicast
		{"192.0.1.1", true, false},
	}
	for _, c := range cases {
		ip := net.ParseIP(c.ip)
		if err := CheckPublicIP(ip); (err == nil) != c.public {
			t.Errorf("CheckPublicIP(%s) = %v, want allowed=%v", c.ip, err, c.public)
		}
		if err := CheckIP(ip, true, false); (err == nil) != c.plain {
			t.Errorf("CheckIP(%s, plain) = %v, want allowed=%v", c.ip, err, c.plain)
		}
	}
	// The loopback switch also applies to an embedded loopback address.
	if err := CheckIP(net.ParseIP("64:ff9b::7f00:1"), false, true); err != nil {
		t.Errorf("an embedded loopback address is allowed when loopback is: %v", err)
	}
}

func TestClients(t *testing.T) {
	redirected := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, "/target", http.StatusFound)
			return
		}
		redirected = true
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if _, err := NewPublicHTTPClient(time.Second).Get(srv.URL); err == nil {
		t.Fatal("the public client must refuse a loopback target")
	}
	if _, err := NewHTTPClient(time.Second, true, false).Get(srv.URL); err == nil {
		t.Fatal("loopback must be refused unless allowed")
	}
	resp, err := NewHTTPClient(time.Second, true, true).Get(srv.URL + "/hop")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || redirected {
		t.Fatalf("redirects must not be followed: %d", resp.StatusCode)
	}
}
