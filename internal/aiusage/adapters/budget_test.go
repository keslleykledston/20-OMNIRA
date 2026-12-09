package adapters

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	aiports "github.com/omnira/omnira/internal/ai/ports"
	"github.com/omnira/omnira/internal/aiusage"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// These run against a real PostgreSQL (scripts/test-integration-one.sh ./internal/aiusage/adapters), with the application role
// (RLS on) for every read a person makes.

func ptrI(n int64) *int64     { return &n }
func ptrF(f float64) *float64 { return &f }

func (e *lenv) operator() uuid.UUID {
	u := uuid.New()
	if _, err := e.seed.Exec(e.ctx, `INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid"); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.seed.Exec(e.ctx, `INSERT INTO platform_operators(user_id, granted_by) VALUES($1, 'test')`, u); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() {
		_, _ = e.seed.Exec(context.Background(), `DELETE FROM platform_operators WHERE user_id=$1`, u)
		_, _ = e.seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u)
	})
	return u
}

// resetPlatform: the platform scope is shared by every test of the package; start each test clean.
func (e *lenv) resetPlatform() {
	for _, q := range []string{`DELETE FROM ai_budget_limits WHERE tenant_id IS NULL`, `DELETE FROM ai_budget_counters WHERE tenant_id IS NULL`,
		`UPDATE ai_budget_calls SET status='released' WHERE status='reserved'`, `DELETE FROM ai_model_prices`} {
		if _, err := e.seed.Exec(e.ctx, q); err != nil {
			e.t.Fatal(err)
		}
	}
	e.t.Cleanup(func() {
		_, _ = e.seed.Exec(context.Background(), `DELETE FROM ai_budget_limits WHERE tenant_id IS NULL`)
		_, _ = e.seed.Exec(context.Background(), `DELETE FROM ai_model_prices`)
	})
}

func rr(tenant uuid.UUID, in, out int) aiusage.ReserveRequest {
	return aiusage.ReserveRequest{TenantID: tenant, Feature: "copilot_reply", Provider: "gemini", Model: "gemini-test", EstInputTokens: in, MaxOutputTokens: out, TTL: 5 * time.Minute}
}

func TestBudgetTokenLimitPerTenantReservesSettlesAndRefuses(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a, b := e.tenant(), e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, ptrI(1000), nil); err != nil {
		t.Fatal(err)
	}
	// 600 reserved (est) -> settles at 300 real
	res, err := st.Reserve(e.ctx, rr(a, 400, 200))
	if err != nil {
		t.Fatal(err)
	}
	// while 600 is reserved, another 500 does not fit (600+500 > 1000)
	if _, err := st.Reserve(e.ctx, rr(a, 300, 200)); !errors.Is(err, aiusage.ErrBudgetExceeded) {
		t.Fatalf("reservation must count: %v", err)
	}
	if _, err := st.Settle(e.ctx, res.ID, 250, 50, nil); err != nil {
		t.Fatal(err)
	}
	// now used=300, 500 fits
	res2, err := st.Reserve(e.ctx, rr(a, 300, 200))
	if err != nil {
		t.Fatalf("after the settle the reservation is replaced by the real usage: %v", err)
	}
	// settle is idempotent
	if _, err := st.Settle(e.ctx, res2.ID, 300, 200, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Settle(e.ctx, res2.ID, 300, 200, nil); err != nil {
		t.Fatal(err)
	}
	var used int64
	var calls, denied int
	if err := e.seed.QueryRow(e.ctx, `SELECT used_tokens, calls, denied FROM ai_budget_counters WHERE tenant_id=$1 AND period='month'`, a).Scan(&used, &calls, &denied); err != nil {
		t.Fatal(err)
	}
	if used != 800 || calls != 2 || denied != 1 {
		t.Fatalf("counter used=%d calls=%d denied=%d", used, calls, denied)
	}
	// 800 used: 300 more does not fit; the refusal is typed and names the tenant month token limit
	_, err = st.Reserve(e.ctx, rr(a, 100, 200))
	var be *aiusage.BudgetError
	if !errors.As(err, &be) || be.Platform || be.Period != aiusage.PeriodMonth || be.Reason != aiusage.DenyTokens {
		t.Fatalf("err = %v", err)
	}
	// tenant B has no limit: unaffected
	if _, err := st.Reserve(e.ctx, rr(b, 5000, 200)); err != nil {
		t.Fatalf("another tenant is never blocked by A's limit: %v", err)
	}
	// every call (also the refused ones) is a row with tenant, feature, model and reported tokens
	var rows, deniedRows int
	_ = e.seed.QueryRow(e.ctx, `SELECT count(*), count(*) FILTER (WHERE status='denied') FROM ai_budget_calls WHERE tenant_id=$1`, a).Scan(&rows, &deniedRows)
	if rows != 4 || deniedRows != 2 {
		t.Fatalf("call rows = %d denied = %d", rows, deniedRows)
	}
}

func TestBudgetFailedCallFreesTheReservationAndExpiredOnesAreCharged(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodDay, ptrI(1000), nil); err != nil {
		t.Fatal(err)
	}
	res, err := st.Reserve(e.ctx, rr(a, 800, 100))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Settle(e.ctx, res.ID, 0, 0, context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	var status string
	_ = e.seed.QueryRow(e.ctx, `SELECT status FROM ai_budget_calls WHERE id=$1`, res.ID).Scan(&status)
	if status != "released" {
		t.Fatalf("status = %s", status)
	}
	if _, err := st.Reserve(e.ctx, rr(a, 800, 100)); err != nil {
		t.Fatalf("a failed call must free its reservation: %v", err)
	}
	// a reservation of a crashed process (never settled) is NOT dropped once expired: it becomes consumption at its reserved
	// value (Codex HIGH 2; see TestBudgetUnsettledReservationIsChargedAtTheReservedValueAfterExpiry)
	if _, err := e.seed.Exec(e.ctx, `UPDATE ai_budget_calls SET expires_at = now() - interval '1 second' WHERE tenant_id=$1 AND status='reserved'`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Reserve(e.ctx, rr(a, 800, 100)); !errors.Is(err, aiusage.ErrBudgetExceeded) {
		t.Fatalf("an expired, never-settled reservation must keep counting: %v", err)
	}
}

func TestBudgetConcurrentReservationsNeverOvershootTheLimit(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a, b := e.tenant(), e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	// platform month limit 10_000 tokens; each call reserves 1_000 -> at most 10 may pass, whatever the tenant
	if err := st.SetOperatorLimit(e.ctx, op, nil, aiusage.PeriodMonth, ptrI(10_000), nil); err != nil {
		t.Fatal(err)
	}
	var ok, denied atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tenant := a
			if i%2 == 1 {
				tenant = b
			}
			_, err := st.Reserve(e.ctx, rr(tenant, 800, 200))
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, aiusage.ErrBudgetExceeded):
				denied.Add(1)
			default:
				t.Errorf("reserve: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok.Load() != 10 || denied.Load() != 20 {
		t.Fatalf("allowed=%d denied=%d, want 10/20", ok.Load(), denied.Load())
	}
}

func TestBudgetCostLimitUsesOnlyConfiguredPricesAndRefusesUnpricedModels(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a, b := e.tenant(), e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	// no price: tokens are recorded, cost is unknown (NULL), a token-only limit keeps working
	res, err := st.Reserve(e.ctx, rr(a, 100, 100))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Settle(e.ctx, res.ID, 100, 50, nil); err != nil {
		t.Fatal(err)
	}
	var cost *float64
	_ = e.seed.QueryRow(e.ctx, `SELECT cost_usd::float8 FROM ai_budget_calls WHERE id=$1`, res.ID).Scan(&cost)
	if cost != nil {
		t.Fatalf("no configured price: cost must be unknown, got %v", *cost)
	}
	// a cost limit without a price for the model cannot be enforced: refused with price_missing
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, nil, ptrF(1.00)); err != nil {
		t.Fatal(err)
	}
	_, err = st.Reserve(e.ctx, rr(a, 100, 100))
	var be *aiusage.BudgetError
	if !errors.As(err, &be) || be.Reason != aiusage.DenyPriceMissing {
		t.Fatalf("err = %v", err)
	}
	// with a price: US$ 1 per million input, 4 per million output
	if err := st.SetPrice(e.ctx, op, "gemini", "gemini-test", 1, 4); err != nil {
		t.Fatal(err)
	}
	res, err = st.Reserve(e.ctx, rr(a, 100_000, 50_000)) // est 0.1 + 0.2 = 0.30
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Settle(e.ctx, res.ID, 100_000, 25_000, nil); err != nil { // 0.1 + 0.1 = 0.20
		t.Fatal(err)
	}
	_ = e.seed.QueryRow(e.ctx, `SELECT cost_usd::float8 FROM ai_budget_calls WHERE id=$1`, res.ID).Scan(&cost)
	if cost == nil || *cost < 0.1999 || *cost > 0.2001 {
		t.Fatalf("cost = %v", cost)
	}
	// 0.20 used + est 0.90 > 1.00
	if _, err := st.Reserve(e.ctx, rr(a, 100_000, 200_000)); !errors.As(err, &be) || be.Reason != aiusage.DenyCost {
		t.Fatalf("err = %v", err)
	}
	// B has no cost limit and is unaffected
	if _, err := st.Reserve(e.ctx, rr(b, 100_000, 200_000)); err != nil {
		t.Fatal(err)
	}
}

func TestBudgetAlertsCrossEachThresholdOnce(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, ptrI(1000), nil); err != nil {
		t.Fatal(err)
	}
	settle := func(n int) []aiusage.Crossing {
		res, err := st.Reserve(e.ctx, rr(a, 1, 0))
		if err != nil {
			t.Fatal(err)
		}
		c, err := st.Settle(e.ctx, res.ID, n, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := settle(500); len(c) != 0 {
		t.Fatalf("50%%: %+v", c)
	}
	if c := settle(350); len(c) != 1 || c[0].Level != 80 || c[0].TenantID != a {
		t.Fatalf("85%%: %+v", c)
	}
	if c := settle(10); len(c) != 0 {
		t.Fatalf("86%%: the 80%% alert fires once: %+v", c)
	}
	if c := settle(140); len(c) != 1 || c[0].Level != 100 {
		t.Fatalf("100%%: %+v", c)
	}
	var n int
	_ = e.seed.QueryRow(e.ctx, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action LIKE 'ai_budget.threshold_%'`, a).Scan(&n)
	if n != 2 {
		t.Fatalf("audit events = %d", n)
	}
}

func TestBudgetTenantSelfLimitStaysUnderTheOperatorCeilingAndReadsAreIsolated(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a, b := e.tenant(), e.tenant()
	adminA, adminB := e.admin(a), e.admin(b)
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, ptrI(1000), nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTenantLimit(e.ctx, adminA, a, aiusage.PeriodMonth, ptrI(5000), nil); !errors.Is(err, ErrAboveCeiling) {
		t.Fatalf("above the ceiling: %v", err)
	}
	if err := st.SetTenantLimit(e.ctx, adminA, a, aiusage.PeriodMonth, ptrI(400), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Reserve(e.ctx, rr(a, 300, 200)); !errors.Is(err, aiusage.ErrBudgetExceeded) {
		t.Fatalf("the tenant's own lower limit applies: %v", err)
	}
	res, err := st.Reserve(e.ctx, rr(a, 100, 100))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Settle(e.ctx, res.ID, 100, 100, nil); err != nil {
		t.Fatal(err)
	}
	// reads in the caller's own session: A's admin sees A, never B; B's admin sees nothing of A
	read := func(user, tenant uuid.UUID) (aiusage.TenantOverview, error) {
		var ov aiusage.TenantOverview
		err := platformdb.WithTenantSession(e.ctx, e.app, user, false, func(c context.Context) error {
			var err error
			ov, err = st.TenantOverview(c, tenant, time.Now())
			return err
		})
		return ov, err
	}
	ovA, err := read(adminA, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(ovA.Limits) != 2 || ovA.Month.UsedTokens != 200 {
		t.Fatalf("A overview = %+v", ovA)
	}
	ovX, err := read(adminB, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(ovX.Limits) != 0 || ovX.Month.UsedTokens != 0 || ovX.Month.Calls != 0 {
		t.Fatalf("B's admin must see nothing of A: %+v", ovX)
	}
	// direct table read by B's admin through RLS
	var n int
	_ = platformdb.WithTenantSession(e.ctx, e.app, adminB, false, func(c context.Context) error {
		return platformdb.QuerierFromContext(c, e.app).QueryRow(c, `SELECT count(*) FROM ai_budget_calls WHERE tenant_id=$1`, a).Scan(&n)
	})
	if n != 0 {
		t.Fatalf("RLS leaked %d rows of A to B", n)
	}
	// the application role cannot write the counters without the system session
	err = platformdb.WithTenantSession(e.ctx, e.app, adminA, false, func(c context.Context) error {
		_, err := platformdb.QuerierFromContext(c, e.app).Exec(c, `UPDATE ai_budget_counters SET used_tokens=0 WHERE tenant_id=$1`, a)
		return err
	})
	var used int64
	_ = e.seed.QueryRow(e.ctx, `SELECT used_tokens FROM ai_budget_counters WHERE tenant_id=$1 AND period='month'`, a).Scan(&used)
	if used != 200 {
		t.Fatalf("a tenant admin reset its own counter (err=%v)", err)
	}
	// membership revoked: the former admin reads nothing and cannot set a limit
	if _, err := e.seed.Exec(e.ctx, `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a, adminA); err != nil {
		t.Fatal(err)
	}
	ovR, err := read(adminA, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(ovR.Limits) != 0 || ovR.Month.Calls != 0 {
		t.Fatalf("revoked admin still reads: %+v", ovR)
	}
	// a non-operator cannot set operator limits nor prices
	if err := st.SetOperatorLimit(e.ctx, adminB, &b, aiusage.PeriodMonth, ptrI(1), nil); !errors.Is(err, ErrNotOperator) {
		t.Fatalf("non-operator limit: %v", err)
	}
	if err := st.SetPrice(e.ctx, adminB, "gemini", "x", 1, 1); !errors.Is(err, ErrNotOperator) {
		t.Fatalf("non-operator price: %v", err)
	}
}

// The guard + the Postgres store end to end: once the limit is reached, the provider is never called again.
func TestGuardWithPostgresStopsCallingTheProviderAtTheLimit(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodDay, ptrI(1000), nil); err != nil {
		t.Fatal(err)
	}
	gen := &countingGen{in: 400, out: 100}
	g := aiusage.NewGuard(st, nil).Wrap(gen, "gemini", "gemini-test", 10*time.Second)
	req := aiports.GenerateRequest{Instructions: "x", Input: "y", MaxOutputTokens: 100, TenantID: a, Feature: "copilot_reply"}
	for i := 0; i < 5; i++ {
		_, _ = g.Generate(e.ctx, req)
	}
	if gen.calls.Load() != 2 {
		t.Fatalf("provider calls = %d, want 2 (500 + 500 = limit)", gen.calls.Load())
	}
	if _, err := g.Generate(e.ctx, req); !errors.Is(err, aiusage.ErrBudgetExceeded) {
		t.Fatalf("err = %v", err)
	}
}

type countingGen struct {
	calls   atomic.Int32
	in, out int
}

func (g *countingGen) Generate(context.Context, aiports.GenerateRequest) (aiports.GenerateResponse, error) {
	g.calls.Add(1)
	return aiports.GenerateResponse{OutputText: "ok", InputTokens: g.in, OutputTokens: g.out}, nil
}

// Codex HIGH 1: a priced call with tokens never costs zero (rounded UP, never to zero), so many tiny calls cannot slip under a
// US$ limit.
func TestBudgetTinyPricedCallsNeverCostZeroAndStillHitTheCostLimit(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetPrice(e.ctx, op, "gemini", "gemini-test", 0.01, 0.01); err != nil { // 10 tokens = US$ 0.0000001
		t.Fatal(err)
	}
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, nil, ptrF(0.000001)); err != nil {
		t.Fatal(err)
	}
	allowed := 0
	for i := 0; i < 30; i++ {
		res, err := st.Reserve(e.ctx, rr(a, 5, 5))
		if errors.Is(err, aiusage.ErrBudgetExceeded) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Settle(e.ctx, res.ID, 5, 5, nil); err != nil {
			t.Fatal(err)
		}
		allowed++
	}
	if allowed == 0 || allowed > 10 {
		t.Fatalf("allowed %d calls of US$ 0.0000001 under a US$ 0.000001 limit (want 1..10)", allowed)
	}
	var minCost float64
	if err := e.seed.QueryRow(e.ctx, `SELECT min(cost_usd)::float8 FROM ai_budget_calls WHERE tenant_id=$1 AND status='settled'`, a).Scan(&minCost); err != nil || minCost <= 0 {
		t.Fatalf("a priced call with tokens cost %v (err %v), want > 0", minCost, err)
	}
}

// Codex HIGH 2: a reservation never settled (settle failed, process died) is charged at its RESERVED value once expired, never
// dropped: the ceiling cannot be crossed because an accounting write failed.
func TestBudgetUnsettledReservationIsChargedAtTheReservedValueAfterExpiry(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, ptrI(1000), nil); err != nil {
		t.Fatal(err)
	}
	res, err := st.Reserve(e.ctx, rr(a, 500, 200)) // 700 reserved, never settled
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.seed.Exec(e.ctx, `UPDATE ai_budget_calls SET expires_at = now() - interval '1 second' WHERE id=$1`, res.ID); err != nil {
		t.Fatal(err)
	}
	// 700 is now consumption: 400 more does not fit
	if _, err := st.Reserve(e.ctx, rr(a, 200, 200)); !errors.Is(err, aiusage.ErrBudgetExceeded) {
		t.Fatalf("the expired reservation must still count: %v", err)
	}
	var used int64
	_ = e.seed.QueryRow(e.ctx, `SELECT used_tokens FROM ai_budget_counters WHERE tenant_id=$1 AND period='month'`, a).Scan(&used)
	if used < 700 {
		t.Fatalf("counter = %d, want >= the 700 reserved", used)
	}
	var status string
	_ = e.seed.QueryRow(e.ctx, `SELECT status FROM ai_budget_calls WHERE id=$1`, res.ID).Scan(&status)
	if status != "expired" {
		t.Fatalf("status = %s", status)
	}
	// a late settle of the charged reservation changes nothing (no double count, no refund)
	if _, err := st.Settle(e.ctx, res.ID, 10, 10, nil); err != nil {
		t.Fatal(err)
	}
	var after int64
	_ = e.seed.QueryRow(e.ctx, `SELECT used_tokens FROM ai_budget_counters WHERE tenant_id=$1 AND period='month'`, a).Scan(&after)
	if after != used {
		t.Fatalf("late settle changed the counter %d -> %d", used, after)
	}
}

// Codex MEDIUM: the settle uses the price snapshotted at reservation; changing or deleting the price meanwhile does not change it.
func TestBudgetSettleUsesThePriceSnapshotOfTheReservation(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetPrice(e.ctx, op, "gemini", "gemini-test", 1, 1); err != nil {
		t.Fatal(err)
	}
	r1, err := st.Reserve(e.ctx, rr(a, 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := st.Reserve(e.ctx, rr(a, 10, 10))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPrice(e.ctx, op, "gemini", "gemini-test", 100, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Settle(e.ctx, r1.ID, 1_000_000, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.DeletePrice(e.ctx, op, "gemini", "gemini-test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Settle(e.ctx, r2.ID, 1_000_000, 0, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uuid.UUID{r1.ID, r2.ID} {
		var c *float64
		_ = e.seed.QueryRow(e.ctx, `SELECT cost_usd::float8 FROM ai_budget_calls WHERE id=$1`, id).Scan(&c)
		if c == nil || *c != 1 {
			t.Fatalf("cost = %v, want the snapshot price (US$ 1 for 1M input tokens)", c)
		}
	}
}

// Codex round 2 HIGH: Reserve (charging expired reservations) and Settle must take their locks in one order. Reservations made in
// the previous month (so Settle and the sweep touch the old period's counters while Reserve holds the current one), expired and
// settled concurrently with new reservations that sweep them: never a deadlock (40P01) nor any other error.
func TestBudgetSweepAndSettleAcrossAPeriodBoundaryNeverDeadlock(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	a, b := e.tenant(), e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	for iter := 0; iter < 15; iter++ {
		var ids []uuid.UUID
		for i := 0; i < 6; i++ {
			tenant := a
			if i%2 == 1 {
				tenant = b
			}
			res, err := st.Reserve(e.ctx, rr(tenant, 10, 10))
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, res.ID)
		}
		if _, err := e.seed.Exec(e.ctx, `UPDATE ai_budget_calls SET created_at = now() - interval '40 days', expires_at = now() - interval '1 second' WHERE id = ANY($1)`, ids); err != nil {
			t.Fatal(err)
		}
		old := time.Now().UTC().AddDate(0, 0, -40)
		if _, err := e.seed.Exec(e.ctx, `INSERT INTO ai_budget_counters (tenant_id, period, period_start) VALUES
			(NULL,'day',$1),(NULL,'month',$2),($3,'day',$1),($3,'month',$2),($4,'day',$1),($4,'month',$2) ON CONFLICT DO NOTHING`,
			aiusage.PeriodDay.Start(old), aiusage.PeriodMonth.Start(old), a, b); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 64)
		for i, id := range ids {
			wg.Add(2)
			go func(id uuid.UUID) {
				defer wg.Done()
				if _, err := st.Settle(e.ctx, id, 5, 5, nil); err != nil {
					errs <- err
				}
			}(id)
			go func(i int) {
				defer wg.Done()
				tenant := a
				if i%2 == 1 {
					tenant = b
				}
				res, err := st.Reserve(e.ctx, rr(tenant, 1, 1))
				if err != nil {
					errs <- err
					return
				}
				if _, err := st.Settle(e.ctx, res.ID, 1, 1, nil); err != nil {
					errs <- err
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("iteration %d: %v", iter, err)
		}
	}
}

// Codex round 2 MEDIUM: charging an expired reservation also fires the 80%/100% alerts it causes.
func TestBudgetExpiredReservationChargeFiresThresholdAlerts(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, ptrI(1000), nil); err != nil {
		t.Fatal(err)
	}
	res, err := st.Reserve(e.ctx, rr(a, 800, 50)) // 850 reserved, never settled
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.seed.Exec(e.ctx, `UPDATE ai_budget_calls SET expires_at = now() - interval '1 second' WHERE id=$1`, res.ID); err != nil {
		t.Fatal(err)
	}
	next, err := st.Reserve(e.ctx, rr(a, 10, 10)) // sweeps: 850 / 1000 = 85%
	if err != nil {
		t.Fatal(err)
	}
	var n int
	_ = e.seed.QueryRow(e.ctx, `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='ai_budget.threshold_80'`, a).Scan(&n)
	if n != 1 {
		t.Fatalf("80%% audit events = %d, want 1", n)
	}
	if len(next.Crossings) != 1 || next.Crossings[0].Level != 80 || next.Crossings[0].TenantID != a {
		t.Fatalf("crossings reported by the reserve = %+v", next.Crossings)
	}
}

// OMNIRA_AI_REQUIRE_BUDGET (default on; the constructor default): the paid AI stays blocked until the platform has a limit AND the
// model has a price. A tenant's own limit/ceiling does not count as the platform's.
func TestRequireBudgetBlocksPaidAIUntilPlatformLimitAndPriceExist(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app) // default: require = true
	gen := &countingGen{in: 100, out: 50}
	g := aiusage.NewGuard(st, nil).Wrap(gen, "gemini", "gemini-test", 10*time.Second)
	req := aiports.GenerateRequest{Instructions: "x", Input: "y", MaxOutputTokens: 100, TenantID: a, Feature: "copilot_reply"}
	denied := func(want string) {
		t.Helper()
		_, err := g.Generate(e.ctx, req)
		var be *aiusage.BudgetError
		if !errors.Is(err, aiusage.ErrBudgetExceeded) || !errors.As(err, &be) || be.Reason != want || !be.Platform {
			t.Fatalf("want %s, err = %v", want, err)
		}
		if gen.calls.Load() != 0 {
			t.Fatalf("the provider was called (%d) while blocked by %s", gen.calls.Load(), want)
		}
	}
	// 1. nothing configured
	denied(aiusage.DenyNotConfigured)
	// 2. a tenant ceiling is not a platform limit
	if err := st.SetOperatorLimit(e.ctx, op, &a, aiusage.PeriodMonth, ptrI(1_000_000), nil); err != nil {
		t.Fatal(err)
	}
	denied(aiusage.DenyNotConfigured)
	// 3. platform limit but the model has no price
	if err := st.SetOperatorLimit(e.ctx, op, nil, aiusage.PeriodMonth, ptrI(1_000_000), nil); err != nil {
		t.Fatal(err)
	}
	denied(aiusage.DenyPriceMissing)
	// every refusal is audited as a denied call and counted on the platform counter
	var deniedRows int
	_ = e.seed.QueryRow(e.ctx, `SELECT count(*) FROM ai_budget_calls WHERE tenant_id=$1 AND status='denied' AND reason LIKE 'platform month %'`, a).Scan(&deniedRows)
	if deniedRows != 3 {
		t.Fatalf("denied rows = %d, want 3", deniedRows)
	}
	// the operator console explains why (state already exposed by the overview)
	ov, err := st.PlatformOverview(e.ctx, op, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !ov.RequireBudget || len(ov.BlockedReasons) != 1 || ov.BlockedReasons[0] != aiusage.DenyPriceMissing ||
		len(ov.UnpricedModels) != 1 || ov.UnpricedModels[0].Model != "gemini-test" {
		t.Fatalf("overview = %+v", ov)
	}
	// 4. limit + price: it works, and a settled call is priced
	if err := st.SetPrice(e.ctx, op, "gemini", "gemini-test", 1, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Generate(e.ctx, req); err != nil {
		t.Fatalf("configured budget and price must allow the call: %v", err)
	}
	if gen.calls.Load() != 1 {
		t.Fatalf("provider calls = %d", gen.calls.Load())
	}
	var cost *float64
	_ = e.seed.QueryRow(e.ctx, `SELECT cost_usd::float8 FROM ai_budget_calls WHERE tenant_id=$1 AND status='settled'`, a).Scan(&cost)
	if cost == nil || *cost <= 0 {
		t.Fatalf("the settled call must carry a cost, got %v", cost)
	}
	ov, err = st.PlatformOverview(e.ctx, op, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.BlockedReasons) != 0 || len(ov.UnpricedModels) != 0 {
		t.Fatalf("nothing blocks any more: %+v", ov)
	}
}

// A platform limit in US$ only (no token limit) also satisfies "configured".
func TestRequireBudgetAcceptsACostOnlyPlatformLimit(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app)
	if err := st.SetOperatorLimit(e.ctx, op, nil, aiusage.PeriodDay, nil, ptrF(5)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPrice(e.ctx, op, "gemini", "gemini-test", 1, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Reserve(e.ctx, rr(a, 100, 100)); err != nil {
		t.Fatalf("cost-only platform limit + price: %v", err)
	}
}

// OMNIRA_AI_REQUIRE_BUDGET=false is the laboratory switch: the previous behavior (no platform limit and no price still pass).
func TestRequireBudgetFalseKeepsTheLaboratoryBehavior(t *testing.T) {
	e := newLEnv(t)
	e.resetPlatform()
	op := e.operator()
	a := e.tenant()
	st := NewPostgresBudget(e.app).WithRequireBudget(false)
	if _, err := st.Reserve(e.ctx, rr(a, 100, 100)); err != nil {
		t.Fatalf("lab mode must not block: %v", err)
	}
	ov, err := st.PlatformOverview(e.ctx, op, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ov.RequireBudget || len(ov.BlockedReasons) != 0 {
		t.Fatalf("overview in lab mode: %+v", ov)
	}
}
