package adapters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/testhelpers"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

// credReadResolver stands for K3GTicketingRuntimeResolver: it reads a row through the request's transaction (as PostgresCredentialStore.Resolve does) and hands
// back a runtime whose directory is the CRM.
type credReadResolver struct{ dir ticketsports.CompanyDirectory }

func (r credReadResolver) Resolve(ctx context.Context, _ uuid.UUID) (*ticketsports.TicketingRuntime, error) {
	var one int
	if err := platformdb.QuerierFromContext(ctx, nil).QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		return nil, err
	}
	return &ticketsports.TicketingRuntime{CompanyDirectory: r.dir}, nil
}

// blockingCompanies is a CRM that does not answer until released.
type blockingCompanies struct{ entered, release chan struct{} }

func (b blockingCompanies) ListCompanies(ctx context.Context) ([]ticketsports.Company, error) {
	close(b.entered)
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return []ticketsports.Company{{ExternalID: "c-1", Name: "Empresa", Active: true}}, nil
}

// CP.09 R9 (regression). GET /crm/companies read the credential inside the request's transaction and then waited for the CRM with that transaction still open:
// a slow CRM left the session `idle in transaction` (and a pool connection checked out) for up to the CRM timeout. The handler now commits and returns the
// connection right after the runtime is resolved: while the CRM is silent nothing is open, and the answer still arrives.
func TestListCompaniesHoldsNoTransactionWhileTheCRMAnswers(t *testing.T) {
	ownerURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx := context.Background()
	owner, err := pgxpool.New(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	cfg.ConnConfig.RuntimeParams["application_name"] = "r9-list-companies-" + uuid.NewString()[:8]
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	appName := cfg.ConnConfig.RuntimeParams["application_name"]

	crm := blockingCompanies{entered: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	releaseCRM := func() { once.Do(func() { close(crm.release) }) }
	defer releaseCRM() // runs before app.Close (LIFO): a failed assertion must not leave the handler holding a connection, app.Close would wait for it
	h := NewCRMHandlers(nil)
	h.SetCompanyDirectoryResolver(credReadResolver{dir: crm})
	mux := listCompaniesMux(h)

	tenant, user := uuid.New(), uuid.New()
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := listCompaniesRequest(tenant, user)
		_ = platformdb.WithTenantSession(req.Context(), app, user, false, func(c context.Context) error {
			mux.ServeHTTP(rec, req.WithContext(authn.WithPrincipal(c, &authn.Principal{UserID: user})))
			return nil
		})
	}()

	select {
	case <-crm.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never reached the CRM")
	}
	var idleTx int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state LIKE 'idle in transaction%'`, appName).Scan(&idleTx); err != nil {
		t.Fatal(err)
	}
	if idleTx != 0 {
		t.Fatalf("%d sessions idle in transaction while the CRM is silent", idleTx)
	}
	if n := app.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d pool connections checked out while the CRM is silent", n)
	}

	releaseCRM()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the request never finished")
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Empresa") {
		t.Fatalf("answer after the release: %d %s", rec.Code, rec.Body.String())
	}
}
