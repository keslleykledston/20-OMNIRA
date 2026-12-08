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
