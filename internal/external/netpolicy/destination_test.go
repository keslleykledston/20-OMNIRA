package netpolicy_test

import (
	"net"
	"testing"

	"github.com/omnira/omnira/internal/external/netpolicy"
)

// ADR-0019 addendum (HTTP node): the destination an administrator may register and the private ranges an operator may open.

func TestValidateDestinationURL(t *testing.T) {
	good := []string{
		"https://erp.example.com", "https://erp.example.com/api/v1", "http://erp.example.com", "https://erp.example.com:8443/x", "http://erp.example.com:8080",
		"https://8.8.8.8/api", "https://[2606:4700:4700::1111]/x", "https://cafe.de/api",
		// a private literal is accepted at save time: it only works if the operator opened that range for the tenant (checked at every call)
		"https://10.20.0.5/api", "http://192.168.10.5:8080",
	}
	for _, u := range good {
		if err := netpolicy.ValidateDestinationURL(u); err != nil {
			t.Errorf("%s refused: %v", u, err)
		}
	}
	bad := []string{
		"", "ftp://erp.example.com", "file:///etc/passwd", "gopher://x.example.com", "https://", "//erp.example.com", "https://user:pw@erp.example.com",
		"https://erp.example.com/x#f", "https://erp.example.com/x?token=1", "https://erp.example.com:22", "https://erp.example.com:6379", "https://erp.example.com:0",
		"https://localhost", "https://api.localhost", "https://metadata.internal", "https://nas.local", "https://exa mple.com",
		// never, not even with an operator exception: loopback, link-local/cloud metadata, unspecified, multicast
		"https://127.0.0.1", "https://[::1]", "https://169.254.169.254/latest", "https://0.0.0.0", "https://[fe80::1]", "https://224.0.0.1", "https://[::ffff:127.0.0.1]",
		"https://100.100.100.200", "https://[fd00:ec2::254]",
		// IPv4 in decimal / octal / hex / short forms: some resolvers turn them into 127.0.0.1
		"https://2130706433", "https://0177.0.0.1", "https://0x7f.0.0.1", "https://127.1", "https://0x7f000001", "https://017700000001", "https://1.2.3.4.5",
	}
	for _, u := range bad {
		if err := netpolicy.ValidateDestinationURL(u); err == nil {
			t.Errorf("%q must be refused", u)
		}
	}
}

func TestParsePrivateCIDR(t *testing.T) {
	for _, s := range []string{"10.20.0.0/24", "192.168.10.5/32", "172.16.5.0/24", "100.64.10.0/24", "fd12:3456:789a::/48", "10.1.0.0/16", "192.168.10.5"} {
		if _, err := netpolicy.ParsePrivateCIDR(s); err != nil {
			t.Errorf("%s refused: %v", s, err)
		}
	}
	for _, s := range []string{
		"", "garbage", "8.8.8.0/24", "127.0.0.0/8", "127.0.0.1/32", "169.254.169.254/32", "169.254.0.0/16", "0.0.0.0/0", "10.0.0.0/8", "172.16.0.0/12",
		"192.168.0.0/15", "::/0", "fe80::/10", "fc00::/7", "::1/128", "224.0.0.0/4", "100.100.100.200/32", "100.100.0.0/16",
	} {
		if _, err := netpolicy.ParsePrivateCIDR(s); err == nil {
			t.Errorf("%q must be refused", s)
		}
	}
}

func TestPrivateExceptable(t *testing.T) {
	for _, s := range []string{"10.1.2.3", "172.16.0.9", "192.168.1.1", "100.64.0.1", "fd12::1", "::ffff:10.1.2.3"} {
		if !netpolicy.PrivateExceptable(net.ParseIP(s)) {
			t.Errorf("%s is a private range an operator may open", s)
		}
	}
	for _, s := range []string{"127.0.0.1", "::1", "169.254.169.254", "fe80::1", "0.0.0.0", "224.0.0.1", "100.100.100.200", "fd00:ec2::254", "8.8.8.8", "::ffff:127.0.0.1"} {
		if netpolicy.PrivateExceptable(net.ParseIP(s)) {
			t.Errorf("%s must never be openable", s)
		}
	}
}

// IPv6 transition ranges carry an IPv4 address inside (6to4, Teredo, NAT64): a relay could deliver the call to the embedded address
// (127.0.0.1, 10.x, 169.254.169.254...). They are never called, by the webhooks nor by the flows.
func TestIPv6TransitionRangesAreBlocked(t *testing.T) {
	for _, s := range []string{
		"2002:7f00:1::1",                                   // 6to4 of 127.0.0.1
		"2002:a9fe:a9fe::1",                                // 6to4 of 169.254.169.254
		"2002:0a00:0001::",                                 // 6to4 of 10.0.0.1
		"2002:808:808::1",                                  // 6to4 of a public address: still a relay, still refused
		"2001:0:4136:e378::1",                              // Teredo
		"2001:0:0:0:8000:f227:80ff:fffe",                   // Teredo with an obfuscated client address
		"64:ff9b::7f00:1",                                  // NAT64 well-known of 127.0.0.1
		"64:ff9b:1::a00:1",                                 // NAT64 local-use (RFC 8215)
		"::ffff:7f00:1", "::ffff:a9fe:a9fe", "::127.0.0.1", // IPv4-mapped and IPv4-compatible forms
	} {
		ip := net.ParseIP(s)
		if !netpolicy.BlockedIP(ip) {
			t.Errorf("%s must be blocked", s)
		}
		if netpolicy.PrivateExceptable(ip) {
			t.Errorf("%s must never be openable", s)
		}
		if err := netpolicy.ValidateDestinationURL("https://[" + s + "]/x"); err == nil {
			t.Errorf("destination [%s] must be refused", s)
		}
		if err := netpolicy.ValidateURL("https://[" + s + "]/x"); err == nil {
			t.Errorf("webhook [%s] must be refused", s)
		}
	}
	// ordinary global IPv6 stays callable (2001:db8 is documentation and blocked; these are real global ranges)
	for _, s := range []string{"2001:4860:4860::8888", "2606:4700:4700::1111", "2a00:1450:4001::1"} {
		if netpolicy.BlockedIP(net.ParseIP(s)) {
			t.Errorf("%s is global and must be allowed", s)
		}
	}
}
