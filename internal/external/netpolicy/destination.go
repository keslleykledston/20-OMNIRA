package netpolicy

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

// Destinations of the Flow Builder HTTP node (ADR-0019 addendum). Same protections as the webhook client (NewClient: address checked at
// connection time, no redirects, no proxy), with two differences: plain http is allowed (some ERPs have no TLS) and an OPERATOR may open
// specific private ranges for ONE tenant (an ERP in the customer's network). Loopback, link-local (cloud metadata), multicast and the
// reserved ranges are never openable.

// DestinationPorts are the only ports a flow may call.
var DestinationPorts = map[string]bool{"80": true, "443": true, "8080": true, "8443": true}

// exceptablePrefixes: the only blocked ranges an operator may open for a tenant.
var exceptablePrefixes = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("fc00::/7"),
}

// metadataAddrs sit INSIDE exceptable ranges and are cloud metadata services: never openable.
var metadataAddrs = []netip.Prefix{
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud metadata (inside CGNAT)
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IMDS over IPv6 (inside ULA)
}

func toAddr(ip net.IP) (netip.Addr, bool) {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// PrivateExceptable says whether ip is in a private range an operator may open for a tenant (never loopback, link-local, metadata...).
func PrivateExceptable(ip net.IP) bool {
	a, ok := toAddr(ip)
	if !ok {
		return false
	}
	for _, m := range metadataAddrs {
		if m.Contains(a) {
			return false
		}
	}
	for _, p := range exceptablePrefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ParsePrivateCIDR reads one operator entry ("10.20.0.0/24", or a single address). It must lie entirely inside an exceptable range,
// contain no metadata address and be no wider than /16 (IPv4) or /48 (IPv6): opening "all of 10/8" would open the platform's own network.
func ParsePrivateCIDR(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	var p netip.Prefix
	var err error
	if strings.Contains(s, "/") {
		p, err = netip.ParsePrefix(s)
	} else {
		var a netip.Addr
		if a, err = netip.ParseAddr(s); err == nil {
			p = netip.PrefixFrom(a, a.BitLen())
		}
	}
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("netpolicy: %q is not a CIDR", s)
	}
	p = p.Masked()
	min := 16
	if p.Addr().Is6() {
		min = 48
	}
	if p.Bits() < min {
		return netip.Prefix{}, fmt.Errorf("netpolicy: %q is too wide (at least /%d)", s, min)
	}
	inside := false
	for _, e := range exceptablePrefixes {
		if e.Bits() <= p.Bits() && e.Contains(p.Addr()) {
			inside = true
		}
	}
	if !inside {
		return netip.Prefix{}, fmt.Errorf("netpolicy: %q is not inside a private range that may be opened", s)
	}
	for _, m := range metadataAddrs {
		if p.Overlaps(m) {
			return netip.Prefix{}, fmt.Errorf("netpolicy: %q contains a cloud metadata address", s)
		}
	}
	return p, nil
}

// numericLabel: a label some resolvers read as part of an IPv4 address (decimal, octal, hex).
var numericLabel = regexp.MustCompile(`^(0[xX][0-9a-fA-F]*|[0-9]+)$`)

// ErrBadDestination: the base URL of a flow destination is not acceptable.
var ErrBadDestination = errors.New("netpolicy: the destination URL is not acceptable")

// ValidateDestinationURL is the check made when an administrator saves a destination: http or https, a host name or an IP literal that
// is not hard-blocked, an allowed port, no credentials, no query, no fragment. A private literal passes here: whether it may really be
// called is decided at every connection (the operator's exceptions for that tenant). It is NOT the protection against rebinding.
func ValidateDestinationURL(raw string) error {
	return ValidateDestinationURLPorts(raw, DestinationPorts)
}

// ValidateDestinationURLPorts is ValidateDestinationURL with another port list (tests use the httptest port).
func ValidateDestinationURLPorts(raw string, ports map[string]bool) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.Opaque != "" || len(raw) > 500 {
		return ErrBadDestination
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, " \t\r\n%") {
		return ErrBadDestination
	}
	if port := u.Port(); port != "" && !ports[port] {
		return fmt.Errorf("%w: port %s is not allowed", ErrBadDestination, port)
	}
	if ip := net.ParseIP(host); ip != nil {
		if BlockedIP(ip) && !PrivateExceptable(ip) {
			return ErrBlockedAddress
		}
		return nil
	}
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".internal") || strings.HasSuffix(lower, ".local") {
		return ErrBlockedAddress
	}
	labels := strings.Split(lower, ".")
	if numericLabel.MatchString(labels[len(labels)-1]) {
		return fmt.Errorf("%w: %q looks like an IP address in a non-standard form", ErrBadDestination, host)
	}
	return nil
}
