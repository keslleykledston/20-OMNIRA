package adapters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/testhelpers"
)

// CP.09 R9 (regression): POST .../integrations/ai/test probed Gemini (up to ~12 s) inside the request transaction, with the tenant's integration row locked
// FOR UPDATE. It now claims the test (throttle) in the request session, releases it, probes with no connection and records the verdict in a new short session,
// only while the claim and the key are still the ones probed.

type r9AI struct {
	h       *AIIntegrationHandler
	app     *pgxpool.Pool
	seed    *pgxpool.Pool
	appName string
	tenant  uuid.UUID
	admin   uuid.UUID
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	rel     sync.Once
}

func (a *r9AI) letGo() { a.rel.Do(func() { close(a.release) }) }

func newR9AI(t *testing.T) *r9AI {
	t.Helper()
	seed := teamSeedPool(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	appName := "r9-ai-" + uuid.NewString()[:8]
	cfg.ConnConfig.RuntimeParams["application_name"] = appName
	app, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	a := &r9AI{app: app, seed: seed, appName: appName, entered: make(chan struct{}), release: make(chan struct{})}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.once.Do(func() { close(a.entered) })
		<-a.release
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"}]}`))
	}))
	// LIFO: free a blocked probe first, then the server, then the pool (a failed assertion must not leave a handler holding a connection)
	t.Cleanup(app.Close)
	t.Cleanup(provider.Close)
	t.Cleanup(a.letGo)
	a.h = aiHandler(t, app)
	a.h.geminiBase = provider.URL
	fx := seedTeamTenant(t, seed)
	a.tenant = fx.tenantID
	a.admin = seedTeamMember(t, seed, a.tenant, "tenant_admin", "active")
	if rec := callAI(t, app, a.h.Put, a.tenant, a.admin, http.MethodPut, `{"api_key":"`+testKey+`"}`); rec.Code != 200 {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	return a
}

type r9AIAnswer struct {
	code int
	body string
}

func (a *r9AI) test(t *testing.T, tenant, actor uuid.UUID) <-chan r9AIAnswer {
	done := make(chan r9AIAnswer, 1)
	go func() {
		rec := callAI(t, a.app, a.h.Test, tenant, actor, http.MethodPost, "")
		done <- r9AIAnswer{rec.Code, rec.Body.String()}
	}()
	return done
}

func (a *r9AI) awaitProbe(t *testing.T) {
	t.Helper()
	select {
	case <-a.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("the probe was never reached")
	}
}

func (a *r9AI) during(t *testing.T) {
	t.Helper()
	var idle int
	if err := a.seed.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state LIKE 'idle in transaction%'`, a.appName).Scan(&idle); err != nil {
		t.Fatal(err)
	}
	if idle != 0 {
		t.Fatalf("%d sessions idle in transaction while the provider is silent", idle)
	}
	if n := a.app.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d pool connections checked out while the provider is silent", n)
	}
}

func (a *r9AI) answer(t *testing.T, done <-chan r9AIAnswer) r9AIAnswer {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(15 * time.Second):
		t.Fatal("the request never finished")
		return r9AIAnswer{}
	}
}

func (a *r9AI) lastOK() *bool {
	var ok *bool
	if err := a.seed.QueryRow(context.Background(), `SELECT last_test_ok FROM tenant_ai_integrations WHERE tenant_id = $1`, a.tenant).Scan(&ok); err != nil {
		panic(err)
	}
	return ok
}

func TestR9AITestHoldsNoConnectionNorLockWhileTheProviderIsProbed(t *testing.T) {
	a := newR9AI(t)
	done := a.test(t, a.tenant, a.admin)
	a.awaitProbe(t)
	a.during(t)
	// the claim is committed: an immediate second test is throttled (429) at once, it does not wait for the first one's row lock
	second := a.test(t, a.tenant, a.admin)
	if r := a.answer(t, second); r.code != http.StatusTooManyRequests {
		t.Fatalf("second test during the probe: %d %s, want 429", r.code, r.body)
	}
	a.letGo()
	if r := a.answer(t, done); r.code != 200 {
		t.Fatalf("test: %d %s", r.code, r.body)
	}
	if ok := a.lastOK(); ok == nil || !*ok {
		t.Fatalf("verdict not recorded: %v", ok)
	}
}

func TestR9AITestRecordsNothingWhenAccessOrKeyChangedDuringTheProbe(t *testing.T) {
	t.Run("member revoked", func(t *testing.T) {
		a := newR9AI(t)
		done := a.test(t, a.tenant, a.admin)
		a.awaitProbe(t)
		a.during(t)
		if _, err := a.seed.Exec(context.Background(), `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a.tenant, a.admin); err != nil {
			t.Fatal(err)
		}
		a.letGo()
		if r := a.answer(t, done); r.code != http.StatusForbidden {
			t.Fatalf("revoked during the probe: %d %s, want 403", r.code, r.body)
		}
		if a.lastOK() != nil {
			t.Fatal("a revoked member's test recorded a verdict")
		}
	})
	t.Run("key replaced", func(t *testing.T) {
		a := newR9AI(t)
		done := a.test(t, a.tenant, a.admin)
		a.awaitProbe(t)
		if _, err := a.seed.Exec(context.Background(), `UPDATE tenant_ai_integrations SET secret_set_at = now() + interval '1 second' WHERE tenant_id=$1`, a.tenant); err != nil {
			t.Fatal(err)
		}
		a.letGo()
		if r := a.answer(t, done); r.code != http.StatusConflict {
			t.Fatalf("key replaced during the probe: %d %s, want 409", r.code, r.body)
		}
		if a.lastOK() != nil {
			t.Fatal("the verdict about the old key was recorded for the new one")
		}
	})
	t.Run("Tenant A/B: another tenant's admin neither tests nor reads A's key", func(t *testing.T) {
		a := newR9AI(t)
		b := seedTeamTenant(t, a.seed)
		adminB := seedTeamMember(t, a.seed, b.tenantID, "tenant_admin", "active")
		r := a.answer(t, a.test(t, b.tenantID, adminB))
		if r.code != http.StatusConflict {
			t.Fatalf("B's admin: %d %s, want 409 (no key of its own)", r.code, r.body)
		}
		select {
		case <-a.entered:
			t.Fatal("A's key was probed on behalf of B")
		default:
		}
	})
}
