package adapters

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

// A WhatsApp lister / a CRM directory that do not answer until released, counting how often they are asked.
type slowLister struct {
	entered chan struct{}
	release chan struct{}
	groups  []channeldomain.ProviderGroup
	calls   atomic.Int32
	once    sync.Once
}

func newSlowLister(groups ...channeldomain.ProviderGroup) *slowLister {
	return &slowLister{entered: make(chan struct{}, 8), release: make(chan struct{}), groups: groups}
}
func (l *slowLister) free() { l.once.Do(func() { close(l.release) }) }
func (l *slowLister) ListGroups(ctx context.Context, _ channeldomain.ChannelConnection) ([]channeldomain.ProviderGroup, error) {
	l.calls.Add(1)
	l.entered <- struct{}{}
	select {
	case <-l.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return l.groups, nil
}

type slowCompanies struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
	once    sync.Once
}

func newSlowCompanies() *slowCompanies {
	return &slowCompanies{entered: make(chan struct{}, 8), release: make(chan struct{})}
}
func (d *slowCompanies) free() { d.once.Do(func() { close(d.release) }) }
func (d *slowCompanies) ListCompanies(ctx context.Context) ([]ticketsports.Company, error) {
	d.calls.Add(1)
	d.entered <- struct{}{}
	select {
	case <-d.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []ticketsports.Company{{ExternalID: "42", Name: "ACME Telecom", Active: true}}, nil
}

// credResolver reads a row through the request's session (as PostgresCredentialStore.Resolve does) before handing the runtime over.
type credResolver struct {
	conn uuid.UUID
	dir  ticketsports.CompanyDirectory
}

func (r credResolver) Resolve(ctx context.Context, _ uuid.UUID) (*ticketsports.TicketingRuntime, error) {
	var one int
	if err := platformdb.QuerierFromContext(ctx, nil).QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return nil, err
	}
	return &ticketsports.TicketingRuntime{CompanyDirectory: r.dir, ConnectionID: r.conn}, nil
}

type r9Groups struct {
	*env
	pool    *pgxpool.Pool
	appName string
	tenant  uuid.UUID
	conn    channeldomain.ChannelConnection
	admin   uuid.UUID
	lister  *slowLister
	crm     *slowCompanies
	h       *Handler
}

// newR9Groups: a tenant with one WAHA connection and an administrator, a handler over a pool of TWO connections (own application_name) in front
// of a WhatsApp lister and a CRM that wait.
func newR9Groups(t *testing.T) *r9Groups {
	t.Helper()
	e := newEnv(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	name := "r9-groups-" + uuid.NewString()[:8]
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	g := &r9Groups{env: e, pool: pool, appName: name}
	g.tenant, g.conn = e.tenant()
	g.admin = e.member(g.tenant, "tenant_admin", "active")
	g.lister = newSlowLister(channeldomain.ProviderGroup{JID: jid1, Name: "Grupo Um", ParticipantCount: 3})
	g.crm = newSlowCompanies()
	t.Cleanup(g.lister.free) // runs before pool.Close (LIFO): a failed assertion must not leave a handler holding a connection
	t.Cleanup(g.crm.free)
	dir := NewWahaDirectory(channeladapters.NewPostgresChannelConnectionRepository(pool), g.lister)
	g.h = NewHandler(pool, auditadapters.NewPostgresAuditEventRepository(pool), dir).
		WithCompanyDirectoryResolver(credResolver{conn: g.conn.ID, dir: g.crm})
	return g
}

type r9Reply struct {
	code int
	body string
}

func (g *r9Groups) start(ctx context.Context, user, tenant uuid.UUID, method, target, body string, path map[string]string, fn http.HandlerFunc) chan r9Reply {
	out := make(chan r9Reply, 1)
	go func() {
		rec := httptest.NewRecorder()
		_ = platformdb.WithTenantSession(ctx, g.pool, user, false, func(sessionCtx context.Context) error {
			tc, err := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
			if err != nil {
				return err
			}
			req := httptest.NewRequest(method, target, bytes.NewReader([]byte(body))).WithContext(tenancydomain.WithTenantContext(sessionCtx, tc))
			for k, v := range path {
				req.SetPathValue(k, v)
			}
			fn(rec, req)
			return nil
		})
		out <- r9Reply{rec.Code, rec.Body.String()}
	}()
	return out
}

func (g *r9Groups) wait(ch chan r9Reply) r9Reply {
	g.t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(10 * time.Second):
		g.t.Fatal("the request never finished")
		return r9Reply{}
	}
}

func (g *r9Groups) waitEntered(ch chan struct{}, what string) {
	g.t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		g.t.Fatalf("the handler never reached %s", what)
	}
}

func (g *r9Groups) assertNothingHeld() {
	g.t.Helper()
	var idle int
	if err := g.seed.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state LIKE 'idle in transaction%'`, g.appName).Scan(&idle); err != nil {
		g.t.Fatal(err)
	}
	if idle != 0 {
		g.t.Fatalf("%d sessions idle in transaction while the outside call is silent", idle)
	}
	if n := g.pool.Stat().AcquiredConns(); n != 0 {
		g.t.Fatalf("%d pool connections checked out while the outside call is silent", n)
	}
}

// the group row is not locked by anybody: FOR UPDATE NOWAIT from another session succeeds
func (g *r9Groups) assertRowNotLocked(group uuid.UUID) {
	g.t.Helper()
	tx, err := g.seed.Begin(context.Background())
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `SELECT 1 FROM wa_groups WHERE id=$1 FOR UPDATE NOWAIT`, group); err != nil {
		g.t.Fatalf("the group row is locked while the CRM is silent: %v", err)
	}
}

func (g *r9Groups) revoke() {
	g.t.Helper()
	g.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, g.tenant, g.admin)
}

// CP.09 R9 (regression). PUT /groups/{id}/account with a CRM company took FOR UPDATE on the group row and then asked the CRM with the request
// transaction (and the lock) held. Now: the CRM is asked with nothing open and no row locked; the write is a short session after it.
func TestLinkAccountFromTheCRMHoldsNoTransactionAndNoLock(t *testing.T) {
	g := newR9Groups(t)
	grp := g.group(g.tenant, g.conn, jid1, "Grupo 1", true)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodPut, "/", `{"directory_company_id":"42"}`, map[string]string{"group_id": grp.String()}, g.h.LinkAccount)
	g.waitEntered(g.crm.entered, "the CRM")
	g.assertNothingHeld()
	g.assertRowNotLocked(grp)
	g.crm.free()
	if a := g.wait(res); a.code != http.StatusOK {
		t.Fatalf("link = %d %s", a.code, a.body)
	}
	if g.count(`SELECT count(*) FROM wa_groups w JOIN account_external_links l ON l.account_id=w.account_id WHERE w.id=$1 AND l.external_company_id='42'`, grp) != 1 {
		t.Fatal("the group is not linked to the account of the CRM company")
	}
	if g.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='group.account_linked' AND metadata->>'via'='crm_directory'`, g.tenant) != 1 {
		t.Fatal("the link must be audited")
	}
}

func TestAddAdditionalAccountFromTheCRMHoldsNoTransactionAndNoLock(t *testing.T) {
	g := newR9Groups(t)
	grp := g.group(g.tenant, g.conn, jid1, "Grupo 1", true)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodPost, "/", `{"directory_company_id":"42"}`, map[string]string{"group_id": grp.String()}, g.h.AddAdditionalAccount)
	g.waitEntered(g.crm.entered, "the CRM")
	g.assertNothingHeld()
	g.assertRowNotLocked(grp)
	g.crm.free()
	if a := g.wait(res); a.code != http.StatusOK {
		t.Fatalf("add = %d %s", a.code, a.body)
	}
	if g.count(`SELECT count(*) FROM wa_group_additional_accounts WHERE group_id=$1`, grp) != 1 {
		t.Fatal("the additional account was not linked")
	}
}

func TestSetParticipantCompanyFromTheCRMHoldsNoTransaction(t *testing.T) {
	g := newR9Groups(t)
	part := uuid.New()
	g.exec(`INSERT INTO channel_participants(id,tenant_id,channel_connection_id,provider,external_participant_id,display_name) VALUES($1,$2,$3,'waha','555@lid','Cliente')`, part, g.tenant, g.conn.ID)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodPut, "/", `{"directory_company_id":"42"}`, map[string]string{"participant_id": part.String()}, g.h.SetParticipantCompany)
	g.waitEntered(g.crm.entered, "the CRM")
	g.assertNothingHeld()
	g.crm.free()
	if a := g.wait(res); a.code != http.StatusOK {
		t.Fatalf("set = %d %s", a.code, a.body)
	}
	if g.count(`SELECT count(*) FROM channel_participants WHERE id=$1 AND company_account_id IS NOT NULL`, part) != 1 {
		t.Fatal("the participant is not linked to the company")
	}
}

// The administrator loses access while the CRM answers: 403 and nothing is written (no account either).
func TestLinkAccountRevokedDuringTheCRMWaitWritesNothing(t *testing.T) {
	g := newR9Groups(t)
	grp := g.group(g.tenant, g.conn, jid1, "Grupo 1", true)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodPut, "/", `{"directory_company_id":"42"}`, map[string]string{"group_id": grp.String()}, g.h.LinkAccount)
	g.waitEntered(g.crm.entered, "the CRM")
	g.revoke()
	g.crm.free()
	a := g.wait(res)
	if a.code != http.StatusForbidden {
		t.Fatalf("after the revocation = %d %s, want 403", a.code, a.body)
	}
	if g.customerAccountCount(g.tenant) != 0 || g.count(`SELECT count(*) FROM wa_groups WHERE id=$1 AND account_id IS NOT NULL`, grp) != 0 {
		t.Fatal("a revoked administrator changed data")
	}
}

// Tenant A/B: a group of ANOTHER tenant is 404 before the CRM is asked, and nothing is created.
func TestLinkAccountForeignGroupIs404AndAsksNoCRM(t *testing.T) {
	g := newR9Groups(t)
	otherTenant, otherConn := g.env.tenant()
	foreign := g.group(otherTenant, otherConn, jid1, "Do outro", true)
	g.crm.free()
	a := g.wait(g.start(context.Background(), g.admin, g.tenant, http.MethodPut, "/", `{"directory_company_id":"42"}`, map[string]string{"group_id": foreign.String()}, g.h.LinkAccount))
	if a.code != http.StatusNotFound {
		t.Fatalf("foreign group = %d %s, want 404", a.code, a.body)
	}
	if g.crm.calls.Load() != 0 || g.customerAccountCount(g.tenant) != 0 {
		t.Fatalf("a refused request reached the CRM (%d calls) or left an account (%d)", g.crm.calls.Load(), g.customerAccountCount(g.tenant))
	}
}

// The client leaves during the CRM wait: no connection and no lock stay behind, nothing is written.
func TestLinkAccountClientCancelDuringTheCRMWaitHoldsNothing(t *testing.T) {
	g := newR9Groups(t)
	grp := g.group(g.tenant, g.conn, jid1, "Grupo 1", true)
	ctx, cancel := context.WithCancel(context.Background())
	res := g.start(ctx, g.admin, g.tenant, http.MethodPut, "/", `{"directory_company_id":"42"}`, map[string]string{"group_id": grp.String()}, g.h.LinkAccount)
	g.waitEntered(g.crm.entered, "the CRM")
	cancel()
	g.wait(res)
	g.assertNothingHeld()
	g.assertRowNotLocked(grp)
	if g.customerAccountCount(g.tenant) != 0 {
		t.Fatal("a cancelled request created an account")
	}
}

// GET /groups/available asked WhatsApp with the request transaction open (the connection was chosen through it).
func TestAvailableHoldsNoTransactionWhileWhatsAppAnswers(t *testing.T) {
	g := newR9Groups(t)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodGet, "/?limit=10", "", nil, g.h.Available)
	g.waitEntered(g.lister.entered, "WhatsApp")
	g.assertNothingHeld()
	g.lister.free()
	a := g.wait(res)
	if a.code != http.StatusOK || !bytes.Contains([]byte(a.body), []byte("Grupo Um")) {
		t.Fatalf("available = %d %s", a.code, a.body)
	}
}

func TestAvailableRevokedDuringTheWaitReturnsNoList(t *testing.T) {
	g := newR9Groups(t)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodGet, "/?limit=10", "", nil, g.h.Available)
	g.waitEntered(g.lister.entered, "WhatsApp")
	g.revoke()
	g.lister.free()
	a := g.wait(res)
	if a.code != http.StatusForbidden || bytes.Contains([]byte(a.body), []byte("Grupo Um")) {
		t.Fatalf("after the revocation = %d %s, want 403 with no list", a.code, a.body)
	}
}

func TestEnableHoldsNoTransactionWhileWhatsAppAnswers(t *testing.T) {
	g := newR9Groups(t)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodPost, "/", `{"provider_group_id":"`+jid1+`"}`, nil, g.h.Enable)
	g.waitEntered(g.lister.entered, "WhatsApp")
	g.assertNothingHeld()
	g.lister.free()
	a := g.wait(res)
	if a.code != http.StatusCreated {
		t.Fatalf("enable = %d %s", a.code, a.body)
	}
	if g.count(`SELECT count(*) FROM wa_groups WHERE tenant_id=$1 AND provider_group_id=$2 AND enabled`, g.tenant, jid1) != 1 {
		t.Fatal("the group was not enabled")
	}
	if g.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='group.enabled'`, g.tenant) != 1 {
		t.Fatal("the enable must be audited")
	}
}

func TestEnableRevokedDuringTheWaitCreatesNothing(t *testing.T) {
	g := newR9Groups(t)
	res := g.start(context.Background(), g.admin, g.tenant, http.MethodPost, "/", `{"provider_group_id":"`+jid1+`"}`, nil, g.h.Enable)
	g.waitEntered(g.lister.entered, "WhatsApp")
	g.revoke()
	g.lister.free()
	a := g.wait(res)
	if a.code != http.StatusForbidden {
		t.Fatalf("after the revocation = %d %s, want 403", a.code, a.body)
	}
	if g.count(`SELECT count(*) FROM wa_groups WHERE tenant_id=$1`, g.tenant) != 0 {
		t.Fatal("a revoked administrator enabled a group")
	}
}
