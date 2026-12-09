package connectors

import (
	"net"

	"context"
	"github.com/omnira/omnira/internal/external/netpolicy"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// Codex review (HIGH): the K3G connectors send the tenant's Bearer token to whatever base_url is stored. Without an explicit, policy-built client
// (the resolver's CRMNet), a connector must refuse to send the token to a loopback/private/metadata address, to plain http, or along a redirect.

func tokenSink(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			hits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ticket":{"id":"1","status":"1"},"users":[],"companies":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestK3GConnectorsNeverSendTheTokenToALoopbackOrPlainHTTPAddressByDefault(t *testing.T) {
	var hits atomic.Int32
	srv := tokenSink(t, &hits) // http://127.0.0.1:<port>
	if tk, err := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: srv.URL, Token: "secret"}); err == nil {
		_, _ = tk.GetTicket(context.Background(), "1")
	}
	if c, err := NewK3GCRMClient(K3GCRMConfig{BaseURL: srv.URL, Token: "secret"}); err == nil {
		_ = c.Ping(context.Background())
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the token reached a loopback http address %d times", n)
	}
}

func TestK3GConnectorsRefuseMetadataAndPrivateLiterals(t *testing.T) {
	for _, base := range []string{"https://169.254.169.254", "https://127.0.0.1", "https://10.0.0.5", "https://[::1]", "https://localhost", "http://crm.example.com"} {
		if _, err := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: base, Token: "secret"}); err == nil {
			t.Errorf("ticketing accepted %s", base)
		}
		if _, err := NewK3GCRMClient(K3GCRMConfig{BaseURL: base, Token: "secret"}); err == nil {
			t.Errorf("crm client accepted %s", base)
		}
	}
}

// A redirect is never followed with the token, even when the caller built a permissive client (the policy client never follows; this pins that the
// connector does not either when handed a plain client by a test).
func TestK3GRedirectIsNeverFollowedWithTheToken(t *testing.T) {
	var hits atomic.Int32
	target := tokenSink(t, &hits)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(redirector.Close)
	net := CRMNet{AllowHTTP: true, AnyPort: true, Private: map[string][]string{"tenant-a": {"127.0.0.1/32"}}}
	client, err := net.Client("tenant-a", 0)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: redirector.URL, Token: "secret", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tk.GetTicket(context.Background(), "1"); err == nil {
		t.Error("a redirect answer was taken as the ticket")
	}
	c, err := NewK3GCRMClient(K3GCRMConfig{BaseURL: redirector.URL, Token: "secret", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Ping(context.Background()); err == nil {
		t.Error("a redirect answer was taken as a successful ping")
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the token followed the redirect %d times", n)
	}
}

// testCRMClient is what the connector tests hand the connectors to talk to a local httptest server (the policy is tested above, not in every test).
var testCRMClient = &http.Client{}

func TestCRMNetReleasesAPrivateDestinationOnlyForTheTenantTheOperatorNamed(t *testing.T) {
	n := CRMNet{Private: map[string][]string{"tenant-a": {"10.20.0.0/16"}}}
	if err := n.ValidateBaseURL("tenant-a", "https://10.20.1.5"); err != nil {
		t.Errorf("released for tenant-a: %v", err)
	}
	for _, c := range []struct{ tenant, url string }{
		{"tenant-b", "https://10.20.1.5"},       // another tenant: not released
		{"tenant-a", "https://10.30.0.1"},       // outside the release
		{"tenant-a", "https://169.254.169.254"}, // metadata, never
		{"tenant-a", "https://127.0.0.1"},       // loopback
		{"tenant-a", "http://10.20.1.5"},        // plain http without AllowHTTP
		{"tenant-a", "https://10.20.1.5:6379"},  // a port outside the policy
		{"tenant-a", "https://user:pw@crm.example.com"},
		{"tenant-a", "https://crm.internal"},
	} {
		if err := n.ValidateBaseURL(c.tenant, c.url); err == nil {
			t.Errorf("%s accepted %s", c.tenant, c.url)
		}
	}
	if err := n.ValidateBaseURL("tenant-a", "https://api.k3gsolutions.com.br"); err != nil {
		t.Errorf("a public https name: %v", err)
	}
}

// A public-looking name that resolves to a private address is refused at the connection, and the token is never sent.
func TestCRMNetRefusesANameThatResolvesPrivatelyWithoutSendingTheToken(t *testing.T) {
	var hits atomic.Int32
	sink := tokenSink(t, &hits)
	n := CRMNet{AllowHTTP: true, AnyPort: true, Resolve: func(string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil }}
	base := "http://crm.example.com:" + netpolicy.PortOf(sink.URL)
	if err := n.ValidateBaseURL("tenant-a", base); err != nil {
		t.Fatalf("a name passes the save-time check (it is checked at every connection): %v", err)
	}
	client, _ := n.Client("tenant-a", 0)
	tk, err := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: base, Token: "secret", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tk.GetTicket(context.Background(), "1"); err == nil {
		t.Fatal("a name resolving to loopback was called")
	}
	if hits.Load() != 0 {
		t.Fatal("the token reached the private address")
	}
}

func TestParseCRMPrivateAllow(t *testing.T) {
	got, err := ParseCRMPrivateAllow("t1=10.0.0.0/8, t2=192.168.1.0/24;t1=172.16.0.0/12")
	if err != nil || len(got["t1"]) != 2 || len(got["t2"]) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"t1", "t1=", "=10.0.0.0/8", "t1=not-a-cidr"} {
		if _, err := ParseCRMPrivateAllow(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got, err := ParseCRMPrivateAllow(""); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
}

// Codex review round 2 (HIGH): the policy knows the environment; plain http is refused in staging/production even if asked for.
func TestCRMNetRefusesPlainHTTPInProduction(t *testing.T) {
	t.Setenv("OMNIRA_CRM_ALLOW_HTTP", "true")
	for _, env := range []string{"production", "staging"} {
		if n, err := NewCRMNet(env, true, ""); err == nil && n.AllowHTTP {
			t.Errorf("%s: plain http allowed", env)
		}
	}
	if n, err := NewCRMNet("development", true, ""); err != nil || !n.AllowHTTP {
		t.Errorf("development: %+v %v", n, err)
	}
}
