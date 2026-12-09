package connectors

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/omnira/omnira/internal/external/netpolicy"
)

// ErrCRMAddressNotAllowed: the CRM base_url is not an address the platform sends a tenant's token to (plain http, loopback, private, link-local,
// cloud metadata, a port outside the policy). The token is never sent.
var ErrCRMAddressNotAllowed = errors.New("crm: base_url is not an allowed destination")

// CRMNet is the network policy of the K3G CRM connectors (Codex review HIGH, docs/architecture/K3G-CRM-INTEGRATION.md §4.5). It reuses
// internal/external/netpolicy (the webhooks' client, ADR-0048 H4): the host is resolved and the connection goes to the address that was checked,
// redirects are never followed, no proxy. Production = the zero value plus the operator's private releases.
type CRMNet struct {
	// Private: per tenant (its id as text), the private CIDRs the OPERATOR released for that tenant's CRM (OMNIRA_CRM_PRIVATE_ALLOW). Nothing else private.
	Private map[string][]string
	// AllowHTTP: plain http accepted. Development and tests only (OMNIRA_CRM_ALLOW_HTTP=true); never in production.
	AllowHTTP bool
	// AnyPort: any port accepted (tests with an ephemeral port). Production: netpolicy.AllowedPorts (443, 8443).
	AnyPort bool
	// Resolve overrides DNS (tests). Default: the system resolver.
	Resolve func(host string) ([]net.IP, error)
}

// ParseCRMPrivateAllow reads "<tenant>=<cidr>[,<tenant>=<cidr>...]" (the same shape as the flow HTTP node's release list).
func ParseCRMPrivateAllow(s string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, item := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
		tenant, cidr, ok := strings.Cut(item, "=")
		tenant, cidr = strings.TrimSpace(tenant), strings.TrimSpace(cidr)
		if !ok || tenant == "" || cidr == "" {
			return nil, fmt.Errorf("OMNIRA_CRM_PRIVATE_ALLOW: %q is not <tenant>=<cidr>", item)
		}
		if _, err := netip.ParsePrefix(cidr); err != nil {
			return nil, fmt.Errorf("OMNIRA_CRM_PRIVATE_ALLOW: %q: %v", item, err)
		}
		out[tenant] = append(out[tenant], cidr)
	}
	return out, nil
}

// NewCRMNet builds the policy from the process configuration (config.Config: Env, CRMAllowHTTP, CRMPrivateAllow). Plain http is refused outright in
// staging/production (config.Validate refuses to start with it too; this is the second barrier).
func NewCRMNet(env string, allowHTTP bool, privateAllow string) (CRMNet, error) {
	if allowHTTP && (env == "staging" || env == "production") {
		return CRMNet{}, fmt.Errorf("OMNIRA_CRM_ALLOW_HTTP=true is forbidden in %s", env)
	}
	private, err := ParseCRMPrivateAllow(privateAllow)
	if err != nil {
		return CRMNet{}, err
	}
	return CRMNet{Private: private, AllowHTTP: allowHTTP}, nil
}

func (n CRMNet) released(tenant string, ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	for _, c := range n.Private[tenant] {
		if p, err := netip.ParsePrefix(c); err == nil && p.Contains(addr) {
			return true
		}
	}
	return false
}

func (n CRMNet) allow(tenant string) func(net.IP) bool {
	return func(ip net.IP) bool { return !netpolicy.BlockedIP(ip) || n.released(tenant, ip) }
}

// ValidateBaseURL is the check made when the credential is saved and every time a runtime is built: https (http only with AllowHTTP), no user info, an
// allowed port, and an IP literal or a local name only when that tenant's release covers it. A host name is checked again at every connection.
func (n CRMNet) ValidateBaseURL(tenant, raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: not an absolute URL", ErrCRMAddressNotAllowed)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !n.AllowHTTP {
			return fmt.Errorf("%w: https is required", ErrCRMAddressNotAllowed)
		}
	default:
		return fmt.Errorf("%w: https is required", ErrCRMAddressNotAllowed)
	}
	if port := u.Port(); port != "" && !n.AnyPort && !netpolicy.AllowedPorts[port] {
		return fmt.Errorf("%w: port %s", ErrCRMAddressNotAllowed, port)
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		if !n.allow(tenant)(ip) {
			return fmt.Errorf("%w: address not allowed", ErrCRMAddressNotAllowed)
		}
		return nil
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("%w: local name", ErrCRMAddressNotAllowed)
	}
	return nil
}

// Client is the HTTP client of one tenant's CRM: the netpolicy client with that tenant's releases. The base_url must have passed ValidateBaseURL.
func (n CRMNet) Client(tenant string, timeout time.Duration) (*http.Client, error) {
	o := netpolicy.Options{Allow: n.allow(tenant), Timeout: timeout}
	o.AnyPort = n.AnyPort
	if n.Resolve != nil {
		resolve := n.Resolve
		o.Resolve = func(_ context.Context, host string) ([]net.IP, error) { return resolve(host) }
	}
	return netpolicy.NewClient(o), nil
}

// crmHTTPClient: the caller's policy client, or the strict production policy (no tenant releases) after validating base_url against it. Either way
// redirects are never followed: a client handed in is copied with CheckRedirect forced off, so the token never travels along a 3xx.
func crmHTTPClient(base string, given *http.Client, timeout time.Duration) (*http.Client, error) {
	if given == nil {
		strict := CRMNet{}
		if err := strict.ValidateBaseURL("", base); err != nil {
			return nil, err
		}
		return strict.Client("", timeout)
	}
	c := *given
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if c.Timeout == 0 {
		c.Timeout = timeout
	}
	return &c, nil
}
