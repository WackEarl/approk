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
