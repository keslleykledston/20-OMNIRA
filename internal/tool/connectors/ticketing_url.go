package connectors

import (
	"net/url"
	"strings"
)

// TicketURLBuilder is the optional capability "open in the ERP": the provider's own page of one ticket, built from configuration the tenant already holds
// (never a secret, never a token, never a query). ok=false when the connector cannot say (no web address configured): the caller then offers no link.
type TicketURLBuilder interface {
	TicketURL(externalTicketID string) (string, bool)
}

// ValidWebURL cleans the optional public web address of the provider's interface: absolute http(s), a host, no credentials, no query, no fragment. "" when it is
// not usable (the connector then builds no URL).
func ValidWebURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return strings.TrimRight(u.String(), "/")
}

// WithWebURL sets the public web address the connector builds ticket pages from (see ValidWebURL; an unusable value leaves it unset).
func (c *K3GTicketingConnector) WithWebURL(raw string) *K3GTicketingConnector {
	c.webURL = ValidWebURL(raw)
	return c
}

// TicketURL implements TicketURLBuilder: <web address>/support/tickets/<id>. The path is the one the CRM's own attachment links use; NOT VERIFIED against the
// real CRM interface, which is why nothing is built unless the tenant configured the address.
func (c *K3GTicketingConnector) TicketURL(externalTicketID string) (string, bool) {
	id := strings.TrimSpace(externalTicketID)
	if c.webURL == "" || id == "" {
		return "", false
	}
	return c.webURL + "/support/tickets/" + url.PathEscape(id), true
}

var _ TicketURLBuilder = (*K3GTicketingConnector)(nil)
