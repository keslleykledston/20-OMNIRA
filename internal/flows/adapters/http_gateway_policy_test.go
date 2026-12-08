package adapters

import (
	"net"
	"net/netip"
	"testing"

	"github.com/google/uuid"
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
