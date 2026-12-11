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
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

// slowDirectory is a CRM that does not answer until released and counts how often it is asked.
type slowDirectory struct {
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
	once    sync.Once
}

func newSlowDirectory() *slowDirectory {
	return &slowDirectory{entered: make(chan struct{}, 8), release: make(chan struct{})}
}

func (d *slowDirectory) free() { d.once.Do(func() { close(d.release) }) }

func (d *slowDirectory) ListCompanies(ctx context.Context) ([]ticketsports.Company, error) {
	d.calls.Add(1)
	d.entered <- struct{}{}
	select {
	case <-d.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return []ticketsports.Company{
		{ExternalID: "42", Name: "ACME Telecom", Active: true},
		{ExternalID: "77", Name: "XPTO Redes", Active: true},
	}, nil
}

type r9Env struct {
	*httpEnv
	pool    *pgxpool.Pool
	appName string
	dir     *slowDirectory
}

// newR9Env builds the handler over a pool of TWO connections with a name of its own, in front of a CRM that waits.
func newR9Env(t *testing.T) *r9Env {
	t.Helper()
	e := newHTTPEnv(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	name := "r9-classify-" + uuid.NewString()[:8]
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	dir := newSlowDirectory()
	t.Cleanup(dir.free) // runs before pool.Close (LIFO): a failed assertion must not leave a handler holding a connection
	e.app = pool
	e.h = NewClassificationHandler(pool, auditadapters.NewPostgresAuditEventRepository(pool))
	e.h.SetCompanyDirectoryResolver(slowResolver{conn: e.conn, dir: dir})
	return &r9Env{httpEnv: e, pool: pool, appName: name, dir: dir}
}

// slowResolver reads a row through the request's session (as PostgresCredentialStore.Resolve does) before handing the runtime over.
type slowResolver struct {
	dir  *slowDirectory
	conn uuid.UUID
}

func (r slowResolver) Resolve(ctx context.Context, _ uuid.UUID) (*ticketsports.TicketingRuntime, error) {
	var one int
	if err := platformdb.QuerierFromContext(ctx, nil).QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return nil, err
	}
	return &ticketsports.TicketingRuntime{CompanyDirectory: r.dir, ConnectionID: r.conn}, nil
}

type r9Answer struct {
	code int
	body string
}

// start runs the handler in a real request session (as the tenant middleware does) in the background.
func (e *r9Env) start(ctx context.Context, user, tenant uuid.UUID, method, body string, path map[string]string, fn http.HandlerFunc) chan r9Answer {
	out := make(chan r9Answer, 1)
	go func() {
		rec := httptest.NewRecorder()
		_ = platformdb.WithTenantSession(ctx, e.pool, user, false, func(sessionCtx context.Context) error {
			tc, err := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
			if err != nil {
				return err
			}
			req := httptest.NewRequest(method, "/", bytes.NewReader([]byte(body))).WithContext(tenancydomain.WithTenantContext(sessionCtx, tc))
			for k, v := range path {
				req.SetPathValue(k, v)
			}
			fn(rec, req)
			return nil
		})
		out <- r9Answer{rec.Code, rec.Body.String()}
	}()
	return out
}

func (e *r9Env) waitCRM() {
	e.t.Helper()
	select {
	case <-e.dir.entered:
	case <-time.After(10 * time.Second):
		e.t.Fatal("the handler never reached the CRM")
	}
}

func (e *r9Env) wait(ch chan r9Answer) r9Answer {
	e.t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(10 * time.Second):
		e.t.Fatal("the request never finished")
		return r9Answer{}
	}
}

func (e *r9Env) assertNothingHeld() {
	e.t.Helper()
	var idle int
	if err := e.seed.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state LIKE 'idle in transaction%'`, e.appName).Scan(&idle); err != nil {
		e.t.Fatal(err)
	}
	if idle != 0 {
		e.t.Fatalf("%d sessions idle in transaction while the CRM is silent", idle)
	}
	if n := e.pool.Stat().AcquiredConns(); n != 0 {
		e.t.Fatalf("%d pool connections checked out while the CRM is silent", n)
	}
}

// CP.09 R9 (regression). PUT /contacts/{id}/classification resolved every directory company INSIDE the request transaction and asked the CRM once PER
// company with that transaction open (idle in transaction for N x the CRM latency). Now: one CRM call, with nothing open.
func TestPutClassificationAsksTheCRMOnceAndHoldsNoTransaction(t *testing.T) {
	e := newR9Env(t)
	c := e.contact("+5592922229001")
	res := e.start(context.Background(), e.agent, e.tenant, http.MethodPut,
		`{"kind":"customer","accounts":[{"directory_company_id":"42","primary":true},{"directory_company_id":"77"}]}`,
		map[string]string{"contact_id": c.String()}, e.h.PutClassification)
	e.waitCRM()
	e.assertNothingHeld()
	e.dir.free()
	a := e.wait(res)
	if a.code != http.StatusOK {
		t.Fatalf("put = %d %s", a.code, a.body)
	}
	if n := e.dir.calls.Load(); n != 1 {
		t.Fatalf("the CRM was asked %d times for one request, want 1", n)
	}
	if e.n(`SELECT count(*) FROM contact_account_links WHERE contact_id=$1 AND status='active'`, c) != 2 {
		t.Fatal("both companies must be linked")
	}
	if e.n(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='contact.classified' AND resource_id=$2`, e.tenant, c.String()) != 1 {
		t.Fatal("the classification must be audited")
	}
}

func TestLinkAccountHoldsNoTransactionWhileTheCRMAnswers(t *testing.T) {
	e := newR9Env(t)
	c := e.contact("+5592922229002")
	res := e.start(context.Background(), e.agent, e.tenant, http.MethodPost, `{"directory_company_id":"42","primary":true}`,
		map[string]string{"contact_id": c.String()}, e.h.LinkAccount)
	e.waitCRM()
	e.assertNothingHeld()
	e.dir.free()
	if a := e.wait(res); a.code != http.StatusOK {
		t.Fatalf("link = %d %s", a.code, a.body)
	}
	if e.n(`SELECT count(*) FROM contact_account_links WHERE contact_id=$1 AND status='active'`, c) != 1 {
		t.Fatal("the company must be linked")
	}
	if e.n(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='contact.account_linked' AND resource_id=$2`, e.tenant, c.String()) != 1 {
		t.Fatal("the link must be audited")
	}
}

// The agent loses access while the CRM answers: 403, nothing written.
func TestClassificationRevokedDuringTheCRMWaitWritesNothing(t *testing.T) {
	e := newR9Env(t)
	c := e.contact("+5592922229003")
	res := e.start(context.Background(), e.agent, e.tenant, http.MethodPut, `{"kind":"customer","accounts":[{"directory_company_id":"42"}]}`,
		map[string]string{"contact_id": c.String()}, e.h.PutClassification)
	e.waitCRM()
	if _, err := e.seed.Exec(context.Background(), `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, e.tenant, e.agent); err != nil {
		t.Fatal(err)
	}
	e.dir.free()
	a := e.wait(res)
	if a.code != http.StatusForbidden && a.code != http.StatusNotFound {
		t.Fatalf("put after revocation = %d %s, want 403/404", a.code, a.body)
	}
	if k := kindOf(t, e.seed, c); k != "unclassified" || e.n(`SELECT count(*) FROM customer_accounts WHERE tenant_id=$1`, e.tenant) != 0 {
		t.Fatalf("a revoked agent changed data: kind=%s", k)
	}
}

// Tenant A/B: a contact id of ANOTHER tenant, with a directory company, is 404 and leaves no account behind.
func TestClassificationForeignContactWithDirectoryCompanyLeavesNothing(t *testing.T) {
	e := newR9Env(t)
	e.dir.free() // never blocks
	other := seedTenant(t, e.seed, "clsother")
	foreign := seedContact(t, e.seed, other, "Outro", "+5592922229004", time.Now())
	a := e.wait(e.start(context.Background(), e.agent, e.tenant, http.MethodPut, `{"kind":"customer","accounts":[{"directory_company_id":"42"}]}`,
		map[string]string{"contact_id": foreign.String()}, e.h.PutClassification))
	if a.code != http.StatusNotFound {
		t.Fatalf("foreign contact = %d %s, want 404", a.code, a.body)
	}
	if e.n(`SELECT count(*) FROM customer_accounts WHERE tenant_id=$1`, e.tenant) != 0 || e.n(`SELECT count(*) FROM account_external_links WHERE tenant_id=$1`, e.tenant) != 0 {
		t.Fatal("a refused request left an account behind")
	}
	if kindOf(t, e.seed, foreign) != "unclassified" {
		t.Fatal("the other tenant's contact changed")
	}
}

// The client leaves during the CRM wait: no connection stays checked out and nothing is written.
func TestClassificationClientCancelDuringTheCRMWaitHoldsNothing(t *testing.T) {
	e := newR9Env(t)
	c := e.contact("+5592922229005")
	ctx, cancel := context.WithCancel(context.Background())
	res := e.start(ctx, e.agent, e.tenant, http.MethodPut, `{"kind":"customer","accounts":[{"directory_company_id":"42"}]}`,
		map[string]string{"contact_id": c.String()}, e.h.PutClassification)
	e.waitCRM()
	cancel()
	e.wait(res)
	e.assertNothingHeld()
	if kindOf(t, e.seed, c) != "unclassified" || e.n(`SELECT count(*) FROM customer_accounts WHERE tenant_id=$1`, e.tenant) != 0 {
		t.Fatal("a cancelled request wrote data")
	}
}
