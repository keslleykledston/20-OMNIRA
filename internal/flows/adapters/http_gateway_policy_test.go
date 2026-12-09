package adapters

import (
	"net"
	"net/netip"
	"testing"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/flows/domain"
)

// ADR-0019 addendum: the address policy of one HTTP node call (no database, no network).

func TestHTTPGatewayAddressPolicy(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	g := NewHTTPGateway(nil, nil, HTTPGatewayOptions{Private: map[uuid.UUID][]netip.Prefix{a: {netip.MustParsePrefix("10.20.0.0/24")}}})
	cases := []struct {
		name   string
		tenant uuid.UUID
		secret bool // http + credential
		ip     string
		want   bool
	}{
		{"public", a, false, "93.184.216.34", true},
		{"public v6", a, false, "2606:4700:4700::1111", true},
		{"loopback", a, false, "127.0.0.1", false},
		{"loopback v6", a, false, "::1", false},
		{"mapped loopback", a, false, "::ffff:127.0.0.1", false},
		{"metadata", a, false, "169.254.169.254", false},
		{"link-local v6", a, false, "fe80::1", false},
		{"cgnat", a, false, "100.64.1.1", false},
		{"ula", a, false, "fd00::5", false},
		{"multicast", a, false, "224.0.0.1", false},
		{"private not opened", a, false, "10.30.0.5", false},
		{"private opened for A", a, false, "10.20.0.5", true},
		{"private opened for A, mapped", a, false, "::ffff:10.20.0.5", true},
		{"A's opening is not B's", b, false, "10.20.0.5", false},
		{"credential in clear to the internet", a, true, "93.184.216.34", false},
		{"credential in clear to A's opened LAN", a, true, "10.20.0.5", true},
	}
	for _, c := range cases {
		if got := g.allow(c.tenant, c.secret)(net.ParseIP(c.ip)); got != c.want {
			t.Errorf("%s (%s): got %v want %v", c.name, c.ip, got, c.want)
		}
	}
}

func TestParsePrivateAllow(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	got, err := ParsePrivateAllow(a.String() + "=10.20.0.0/24, " + a.String() + "=192.168.10.5;" + b.String() + "=172.16.5.0/24")
	if err != nil || len(got[a]) != 2 || len(got[b]) != 1 {
		t.Fatalf("got %v err %v", got, err)
	}
	if got, err := ParsePrivateAllow(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"10.0.0.0/24", "not-a-uuid=10.0.0.0/24", a.String() + "=127.0.0.1/32", a.String() + "=169.254.169.254/32", a.String() + "=10.0.0.0/8",
		a.String() + "=8.8.8.0/24", uuid.Nil.String() + "=10.0.0.0/24"} {
		if _, err := ParsePrivateAllow(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

// RC1 safe defaults: a gateway built with NO options (what the worker builds when the operator opened nothing) blocks every private,
// loopback, link-local, metadata and IPv6 transition destination, and carries the conventional limits. Pinned so loosening one is a
// visible test change.
func TestHTTPGatewayDefaultsBlockEveryPrivateDestinationAndKeepConventionalLimits(t *testing.T) {
	g := NewHTTPGateway(nil, nil, HTTPGatewayOptions{})
	tenant := uuid.New()
	for _, ip := range []string{"127.0.0.1", "::1", "169.254.169.254", "169.254.170.2", "fe80::1", "100.100.100.200", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"100.64.0.1", "fc00::1", "fd00:ec2::254", "0.0.0.0", "224.0.0.1", "2002:7f00:1::1", "2002:a9fe:a9fe::1", "2001:0:4136:e378::1", "64:ff9b::7f00:1",
		"::ffff:10.0.0.1", "::ffff:169.254.169.254"} {
		if g.allow(tenant, false)(net.ParseIP(ip)) {
			t.Errorf("%s must be blocked by default", ip)
		}
	}
	if !g.allow(tenant, false)(net.ParseIP("93.184.216.34")) {
		t.Error("a public address stays callable")
	}
	if g.opt.PerMinute != 60 || DefaultHTTPCallsPerMinute != 60 {
		t.Errorf("per-minute default = %d", g.opt.PerMinute)
	}
	if len(g.opt.Private) != 0 {
		t.Error("no private range is opened by default")
	}
	for _, p := range []string{"80", "443", "8080", "8443"} {
		if !g.opt.Ports[p] {
			t.Errorf("port %s must be allowed", p)
		}
	}
	for _, p := range []string{"22", "25", "3306", "5432", "6379", "9200"} {
		if g.opt.Ports[p] {
			t.Errorf("port %s must not be allowed", p)
		}
	}
	if domain.DefaultHTTPTimeoutSeconds != 5 || domain.MaxHTTPTimeoutSeconds != 15 || domain.MaxHTTPResponseBytes != 256<<10 || domain.MaxHTTPCallsPerRun != 10 {
		t.Errorf("limits changed: timeout %d/%d s, response %d B, calls per run %d", domain.DefaultHTTPTimeoutSeconds, domain.MaxHTTPTimeoutSeconds, domain.MaxHTTPResponseBytes, domain.MaxHTTPCallsPerRun)
	}
	// a zero or negative operator value falls back to the default instead of "unlimited"
	if NewHTTPGateway(nil, nil, HTTPGatewayOptions{PerMinute: -5}).opt.PerMinute != 60 {
		t.Error("a non-positive per-minute value must fall back to 60")
	}
}
