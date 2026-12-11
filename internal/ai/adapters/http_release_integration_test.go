package adapters_test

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

	"github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/platform/authn"
	"github.com/omnira/omnira/internal/testhelpers"
)

// blockingGenerator is a provider that does not answer until released; `during` runs once the call is in flight.
type blockingGenerator struct {
	entered, release chan struct{}
	text             string
	during           func()
	once             sync.Once
}

func (b *blockingGenerator) Generate(ctx context.Context, _ ports.GenerateRequest) (ports.GenerateResponse, error) {
	if b.during != nil {
		b.during()
	}
	close(b.entered)
	select {
	case <-b.release:
	case <-ctx.Done():
		return ports.GenerateResponse{}, ctx.Err()
	}
	return ports.GenerateResponse{OutputText: b.text}, nil
}

func newBlocking(text string) *blockingGenerator {
	return &blockingGenerator{entered: make(chan struct{}), release: make(chan struct{}), text: text}
}

func (b *blockingGenerator) free() { b.once.Do(func() { close(b.release) }) }

// r9Pool is the handler's pool: two connections at most and a name of its own, so the test can see exactly what the handler holds.
func (f *aiTestFixture) r9Pool(maxConns int32) (*pgxpool.Pool, string) {
	f.t.Helper()
	_, appURL := testhelpers.RequireIntegrationDatabase(f.t)
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		f.t.Fatal(err)
	}
	cfg.MaxConns = maxConns
	name := "r9-ai-summary-" + uuid.NewString()[:8]
	cfg.ConnConfig.RuntimeParams["application_name"] = name
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(p.Close)
	return p, name
}

func (f *aiTestFixture) idleInTx(appName string) int {
	f.t.Helper()
	var n int
	if err := f.seed.QueryRow(context.Background(),
		`SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state LIKE 'idle in transaction%'`, appName).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *aiTestFixture) auditRows(phase string) int {
	f.t.Helper()
	var n int
	if err := f.seed.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND resource_id=$2 AND action='ai.conversation.summarize' AND metadata->>'phase'=$3`,
		f.tenantA, f.convA, phase).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

type asyncResult struct {
	code int
	body string
}

// start sends the request in the background and returns a channel with its answer.
func (f *aiTestFixture) start(ctx context.Context, mux *http.ServeMux) chan asyncResult {
	url := "/api/v1/tenants/" + f.tenantA.String() + "/conversations/" + f.convA.String() + "/ai/summary"
	req := httptest.NewRequest(http.MethodPost, url, nil).WithContext(ctx)
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: f.userA, Subject: f.userA.String()}))
	rec := httptest.NewRecorder()
	out := make(chan asyncResult, 1)
	go func() {
		mux.ServeHTTP(rec, req)
		out <- asyncResult{rec.Code, rec.Body.String()}
	}()
	return out
}

func waitEntered(t *testing.T, g *blockingGenerator) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never reached the provider")
	}
}

func waitDone(t *testing.T, ch chan asyncResult) asyncResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the request never finished")
		return asyncResult{}
	}
}

// CP.09 R9 (regression, class 4). The summary used to call the provider with the request transaction open: idle in transaction and a pool
// connection checked out for the whole wait, and the "requested" audit row (written in that transaction) was not yet committed, so a crash
// during the call left no trace of the transfer. Now the intent is committed and the connection released BEFORE the provider is called.
func TestAISummaryHoldsNoTransactionWhileTheProviderAnswers(t *testing.T) {
	f := setupAIFixture(t)
	app, appName := f.r9Pool(2)
	f.app = app
	gen := newBlocking("resumo depois da espera")
	defer gen.free()
	var requestedDuringCall int
	gen.during = func() { requestedDuringCall = f.auditRows("requested") }
	res := f.start(context.Background(), f.serve(gen, nil))
	waitEntered(t, gen)

	if n := f.idleInTx(appName); n != 0 {
		t.Fatalf("%d sessions idle in transaction while the provider is silent", n)
	}
	if n := app.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d pool connections checked out while the provider is silent", n)
	}
	if requestedDuringCall != 1 {
		t.Fatalf("the \"requested\" audit row was visible (committed) %d times when the provider was called, want 1", requestedDuringCall)
	}

	gen.free()
	r := waitDone(t, res)
	if r.code != http.StatusOK || !strings.Contains(r.body, "resumo depois da espera") {
		t.Fatalf("answer after the release: %d %s", r.code, r.body)
	}
	if f.auditRows("completed") != 1 {
		t.Fatalf("completed audit rows = %d, want 1", f.auditRows("completed"))
	}
}

// The budget guard (aiusage) reserves and settles on a connection of its own. With a pool of ONE connection the request used to hold it
// while the provider side asked for a second: it could never get it. Now the connection is back in the pool when the provider is called.
func TestAISummaryProviderSideCanTakeAConnectionFromAPoolOfOne(t *testing.T) {
	f := setupAIFixture(t)
	app, _ := f.r9Pool(1)
	f.app = app
	gen := newBlocking("resumo")
	gen.free() // never blocks
	var acquireErr error
	gen.during = func() { // what the guard's Reserve does: a second session of its own
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		conn, err := app.Acquire(c)
		if err != nil {
			acquireErr = err
			return
		}
		conn.Release()
	}
	r := waitDone(t, f.start(context.Background(), f.serve(gen, nil)))
	if acquireErr != nil {
		t.Fatalf("the provider side could not get a connection while the request waited for it: %v", acquireErr)
	}
	if r.code != http.StatusOK {
		t.Fatalf("code = %d body = %s", r.code, r.body)
	}
}

// Membership revoked while the provider works: the answer carries no summary, but the provider call that DID happen is on the audit trail.
func TestAISummaryRevokedDuringTheWaitReturnsNoContentButIsAudited(t *testing.T) {
	f := setupAIFixture(t)
	app, _ := f.r9Pool(2)
	f.app = app
	gen := newBlocking("RESUMO-SECRETO")
	defer gen.free()
	res := f.start(context.Background(), f.serve(gen, nil))
	waitEntered(t, gen)
	if _, err := f.seed.Exec(context.Background(), `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, f.tenantA, f.userA); err != nil {
		t.Fatal(err)
	}
	gen.free()
	r := waitDone(t, res)
	if r.code != http.StatusForbidden && r.code != http.StatusNotFound {
		t.Fatalf("code = %d, want 403/404 after the access was revoked", r.code)
	}
	if strings.Contains(r.body, "RESUMO-SECRETO") {
		t.Fatalf("the summary leaked to an agent that lost access: %s", r.body)
	}
	if f.auditRows("requested") != 1 || f.auditRows("completed") != 1 {
		t.Fatalf("audit rows requested=%d completed=%d, want 1 and 1 (the executed external call is recorded even after the revocation)", f.auditRows("requested"), f.auditRows("completed"))
	}
}

// The client hangs up during the wait: nothing stays checked out and the provider call ends with the request.
func TestAISummaryClientCancelDuringTheWaitLeavesNoConnection(t *testing.T) {
	f := setupAIFixture(t)
	app, appName := f.r9Pool(2)
	f.app = app
	gen := newBlocking("resumo")
	defer gen.free()
	ctx, cancel := context.WithCancel(context.Background())
	res := f.start(ctx, f.serve(gen, nil))
	waitEntered(t, gen)
	cancel()
	waitDone(t, res)
	if n := app.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d pool connections checked out after the client left", n)
	}
	if n := f.idleInTx(appName); n != 0 {
		t.Fatalf("%d sessions idle in transaction after the client left", n)
	}
	if f.auditRows("completed") != 1 {
		t.Fatalf("completed audit rows = %d, want 1 (the call was made)", f.auditRows("completed"))
	}
}
