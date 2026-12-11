package adapters_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	channelapplication "github.com/omnira/omnira/internal/channels/application"
	channelmeta "github.com/omnira/omnira/internal/channels/meta"
	channelports "github.com/omnira/omnira/internal/channels/ports"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	toolconnectors "github.com/omnira/omnira/internal/tool/connectors"
)

// CP.09 R9 (regression): POST /channels/connections/{id}/test read the credential, probed the CRM/ERP (or Meta) and recorded the verdict in ONE request
// transaction that stayed open during the probe. It now reads in a short session, probes with no connection and records in a new short session, and the
// verdict only lands on a connection that is still as it was read (a Meta credential replaced meanwhile is never overwritten with the old one).

// blockingProbe is a CRM that answers /api/users (the K3G probe's ping) only when released.
type blockingProbe struct {
	srv     *httptest.Server
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	rel     sync.Once
}

func newBlockingProbe(t *testing.T) *blockingProbe {
	t.Helper()
	b := &blockingProbe{entered: make(chan struct{}), release: make(chan struct{})}
	b.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b.once.Do(func() { close(b.entered) })
		<-b.release
		_ = json.NewEncoder(rw).Encode(map[string]any{"users": []any{}, "total": 0})
	}))
	t.Cleanup(b.srv.Close)
	t.Cleanup(b.letGo)
	return b
}

func (b *blockingProbe) letGo() { b.rel.Do(func() { close(b.release) }) }

// metaProbe stands for the Graph API probe: blocks until released, answers a fixed number.
type metaProbe struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	rel     sync.Once
	seen    chan string
}

func (m *metaProbe) letGo() { m.rel.Do(func() { close(m.release) }) }

func (m *metaProbe) Probe(ctx context.Context, token, phoneID, wabaID string) (channelapplication.MetaAccountInfo, error) {
	m.once.Do(func() { close(m.entered) })
	<-m.release
	return channelapplication.MetaAccountInfo{DisplayPhoneNumber: "+55 11 90000-0000", VerifiedName: "Acme", QualityRating: "GREEN", Status: "CONNECTED"}, nil
}

type r9Channels struct {
	r      *r9Reads
	h      http.Handler
	admin  uuid.UUID
	creds  channelports.CredentialStore
	meta   *metaProbe
	erp    *blockingProbe
	erpID  uuid.UUID
	metaID uuid.UUID
}

func newR9Channels(t *testing.T) *r9Channels {
	t.Helper()
	w, appName := r9World(t)
	erp := newBlockingProbe(t)
	meta := &metaProbe{entered: make(chan struct{}), release: make(chan struct{}), seen: make(chan string, 4)}
	t.Cleanup(meta.letGo)

	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	creds := channeladapters.NewPostgresCredentialStore(w.app, cipher)
	conns := channeladapters.NewPostgresChannelConnectionRepository(w.app)
	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	audit := channeladapters.NewChannelAuditRecorder(auditadapters.NewPostgresAuditEventRepository(w.app))
	registry := channelapplication.NewMapProviderRegistry()
	management := channelapplication.NewConnectionManagementService(registry, perms)
	metaDesc := channelmeta.Descriptor(true, "")
	w.must(registry.RegisterDescriptor(metaDesc, nil))
	management.Register(metaDesc.ID, channelapplication.NewMetaConnectionService(metaDesc, conns, creds, perms, audit, meta, "https://example.invalid"))
	erpDesc := toolconnectors.K3GCRMDescriptor(true, "")
	w.must(registry.RegisterDescriptor(erpDesc, nil))
	management.Register(erpDesc.ID, channelapplication.NewERPConnectionService(erpDesc, conns, creds, perms, audit, toolconnectors.K3GCRMProbe{Net: w.testCRMNet()}))

	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	h := channeladapters.NewManagementHandler(management).WithShortSessions(w.app)
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/tenants/{tenant_id}/channels/connections/{connection_id}/test", who(session(http.HandlerFunc(h.TestConnection))))

	// the ERP connection of A points at the blocking CRM
	erpConn := uuid.New()
	w.exec(`INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id, status, capabilities)
	        VALUES($1,$2,'erp','k3g_crm','official',$3,'pending','[]')`, erpConn, w.tenant["A"], "erp-"+erpConn.String())
	ref, err := channeladapters.NewPostgresCredentialStore(w.owner, cipher).Store(w.ctx, erpConn, channelports.Credential{Fields: map[string]string{"base_url": erp.srv.URL, "token": erpToken}})
	w.must(err)
	w.exec(`UPDATE channel_connections SET secret_ref = $2 WHERE id = $1`, erpConn, ref)
	// the Meta number of A, with a stored token
	metaConn := uuid.New()
	phone := "9" + strings.ReplaceAll(uuid.NewString(), "-", "")[:14] // the number is unique across the database
	w.exec(`INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id, external_account_id, status, capabilities)
	        VALUES($1,$2,'whatsapp',$3,'official',$4,'109876543210987','pending','[]')`, metaConn, w.tenant["A"], metaDesc.ID, phone)
	mref, err := channeladapters.NewPostgresCredentialStore(w.owner, cipher).Store(w.ctx, metaConn, channelports.Credential{Fields: map[string]string{
		"access_token": "token-OLD-aaaaaaaaaaaaaaaaaaaa", "app_secret": "secret-aaaaaaaaaaaaaaaa", "verify_token": "omn-x", "phone_number_id": phone, "waba_id": "109876543210987"}})
	w.must(err)
	w.exec(`UPDATE channel_connections SET secret_ref = $2 WHERE id = $1`, metaConn, mref)

	admin := w.tenantMember("A", "tenant_admin", "active")
	r := &r9Reads{w: w, appName: appName, entered: make(chan struct{}), release: make(chan struct{})}
	r.call = func(method, path string, user uuid.UUID, acting string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(""))
		req.Header.Set("X-Test-User", user.String())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	t.Cleanup(r.letGo)
	return &r9Channels{r: r, h: mux, admin: admin, creds: channeladapters.NewPostgresCredentialStore(w.owner, cipher), meta: meta, erp: erp, erpID: erpConn, metaID: metaConn}
}

func (c *r9Channels) path(conn uuid.UUID) string {
	return "/api/v1/tenants/" + c.r.w.tenant["A"].String() + "/channels/connections/" + conn.String() + "/test"
}

func (c *r9Channels) status(conn uuid.UUID) string {
	return c.r.w.ownerOne(`SELECT status FROM channel_connections WHERE id = $1`, conn)
}

func (c *r9Channels) wait(t *testing.T, ch chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(15 * time.Second):
		t.Fatal("the probe was never reached")
	}
}

func TestR9ERPTestConnectionHoldsNoConnectionWhileTheCRMIsProbed(t *testing.T) {
	c := newR9Channels(t)
	done := c.r.request("POST", c.path(c.erpID), c.admin, "")
	c.wait(t, c.erp.entered)
	c.r.during(t)
	if got := c.status(c.erpID); got != "pending" {
		t.Fatalf("the verdict was written before the probe answered: %s", got)
	}
	c.erp.letGo()
	if a := c.r.answer(t, done); a.code != 200 {
		t.Fatalf("test: %d %s", a.code, a.body)
	}
	if got := c.status(c.erpID); got != "active" {
		t.Fatalf("status after a successful probe = %s", got)
	}
	if n := c.r.w.count(`SELECT count(*) FROM audit_events WHERE action = 'channel.connection_tested' AND resource_id = $1::text`, c.erpID.String()); n != 1 {
		t.Fatalf("audit events = %d, want 1", n)
	}
}

func TestR9ERPTestConnectionRecordsNothingWhenAccessIsLostOrTheConnectionChanged(t *testing.T) {
	t.Run("member revoked during the probe", func(t *testing.T) {
		c := newR9Channels(t)
		done := c.r.request("POST", c.path(c.erpID), c.admin, "")
		c.wait(t, c.erp.entered)
		c.r.during(t)
		c.r.w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, c.r.w.tenant["A"], c.admin)
		c.erp.letGo()
		if a := c.r.answer(t, done); a.code != 403 && a.code != 404 {
			t.Fatalf("revoked during the probe: %d %s", a.code, a.body)
		}
		if got := c.status(c.erpID); got != "pending" {
			t.Fatalf("a revoked member's test recorded %s", got)
		}
	})
	t.Run("connection changed during the probe", func(t *testing.T) {
		c := newR9Channels(t)
		done := c.r.request("POST", c.path(c.erpID), c.admin, "")
		c.wait(t, c.erp.entered)
		c.r.w.exec(`UPDATE channel_connections SET status = 'disconnected', updated_at = now() WHERE id = $1`, c.erpID)
		c.erp.letGo()
		if a := c.r.answer(t, done); a.code != 409 {
			t.Fatalf("changed during the probe: %d %s, want 409", a.code, a.body)
		}
		if got := c.status(c.erpID); got != "disconnected" {
			t.Fatalf("the stale verdict overwrote the newer status: %s", got)
		}
	})
	t.Run("Tenant A/B: B's admin cannot test A's connection", func(t *testing.T) {
		c := newR9Channels(t)
		adminB := c.r.w.tenantMember("B", "tenant_admin", "active")
		path := "/api/v1/tenants/" + c.r.w.tenant["B"].String() + "/channels/connections/" + c.erpID.String() + "/test"
		if code, b := c.r.call("POST", path, adminB, ""); code != 404 {
			t.Fatalf("B's admin on A's connection: %d %s, want 404", code, b)
		}
		if got := c.status(c.erpID); got != "pending" {
			t.Fatalf("status = %s", got)
		}
	})
}

func TestR9MetaTestConnectionDoesNotOverwriteACredentialReplacedDuringTheProbe(t *testing.T) {
	t.Run("unchanged credential: facts recorded, nothing held during the probe", func(t *testing.T) {
		c := newR9Channels(t)
		done := c.r.request("POST", c.path(c.metaID), c.admin, "")
		c.wait(t, c.meta.entered)
		c.r.during(t)
		c.meta.letGo()
		if a := c.r.answer(t, done); a.code != 200 {
			t.Fatalf("meta test: %d %s", a.code, a.body)
		}
		cred, err := c.creds.Resolve(c.r.w.ctx, c.r.w.ownerOne(`SELECT secret_ref::text FROM channel_connections WHERE id = $1`, c.metaID))
		c.r.w.must(err)
		if cred.Fields["verified_name"] != "Acme" || cred.Fields["access_token"] != "token-OLD-aaaaaaaaaaaaaaaaaaaa" {
			t.Fatalf("credential after the test: %v", cred.Fields)
		}
		if got := c.status(c.metaID); got != "active" {
			t.Fatalf("status = %s", got)
		}
	})
	t.Run("token replaced while Meta was being asked: the new token survives", func(t *testing.T) {
		c := newR9Channels(t)
		done := c.r.request("POST", c.path(c.metaID), c.admin, "")
		c.wait(t, c.meta.entered)
		ref := c.r.w.ownerOne(`SELECT secret_ref::text FROM channel_connections WHERE id = $1`, c.metaID)
		old, err := c.creds.Resolve(c.r.w.ctx, ref)
		c.r.w.must(err)
		old.Fields["access_token"] = "token-NEW-bbbbbbbbbbbbbbbbbbbb"
		c.r.w.must(c.creds.Rotate(c.r.w.ctx, ref, old))
		c.meta.letGo()
		c.r.answer(t, done)
		cred, err := c.creds.Resolve(c.r.w.ctx, ref)
		c.r.w.must(err)
		if cred.Fields["access_token"] != "token-NEW-bbbbbbbbbbbbbbbbbbbb" {
			t.Fatalf("the test overwrote the newer token with the old one: %q", cred.Fields["access_token"])
		}
	})
}
