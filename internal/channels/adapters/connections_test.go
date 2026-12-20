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
	"github.com/jackc/pgx/v5/pgxpool"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	"github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/channels/application"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	"github.com/omnira/omnira/internal/testhelpers"
)

type fakeSessions struct {
	mu      sync.Mutex
	status  ports.SessionStatus
	err     error
	calls   []string
	baseURL string
	account string // the number the provider says is paired; "" = the default below
}

func (f *fakeSessions) rec(c string) { f.calls = append(f.calls, c) }
func (f *fakeSessions) Status(context.Context, domain.ChannelConnection) (ports.SessionStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, f.err
}
func (f *fakeSessions) Create(_ context.Context, _ domain.ChannelConnection, base string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec("create")
	f.baseURL = base
	f.status = ports.SessionStopped
	return f.err
}
func (f *fakeSessions) Start(context.Context, domain.ChannelConnection) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec("start")
	f.status = ports.SessionNeedsQR
	return f.err
}
func (f *fakeSessions) Stop(context.Context, domain.ChannelConnection) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec("stop")
	f.status = ports.SessionStopped
	return f.err
}
func (f *fakeSessions) QR(context.Context, domain.ChannelConnection) (ports.QRImage, error) {
	return ports.QRImage{MIMEType: "image/png", Data: "QRDATA"}, nil
}
func (f *fakeSessions) Account(context.Context, domain.ChannelConnection) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.account != "" {
		return f.account, nil
	}
	return "5511988887777", nil
}
func (f *fakeSessions) pair(account string) {
	f.mu.Lock()
	f.account, f.status = account, ports.SessionWorking
	f.mu.Unlock()
}
func (f *fakeSessions) Delete(context.Context, domain.ChannelConnection) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rec("delete")
	if f.err == nil {
		f.status = ports.SessionMissing
	}
	return f.err
}
func (f *fakeSessions) set(s ports.SessionStatus, err error) {
	f.mu.Lock()
	f.status, f.err = s, err
	f.mu.Unlock()
}
func (f *fakeSessions) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

type connEnv struct {
	t                                            *testing.T
	seed, app                                    *pgxpool.Pool
	mux                                          *http.ServeMux
	fake                                         *fakeSessions
	store                                        ports.CredentialStore
	tenantA, tenantB                             uuid.UUID
	adminA, adminB, supervisorA, agentA, revoked uuid.UUID
}

func newConnEnv(t *testing.T, publicURL string) *connEnv {
	t.Helper()
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	seed, err := pgxpool.New(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	e := &connEnv{t: t, seed: seed, app: app, fake: &fakeSessions{status: ports.SessionMissing}, tenantA: uuid.New(), tenantB: uuid.New()}
	users := []*uuid.UUID{&e.adminA, &e.adminB, &e.supervisorA, &e.agentA, &e.revoked}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := seed.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, u := range users {
		*u = uuid.New()
		exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, *u, *u, u.String()+"@invalid")
	}
	for _, tn := range []uuid.UUID{e.tenantA, e.tenantB} {
		exec(`INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, tn, tn.String())
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = seed.Exec(bg, `DELETE FROM tenants WHERE id IN ($1,$2)`, e.tenantA, e.tenantB)
		for _, u := range users {
			_, _ = seed.Exec(bg, `DELETE FROM users WHERE id=$1`, *u)
		}
		seed.Close()
		app.Close()
	})
	role := func(key string) (id uuid.UUID) {
		if err := seed.QueryRow(ctx, `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL`, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return
	}
	member := func(tn, u uuid.UUID, r, status string) {
		exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,$4)`, tn, u, role(r), status)
	}
	member(e.tenantA, e.adminA, "tenant_admin", "active")
	member(e.tenantA, e.supervisorA, "tenant_supervisor", "active")
	member(e.tenantA, e.agentA, "tenant_agent", "active")
	member(e.tenantA, e.revoked, "tenant_admin", "revoked")
	member(e.tenantB, e.adminB, "tenant_admin", "active")

	cipher, err := channelcrypto.NewAESGCM([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	e.store = adapters.NewPostgresCredentialStore(app, cipher)
	svc := application.NewWahaConnectionService(adapters.NewPostgresChannelConnectionRepository(app), e.store, e.fake,
		adapters.NewPostgresPermissionChecker(app), adapters.NewChannelAuditRecorder(auditadapters.NewPostgresAuditEventRepository(app)), publicURL)
	h := adapters.NewConnectionHandler(svc)
	registry := application.NewMapProviderRegistry()
	if err := registry.RegisterDescriptor(ports.ProviderDescriptor{
		ID: domain.ProviderWAHA, Name: "WhatsApp (não oficial)", Channel: domain.ChannelWhatsApp,
		Kind: domain.ProviderKindUnofficial, ConnectMethod: ports.ConnectMethodQRSession, Enabled: true,
		Capabilities: []domain.Capability{domain.CapabilityText, domain.CapabilityDeliveryStatus, domain.CapabilityQRPairing},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterDescriptor(ports.ProviderDescriptor{
		ID: domain.ProviderMetaCloud, Name: "WhatsApp · Meta Cloud", Channel: domain.ChannelWhatsApp,
		Kind: domain.ProviderKindOfficial, ConnectMethod: ports.ConnectMethodCredentials, Enabled: false,
		UnavailableReason: "I2",
	}, nil); err != nil {
		t.Fatal(err)
	}
	management := application.NewConnectionManagementService(registry, adapters.NewPostgresPermissionChecker(app))
	management.Register(domain.ProviderWAHA, svc)
	mh := adapters.NewManagementHandler(management)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(app), tenancyadapters.NewPostgresTenantRepository(app))
	mw := tenancyadapters.AuthorizationMiddleware(app, authz)
	base := "/api/v1/tenants/{tenant_id}/channels/waha/connections"
	e.mux = http.NewServeMux()
	e.mux.Handle("POST "+base, mw(http.HandlerFunc(h.Create)))
	e.mux.Handle("GET "+base, mw(http.HandlerFunc(h.List)))
	e.mux.Handle("GET "+base+"/{connection_id}", mw(http.HandlerFunc(h.Get)))
	e.mux.Handle("POST "+base+"/{connection_id}/session/start", mw(http.HandlerFunc(h.StartSession)))
	e.mux.Handle("POST "+base+"/{connection_id}/session/stop", mw(http.HandlerFunc(h.StopSession)))
	e.mux.Handle("GET "+base+"/{connection_id}/qr", mw(http.HandlerFunc(h.QR)))
	generic := "/api/v1/tenants/{tenant_id}/channels/connections"
	e.mux.Handle("GET /api/v1/tenants/{tenant_id}/channels/providers", mw(http.HandlerFunc(mh.Providers)))
	e.mux.Handle("POST "+generic, mw(http.HandlerFunc(mh.Create)))
	e.mux.Handle("GET "+generic, mw(http.HandlerFunc(mh.List)))
	e.mux.Handle("GET "+generic+"/{connection_id}", mw(http.HandlerFunc(mh.Get)))
	e.mux.Handle("POST "+generic+"/{connection_id}/session/start", mw(http.HandlerFunc(mh.StartSession)))
	e.mux.Handle("POST "+generic+"/{connection_id}/session/stop", mw(http.HandlerFunc(mh.StopSession)))
	e.mux.Handle("GET "+generic+"/{connection_id}/qr", mw(http.HandlerFunc(mh.QR)))
	e.mux.Handle("DELETE "+generic+"/{connection_id}", mw(http.HandlerFunc(mh.Remove)))
	e.mux.Handle("PATCH "+generic+"/{connection_id}", mw(http.HandlerFunc(mh.Rename)))
	return e
}

type cres struct {
	code int
	body string
	m    map[string]any
}

func (e *connEnv) do(user, tenant uuid.UUID, method, path, body string) cres {
	return e.doAt(user, method, "/api/v1/tenants/"+tenant.String()+"/channels/waha/connections"+path, body)
}

func (e *connEnv) doAt(user uuid.UUID, method, path, body string) cres {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: user, Subject: user.String()}))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	r := cres{code: rec.Code, body: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &r.m)
	return r
}

func TestProviderCatalogAndGenericWahaAlias(t *testing.T) {
	e := newConnEnv(t, "https://omnira.example.com")
	root := "/api/v1/tenants/" + e.tenantA.String() + "/channels"

	catalog := e.doAt(e.adminA, "GET", root+"/providers", "")
	code(t, catalog, 200, "provider catalog")
	items, ok := catalog.m["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("catalog: %s", catalog.body)
	}
	if strings.Contains(catalog.body, "do-not-store") || strings.Contains(catalog.body, "webhook_hmac_key") {
		t.Fatalf("catalog leaked credential material: %s", catalog.body)
	}
	code(t, e.doAt(e.supervisorA, "GET", root+"/providers", ""), 403, "catalog RBAC")
	code(t, e.doAt(e.supervisorA, "POST", root+"/connections", `{"provider":"waha","risk_acknowledged":true}`), 403, "generic create RBAC")

	created := e.doAt(e.adminA, "POST", root+"/connections", `{"provider":"waha","risk_acknowledged":true}`)
	code(t, created, 201, "generic create")
	id := created.m["id"].(string)
	legacy := e.do(e.adminA, e.tenantA, "GET", "/"+id, "")
	code(t, legacy, 200, "legacy alias sees generic connection")
	if legacy.m["id"] != created.m["id"] {
		t.Fatalf("alias mismatch: generic=%s legacy=%s", created.body, legacy.body)
	}
	disabled := e.doAt(e.adminA, "POST", root+"/connections", `{"provider":"meta_cloud","inputs":{"access_token":"do-not-store"}}`)
	code(t, disabled, 503, "disabled provider")
	if strings.Contains(disabled.body, "do-not-store") {
		t.Fatalf("write-only input leaked in error response: %s", disabled.body)
	}
	if n := e.count(`SELECT count(*) FROM channel_connections WHERE tenant_id=$1`, e.tenantA); n != 1 {
		t.Fatalf("disabled provider persisted a row: %d", n)
	}
	rootB := "/api/v1/tenants/" + e.tenantB.String() + "/channels"
	createdB := e.doAt(e.adminB, "POST", rootB+"/connections", `{"provider":"waha","risk_acknowledged":true}`)
	code(t, createdB, 201, "tenant B generic create")
	foreignID := createdB.m["id"].(string)
	notFound := e.doAt(e.adminA, "GET", root+"/connections/"+uuid.NewString(), "")
	foreign := e.doAt(e.adminA, "GET", root+"/connections/"+foreignID, "")
	if foreign.code != 404 || foreign.body != notFound.body {
		t.Fatalf("generic cross-tenant oracle: foreign=%d %q missing=%d %q", foreign.code, foreign.body, notFound.code, notFound.body)
	}
}

func (e *connEnv) count(sql string, args ...any) (n int) {
	if err := e.seed.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return
}

func code(t *testing.T, r cres, want int, msg string) {
	t.Helper()
	if r.code != want {
		t.Fatalf("%s: code=%d body=%q want %d", msg, r.code, r.body, want)
	}
}

func TestWahaConnectionLifecycle(t *testing.T) {
	e := newConnEnv(t, "https://omnira.example.com/")
	code(t, e.do(e.adminA, e.tenantA, "POST", "", `{}`), 422, "create without risk ack")
	code(t, e.do(e.adminA, e.tenantA, "POST", "", `{"risk_acknowledged":false}`), 422, "create with false ack")
	r := e.do(e.adminA, e.tenantA, "POST", "", `{"risk_acknowledged":true,"tenant_id":"`+e.tenantB.String()+`"}`)
	code(t, r, 201, "create")
	id := r.m["id"].(string)
	if r.m["provider"] != "waha" || r.m["provider_kind"] != "unofficial" || r.m["status"] != "pending" || r.m["risk_acknowledged_at"] == nil {
		t.Fatalf("view: %v", r.m)
	}
	for _, leaked := range []string{"secret_ref", "hmac", "webhook_hmac_key"} {
		if strings.Contains(r.body, leaked) {
			t.Fatalf("response leaks %q: %s", leaked, r.body)
		}
	}
	// Persistence: tenant from the token (not the forged body), risk ack by the actor, encrypted key.
	if n := e.count(`SELECT count(*) FROM channel_connections WHERE id=$1 AND tenant_id=$2 AND provider='waha' AND provider_kind='unofficial' AND status='pending' AND risk_acknowledged_by=$3 AND provider_session_ref='omnira_'||id::text AND secret_ref IS NOT NULL`, id, e.tenantA, e.adminA); n != 1 {
		t.Fatalf("connection row mismatch (%d)", n)
	}
	var secretRef string
	if err := e.seed.QueryRow(context.Background(), `SELECT secret_ref::text FROM channel_connections WHERE id=$1`, id).Scan(&secretRef); err != nil {
		t.Fatal(err)
	}
	var cipherBytes []byte
	if err := e.seed.QueryRow(context.Background(), `SELECT ciphertext FROM channel_credentials WHERE id=$1`, secretRef).Scan(&cipherBytes); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cipherBytes), "webhook_hmac_key") {
		t.Fatal("credential stored in plaintext")
	}
	err := platformdb.WithTenantSession(context.Background(), e.app, e.adminA, false, func(sc context.Context) error {
		cred, err := e.store.Resolve(sc, secretRef)
		if err != nil {
			return err
		}
		if len(cred.Fields["webhook_hmac_key"]) != 64 {
			t.Fatalf("hmac key not generated (len=%d)", len(cred.Fields["webhook_hmac_key"]))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='channel.connection_created' AND resource_id=$2 AND actor_id=$3`, e.tenantA, id, e.adminA); n != 1 {
		t.Fatalf("creation audit=%d", n)
	}

	// Start: session missing -> create with this connection's public base + start; needs QR.
	r = e.do(e.adminA, e.tenantA, "POST", "/"+id+"/session/start", "")
	code(t, r, 200, "start")
	if e.fake.called() != "create,start" || e.fake.baseURL != "https://omnira.example.com" {
		t.Fatalf("calls=%s base=%q", e.fake.called(), e.fake.baseURL)
	}
	if r.m["status"] != "pending" || r.m["session_status"] != "needs_qr" {
		t.Fatalf("after start: %v", r.m)
	}
	r = e.do(e.adminA, e.tenantA, "GET", "/"+id+"/qr", "")
	code(t, r, 200, "qr")
	if r.m["data"] != "QRDATA" {
		t.Fatalf("qr: %v", r.m)
	}
	// Paired: status refresh activates the connection and records the account.
	e.fake.set(ports.SessionWorking, nil)
	r = e.do(e.adminA, e.tenantA, "GET", "/"+id, "")
	code(t, r, 200, "get working")
	if r.m["status"] != "active" || r.m["external_account_id"] != "5511988887777" {
		t.Fatalf("working: %v", r.m)
	}
	// PILOT.4C: checked_at proves this was a live read, not a cached value.
	if checkedAt, _ := r.m["checked_at"].(string); checkedAt == "" {
		t.Fatalf("working: missing checked_at: %v", r.m)
	} else if parsed, err := time.Parse(time.RFC3339, checkedAt); err != nil || time.Since(parsed) > 10*time.Second {
		t.Fatalf("working: checked_at not a fresh RFC3339 timestamp: %q (err=%v)", checkedAt, err)
	}
	if n := e.count(`SELECT count(*) FROM channel_connections WHERE id=$1 AND status='active' AND external_account_id='5511988887777'`, id); n != 1 {
		t.Fatal("status/account not persisted")
	}
	code(t, e.do(e.adminA, e.tenantA, "GET", "/"+id+"/qr", ""), 409, "qr when working")
	// Idempotent start while working: nothing re-created/started.
	before := e.fake.called()
	code(t, e.do(e.adminA, e.tenantA, "POST", "/"+id+"/session/start", ""), 200, "start again")
	if e.fake.called() != before {
		t.Fatalf("idempotent start touched provider: %s -> %s", before, e.fake.called())
	}
	// Stop.
	r = e.do(e.adminA, e.tenantA, "POST", "/"+id+"/session/stop", "")
	code(t, r, 200, "stop")
	if r.m["status"] != "disconnected" {
		t.Fatalf("stop: %v", r.m)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE resource_id=$1 AND action IN ('channel.session_started','channel.session_stopped')`, id); n != 3 {
		t.Fatalf("session audits=%d, want 3", n)
	}
	r = e.do(e.adminA, e.tenantA, "GET", "", "")
	code(t, r, 200, "list")
	if items, _ := r.m["items"].([]any); len(items) != 1 {
		t.Fatalf("list: %s", r.body)
	}
}

func TestWahaConnectionRBACAndIsolation(t *testing.T) {
	e := newConnEnv(t, "https://omnira.example.com")
	id := e.do(e.adminA, e.tenantA, "POST", "", `{"risk_acknowledged":true}`).m["id"].(string)
	idB := e.do(e.adminB, e.tenantB, "POST", "", `{"risk_acknowledged":true}`).m["id"].(string)

	// Only channel.manage (tenant_admin) may operate connections.
	for name, u := range map[string]uuid.UUID{"supervisor": e.supervisorA, "agent": e.agentA} {
		for _, c := range []struct{ m, p string }{{"POST", ""}, {"GET", ""}, {"GET", "/" + id}, {"POST", "/" + id + "/session/start"}, {"POST", "/" + id + "/session/stop"}, {"GET", "/" + id + "/qr"}} {
			code(t, e.do(u, e.tenantA, c.m, c.p, `{"risk_acknowledged":true}`), 403, name+" "+c.m+" "+c.p)
		}
	}
	if n := e.count(`SELECT count(*) FROM channel_connections WHERE tenant_id=$1`, e.tenantA); n != 1 {
		t.Fatalf("forbidden create still inserted rows: %d", n)
	}
	// Revoked membership / foreign tenant path: tenant invisible.
	code(t, e.do(e.revoked, e.tenantA, "GET", "/"+id, ""), 404, "revoked admin")
	code(t, e.do(e.adminA, e.tenantB, "GET", "/"+idB, ""), 404, "A admin on B path")
	// Knowing another tenant's connection UUID is useless (no enumeration oracle).
	a := e.do(e.adminA, e.tenantA, "GET", "/"+idB, "")
	b := e.do(e.adminA, e.tenantA, "GET", "/"+uuid.NewString(), "")
	if a.code != 404 || b.code != 404 || a.body != b.body {
		t.Fatalf("oracle: %d %q vs %d %q", a.code, a.body, b.code, b.body)
	}
	for _, c := range []struct{ m, p string }{{"POST", "/" + idB + "/session/start"}, {"POST", "/" + idB + "/session/stop"}, {"GET", "/" + idB + "/qr"}} {
		code(t, e.do(e.adminA, e.tenantA, c.m, c.p, ""), 404, "cross-tenant "+c.m+" "+c.p)
	}
	if e.fake.called() != "" {
		t.Fatalf("cross-tenant/forbidden calls reached the provider: %s", e.fake.called())
	}
	// Lists never include the other tenant.
	r := e.do(e.adminA, e.tenantA, "GET", "", "")
	if items, _ := r.m["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != id {
		t.Fatalf("list leaks: %s", r.body)
	}
}

func TestWahaConnectionProviderErrorsAndConfig(t *testing.T) {
	e := newConnEnv(t, "")
	id := e.do(e.adminA, e.tenantA, "POST", "", `{"risk_acknowledged":true}`).m["id"].(string)
	// Missing public URL: cannot register the webhook, provider untouched.
	code(t, e.do(e.adminA, e.tenantA, "POST", "/"+id+"/session/start", ""), 503, "no public url")
	if e.fake.called() != "" {
		t.Fatal("provider called without a webhook URL")
	}
	e2 := newConnEnv(t, "https://x.example")
	id2 := e2.do(e2.adminA, e2.tenantA, "POST", "", `{"risk_acknowledged":true}`).m["id"].(string)
	e2.fake.set(ports.SessionMissing, ports.ErrTransient)
	code(t, e2.do(e2.adminA, e2.tenantA, "POST", "/"+id2+"/session/start", ""), 502, "transient provider error")
	e2.fake.set(ports.SessionMissing, ports.ErrAuthentication)
	code(t, e2.do(e2.adminA, e2.tenantA, "GET", "/"+id2, ""), 502, "provider auth error")
}

// PILOT.4C: "provider reachable, session not WORKING" must be distinguished
// from "provider unreachable" — the former is a truthful HTTP 200 with a
// degraded semantic status (session_status + checked_at), never an error;
// the latter (proven above) is a real HTTP error (502/503), never silently
// reported as if the provider had answered.
func TestWahaConnectionDegradedSessionIsHTTP200NotAnError(t *testing.T) {
	e := newConnEnv(t, "https://omnira.example.com")
	id := e.do(e.adminA, e.tenantA, "POST", "", `{"risk_acknowledged":true}`).m["id"].(string)

	e.fake.set(ports.SessionFailed, nil)
	r := e.do(e.adminA, e.tenantA, "GET", "/"+id, "")
	code(t, r, 200, "get failed session")
	if r.m["status"] != "failed" || r.m["session_status"] != "failed" {
		t.Fatalf("degraded (failed) session not mapped truthfully: %v", r.m)
	}
	if checkedAt, _ := r.m["checked_at"].(string); checkedAt == "" {
		t.Fatalf("degraded session missing checked_at: %v", r.m)
	}

	e.fake.set(ports.SessionStopped, nil)
	r = e.do(e.adminA, e.tenantA, "GET", "/"+id, "")
	code(t, r, 200, "get stopped session")
	if r.m["status"] != "disconnected" || r.m["session_status"] != "stopped" {
		t.Fatalf("degraded (stopped) session not mapped truthfully: %v", r.m)
	}
}

// ADR-0063: removing a connection deletes the provider session and leaves the row "revoked" (the history points at it). Only who may
// manage channels of THAT company can do it; another company gets the same answer as for an id that does not exist.
func TestRemoveConnection(t *testing.T) {
	e := newConnEnv(t, "https://omnira.example.com")
	root := "/api/v1/tenants/" + e.tenantA.String() + "/channels/connections"
	rootB := "/api/v1/tenants/" + e.tenantB.String() + "/channels/connections"

	created := e.doAt(e.adminA, "POST", root, `{"provider":"waha","risk_acknowledged":true}`)
	code(t, created, 201, "create")
	id := created.m["id"].(string)
	code(t, e.doAt(e.adminA, "POST", root+"/"+id+"/session/start", ""), 200, "start")
	createdB := e.doAt(e.adminB, "POST", rootB, `{"provider":"waha","risk_acknowledged":true}`)
	code(t, createdB, 201, "tenant B create")
	idB := createdB.m["id"].(string)

	status := func(conn string) (s string) {
		t.Helper()
		if err := e.seed.QueryRow(context.Background(), `SELECT status FROM channel_connections WHERE id=$1`, conn).Scan(&s); err != nil {
			t.Fatalf("status of %s: %v", conn, err)
		}
		return
	}
	deletes := func() int { return strings.Count(e.fake.called(), "delete") }

	// who may not manage channels of tenant A: a role without channel.manage is refused; someone who is not (or no longer) a member
	// does not even see the company
	for name, c := range map[string]struct {
		user uuid.UUID
		want int
	}{"supervisor": {e.supervisorA, 403}, "agent": {e.agentA, 403}, "revoked membership": {e.revoked, 404}, "admin of another company": {e.adminB, 404}} {
		if r := e.doAt(c.user, "DELETE", root+"/"+id, ""); r.code != c.want {
			t.Fatalf("%s removing a connection of tenant A: %d %s (want %d)", name, r.code, r.body, c.want)
		}
	}
	// tenant A reaching for tenant B's connection through its own URL: indistinguishable from an unknown id, and B's row is untouched
	missing := e.doAt(e.adminA, "DELETE", root+"/"+uuid.NewString(), "")
	foreign := e.doAt(e.adminA, "DELETE", root+"/"+idB, "")
	if foreign.code != 404 || foreign.body != missing.body {
		t.Fatalf("cross-tenant oracle: foreign=%d %q missing=%d %q", foreign.code, foreign.body, missing.code, missing.body)
	}
	if deletes() != 0 || status(id) == "revoked" || status(idB) == "revoked" {
		t.Fatalf("a refused removal changed something: provider calls=%q A=%s B=%s", e.fake.called(), status(id), status(idB))
	}

	// the provider cannot be reached: nothing changes, the operator may try again
	e.fake.set(ports.SessionNeedsQR, ports.ErrTransient)
	code(t, e.doAt(e.adminA, "DELETE", root+"/"+id, ""), 502, "provider unavailable")
	if status(id) == "revoked" {
		t.Fatal("connection revoked although the provider session was not deleted")
	}
	e.fake.set(ports.SessionNeedsQR, nil)

	removed := e.doAt(e.adminA, "DELETE", root+"/"+id, "")
	code(t, removed, 204, "remove")
	if removed.body != "" {
		t.Fatalf("204 with a body: %q", removed.body)
	}
	if got := status(id); got != "revoked" {
		t.Fatalf("status after removal: %s", got)
	}
	if n := deletes(); n != 2 { // the refused attempt above reached the provider too
		t.Fatalf("provider delete calls: %d (%s)", n, e.fake.called())
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='channel.connection_removed' AND resource_id=$2 AND actor_id=$3`, e.tenantA, id, e.adminA); n != 1 {
		t.Fatalf("audit of the removal: %d", n)
	}

	// final: not readable, not listed, not startable; removing again is the same answer and does not call the provider again
	code(t, e.doAt(e.adminA, "GET", root+"/"+id, ""), 404, "get after removal")
	code(t, e.doAt(e.adminA, "POST", root+"/"+id+"/session/start", ""), 404, "start after removal")
	code(t, e.doAt(e.adminA, "GET", root+"/"+id+"/qr", ""), 404, "qr after removal")
	code(t, e.do(e.adminA, e.tenantA, "GET", "/"+id, ""), 404, "legacy get after removal")
	for _, list := range []cres{e.doAt(e.adminA, "GET", root, ""), e.do(e.adminA, e.tenantA, "GET", "", "")} {
		code(t, list, 200, "list")
		if strings.Contains(list.body, id) {
			t.Fatalf("removed connection still listed: %s", list.body)
		}
	}
	code(t, e.doAt(e.adminA, "DELETE", root+"/"+id, ""), 204, "remove again")
	if n := deletes(); n != 2 {
		t.Fatalf("removing again called the provider: %s", e.fake.called())
	}
	if got := status(id); got != "revoked" {
		t.Fatalf("status came back: %s", got)
	}
	// tenant B is as it was
	code(t, e.doAt(e.adminB, "GET", rootB+"/"+idB, ""), 200, "tenant B connection")
}

// ADR-0063: the company names its own connections. Same permission and the same tenant wall as every other management operation.
func TestRenameConnection(t *testing.T) {
	e := newConnEnv(t, "https://omnira.example.com")
	root := "/api/v1/tenants/" + e.tenantA.String() + "/channels/connections"
	rootB := "/api/v1/tenants/" + e.tenantB.String() + "/channels/connections"
	id := e.doAt(e.adminA, "POST", root, `{"provider":"waha","risk_acknowledged":true}`).m["id"].(string)
	idB := e.doAt(e.adminB, "POST", rootB, `{"provider":"waha","risk_acknowledged":true}`).m["id"].(string)
	label := func(conn string) (s string) {
		t.Helper()
		if err := e.seed.QueryRow(context.Background(), `SELECT label FROM channel_connections WHERE id=$1`, conn).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return
	}

	renamed := e.doAt(e.adminA, "PATCH", root+"/"+id, `{"label":"  Suporte   K3G \n"}`)
	code(t, renamed, 200, "rename")
	if renamed.m["label"] != "Suporte K3G" || label(id) != "Suporte K3G" {
		t.Fatalf("label not normalized: response=%s stored=%q", renamed.body, label(id))
	}
	for _, r := range []cres{e.doAt(e.adminA, "GET", root+"/"+id, ""), e.doAt(e.adminA, "GET", root, "")} {
		if !strings.Contains(r.body, `"label":"Suporte K3G"`) {
			t.Fatalf("label missing from a read: %s", r.body)
		}
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='channel.connection_renamed' AND resource_id=$2 AND actor_id=$3`, e.tenantA, id, e.adminA); n != 1 {
		t.Fatalf("audit of the rename: %d", n)
	}

	// refused inputs change nothing
	for name, body := range map[string]string{
		"too long":          `{"label":"` + strings.Repeat("x", 61) + `"}`,
		"control character": `{"label":"a\u0000b"}`,
	} {
		code(t, e.doAt(e.adminA, "PATCH", root+"/"+id, body), 422, name)
	}
	for name, body := range map[string]string{"no label field": `{}`, "not json": `label`, "label is not a string": `{"label":7}`} {
		code(t, e.doAt(e.adminA, "PATCH", root+"/"+id, body), 400, name)
	}
	// who may not, and the other company
	code(t, e.doAt(e.supervisorA, "PATCH", root+"/"+id, `{"label":"x"}`), 403, "supervisor")
	code(t, e.doAt(e.agentA, "PATCH", root+"/"+id, `{"label":"x"}`), 403, "agent")
	code(t, e.doAt(e.revoked, "PATCH", root+"/"+id, `{"label":"x"}`), 404, "revoked membership")
	code(t, e.doAt(e.adminB, "PATCH", root+"/"+id, `{"label":"x"}`), 404, "admin of another company on A's path")
	missing := e.doAt(e.adminA, "PATCH", root+"/"+uuid.NewString(), `{"label":"x"}`)
	foreign := e.doAt(e.adminA, "PATCH", root+"/"+idB, `{"label":"x"}`)
	if foreign.code != 404 || foreign.body != missing.body {
		t.Fatalf("cross-tenant oracle: foreign=%d %q missing=%d %q", foreign.code, foreign.body, missing.code, missing.body)
	}
	if label(id) != "Suporte K3G" || label(idB) != "" {
		t.Fatalf("a refused rename changed a label: A=%q B=%q", label(id), label(idB))
	}

	code(t, e.doAt(e.adminA, "PATCH", root+"/"+id, `{"label":""}`), 200, "clear")
	if label(id) != "" {
		t.Fatalf("label not cleared: %q", label(id))
	}
	// a removed connection is not renamed
	code(t, e.doAt(e.adminA, "DELETE", root+"/"+id, ""), 204, "remove")
	code(t, e.doAt(e.adminA, "PATCH", root+"/"+id, `{"label":"x"}`), 404, "rename after removal")
}

// ADR-0063: the number a connection is first paired with is its identity. Pairing another one stops the session and says why; connecting
// again discards the wrong pairing and asks for a new QR; the right number clears the notice.
func TestNumberMismatchStopsTheSession(t *testing.T) {
	e := newConnEnv(t, "https://omnira.example.com")
	root := "/api/v1/tenants/" + e.tenantA.String() + "/channels/connections"
	id := e.doAt(e.adminA, "POST", root, `{"provider":"waha","risk_acknowledged":true}`).m["id"].(string)
	code(t, e.doAt(e.adminA, "POST", root+"/"+id+"/session/start", ""), 200, "start")
	row := func() (status, account, notice string) {
		t.Helper()
		if err := e.seed.QueryRow(context.Background(), `SELECT status, external_account_id, notice FROM channel_connections WHERE id=$1`, id).Scan(&status, &account, &notice); err != nil {
			t.Fatal(err)
		}
		return
	}

	e.fake.pair("5592911110000")
	first := e.doAt(e.adminA, "GET", root+"/"+id, "")
	code(t, first, 200, "first pairing")
	if s, a, n := row(); s != "active" || a != "5592911110000" || n != "" {
		t.Fatalf("first pairing: status=%s account=%s notice=%q", s, a, n)
	}
	// the same account reported in another shape is the same number
	e.fake.pair("+55 92 91111-0000")
	code(t, e.doAt(e.adminA, "GET", root+"/"+id, ""), 200, "same number, other shape")
	if s, _, n := row(); s != "active" || n != "" {
		t.Fatalf("same number judged different: status=%s notice=%q", s, n)
	}

	stops := strings.Count(e.fake.called(), "stop")
	e.fake.pair("5592922220000")
	wrong := e.doAt(e.adminA, "GET", root+"/"+id, "")
	code(t, wrong, 200, "another number")
	if wrong.m["notice"] != "number_mismatch" || wrong.m["status"] != "disconnected" {
		t.Fatalf("mismatch not reported: %s", wrong.body)
	}
	if s, a, n := row(); s != "disconnected" || a != "5592911110000" || n != "number_mismatch" {
		t.Fatalf("after mismatch: status=%s account=%s notice=%q (the first number must stay)", s, a, n)
	}
	if strings.Count(e.fake.called(), "stop") != stops+1 {
		t.Fatalf("session not stopped: %s", e.fake.called())
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='channel.number_mismatch' AND resource_id=$2`, e.tenantA, id); n != 1 {
		t.Fatalf("audit of the mismatch: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE resource_id=$1 AND metadata::text LIKE '%5592%'`, id); n != 0 {
		t.Fatalf("a phone number reached the audit trail (%d rows)", n)
	}
	// the reason stays while the channel is down
	again := e.doAt(e.adminA, "GET", root+"/"+id, "")
	if again.m["notice"] != "number_mismatch" {
		t.Fatalf("notice lost on the next read: %s", again.body)
	}

	// connecting again: the wrong pairing is discarded and a new one begins
	before := e.fake.called()
	code(t, e.doAt(e.adminA, "POST", root+"/"+id+"/session/start", ""), 200, "connect again")
	if got := strings.TrimPrefix(e.fake.called(), before); got != ",delete,create,start" {
		t.Fatalf("connect again did %q, want delete, create, start", got)
	}
	// the right number: back in use, notice cleared
	e.fake.pair("5592911110000")
	code(t, e.doAt(e.adminA, "GET", root+"/"+id, ""), 200, "right number")
	if s, _, n := row(); s != "active" || n != "" {
		t.Fatalf("right number: status=%s notice=%q", s, n)
	}
}
