package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/aiusage"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Errors of the administration calls live in the domain package (aiusage) so handlers of other modules can test them.
var (
	ErrNotOperator  = aiusage.ErrNotOperator
	ErrAboveCeiling = aiusage.ErrAboveCeiling
	ErrInvalidLimit = aiusage.ErrInvalidLimit
)

// PostgresBudget is the atomic accounting behind aiusage.Guard (migration 000228). Reserve/Settle run in a system session (the
// guard acts for the platform, not for a person); the read of an organization's overview runs in the CALLER's session so RLS
// decides what they see.
type PostgresBudget struct {
	pool *pgxpool.Pool
	now  func() time.Time
	// requireBudget (OMNIRA_AI_REQUIRE_BUDGET, default true): Reserve refuses every call while the platform has no limit or the
	// model has no price. False is for laboratories only.
	requireBudget bool
}

var _ aiusage.BudgetStore = (*PostgresBudget)(nil)

func NewPostgresBudget(pool *pgxpool.Pool) *PostgresBudget {
	return &PostgresBudget{pool: pool, now: time.Now, requireBudget: true}
}

// WithRequireBudget sets OMNIRA_AI_REQUIRE_BUDGET (the constructor default is true: paid AI blocked until budget and prices exist).
func (s *PostgresBudget) WithRequireBudget(v bool) *PostgresBudget {
	s.requireBudget = v
	return s
}

// budgetLockKey is the transaction-scoped advisory lock every accounting write (Reserve, Settle and the charge of expired
// reservations inside Reserve) takes FIRST, before touching any counter or call row: one lock order for all of them, so they can
// never deadlock (Codex round 2: a settle and a sweep across a period boundary did). Reservations already serialized on the
// platform counters, so this costs no concurrency.
const budgetLockKey int64 = 7_202_280_001

func coordinate(ctx context.Context, q platformdb.Querier) error {
	_, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, budgetLockKey)
	return err
}

func (s *PostgresBudget) system(ctx context.Context, fn func(ctx context.Context, q platformdb.Querier) error) error {
	return platformdb.WithTenantSession(ctx, s.pool, uuid.Nil, true, func(sctx context.Context) error {
		return fn(sctx, platformdb.QuerierFromContext(sctx, s.pool))
	})
}

type counterKey struct {
	tenant bool // false = platform
	period aiusage.Period
}

type counterRow struct {
	used       int64
	cost       float64
	alerted80  bool
	alerted100 bool
}

type limitRow struct {
	tenant  bool
	period  aiusage.Period
	tokens  *int64
	costUSD *float64
}

func loadLimits(ctx context.Context, q platformdb.Querier, tenantID uuid.UUID) ([]limitRow, error) {
	rows, err := q.Query(ctx, `SELECT tenant_id IS NOT NULL, period, max_tokens, max_cost_usd::float8 FROM ai_budget_limits WHERE tenant_id IS NULL OR tenant_id = $1`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []limitRow
	for rows.Next() {
		var l limitRow
		var p string
		if err := rows.Scan(&l.tenant, &p, &l.tokens, &l.costUSD); err != nil {
			return nil, err
		}
		l.period = aiusage.Period(p)
		out = append(out, l)
	}
	return out, rows.Err()
}

// costSQL is the cost of a call in US$ from tokens ($a input, $b output) and a price per million tokens ($c, $d), kept at 12
// decimals and rounded UP: a priced call with tokens never costs zero, so many tiny calls cannot slip under a US$ limit.
// NULL price -> NULL cost (unknown).
const costSQL = `ceil((%s::numeric * %s + %s::numeric * %s) * 1000000) / 1000000000000`

func costExpr(in, out, pin, pout string) string { return fmt.Sprintf(costSQL, in, pin, out, pout) }

// priceSnapshot reads the model's price once, as exact numerics (Valid=false = unpriced). The reservation stores it and the
// settle uses the stored copy, so a price edited or deleted during the call never changes how the call is charged.
func priceSnapshot(ctx context.Context, q platformdb.Querier, provider, model string) (pgtype.Numeric, pgtype.Numeric, error) {
	var in, out pgtype.Numeric
	err := q.QueryRow(ctx, `SELECT input_usd_per_mtok, output_usd_per_mtok FROM ai_model_prices WHERE provider=$1 AND model=$2`, provider, model).Scan(&in, &out)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.Numeric{}, pgtype.Numeric{}, nil
	}
	return in, out, err
}

// chargeCall adds one call row (already in its final status) to the four counters, platform first, and returns them. A settled /
// released call counts the tokens the provider reported; an expired one counts its RESERVED tokens and cost (conservative).
func chargeCall(ctx context.Context, q platformdb.Querier, id uuid.UUID) (uuid.UUID, time.Time, map[counterKey]counterRow, error) {
	var tenantID uuid.UUID
	var created time.Time
	if err := q.QueryRow(ctx, `SELECT tenant_id, created_at FROM ai_budget_calls WHERE id=$1`, id).Scan(&tenantID, &created); err != nil {
		return uuid.Nil, time.Time{}, nil, err
	}
	day, month := aiusage.PeriodDay.Start(created), aiusage.PeriodMonth.Start(created)
	counters := map[counterKey]counterRow{}
	for _, k := range []struct {
		tenant *uuid.UUID
		period aiusage.Period
		start  time.Time
	}{{nil, aiusage.PeriodDay, day}, {nil, aiusage.PeriodMonth, month}, {&tenantID, aiusage.PeriodDay, day}, {&tenantID, aiusage.PeriodMonth, month}} {
		var c counterRow
		if err := q.QueryRow(ctx, `
			WITH b AS (
			  SELECT CASE WHEN status='expired' THEN reserved_tokens ELSE input_tokens::bigint + output_tokens END AS tokens, cost_usd
			  FROM ai_budget_calls WHERE id=$4)
			INSERT INTO ai_budget_counters AS c (tenant_id, period, period_start, calls, used_tokens, used_cost_usd, unpriced_calls)
			SELECT $1, $2, $3, 1, b.tokens, COALESCE(b.cost_usd, 0), CASE WHEN b.cost_usd IS NULL AND b.tokens > 0 THEN 1 ELSE 0 END FROM b
			ON CONFLICT (tenant_id, period, period_start) DO UPDATE SET calls = c.calls + 1, used_tokens = c.used_tokens + EXCLUDED.used_tokens,
			  used_cost_usd = c.used_cost_usd + EXCLUDED.used_cost_usd, unpriced_calls = c.unpriced_calls + EXCLUDED.unpriced_calls
			RETURNING used_tokens, used_cost_usd::float8, alerted_80_at IS NOT NULL, alerted_100_at IS NOT NULL`,
			k.tenant, string(k.period), k.start, id).Scan(&c.used, &c.cost, &c.alerted80, &c.alerted100); err != nil {
			return uuid.Nil, time.Time{}, nil, err
		}
		counters[counterKey{k.tenant != nil, k.period}] = c
	}
	return tenantID, created, counters, nil
}

// chargeExpired turns every reservation past its expiry (never settled: the settle failed or the process died) into consumption
// at its reserved value. Never dropped: an accounting write that failed must not reopen the budget. Runs under the platform
// counter locks taken by Reserve (every writer takes those first), so touching another tenant's counters cannot deadlock.
func chargeExpired(ctx context.Context, q platformdb.Querier) ([]aiusage.Crossing, error) {
	rows, err := q.Query(ctx, `UPDATE ai_budget_calls SET status='expired', cost_usd=reserved_cost_usd, settled_at=now(),
		reason='not settled before expiry: charged at the reserved value'
		WHERE status='reserved' AND expires_at <= now() RETURNING id`)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var crossings []aiusage.Crossing
	for _, id := range ids {
		tenantID, created, counters, err := chargeCall(ctx, q, id)
		if err != nil {
			return nil, err
		}
		log.Printf("aiusage: reservation %s expired without settle; charged at the reserved value", id)
		crossed, err := crossThresholds(ctx, q, tenantID, created, counters) // the alerts it causes, same transaction
		if err != nil {
			return nil, err
		}
		for _, c := range crossed {
			log.Printf("aiusage: ALERT AI budget %s reached %d%% (ratio %.3f, tenant=%s) charging an expired reservation", c.Period, c.Level, c.Ratio, c.TenantID)
		}
		crossings = append(crossings, crossed...)
	}
	return crossings, nil
}

// Reserve: lock the four counters (platform day/month, tenant day/month — always in that order, so concurrent calls never
// deadlock), charge expired reservations, add the live ones, check every limit, then record either the reservation or the refusal.
func (s *PostgresBudget) Reserve(ctx context.Context, r aiusage.ReserveRequest) (aiusage.Reservation, error) {
	if r.TenantID == uuid.Nil || r.Feature == "" {
		return aiusage.Reservation{}, aiusage.ErrUnattributed
	}
	now := s.now().UTC()
	day, month := aiusage.PeriodDay.Start(now), aiusage.PeriodMonth.Start(now)
	estIn, estOut := int64(max(r.EstInputTokens, 0)), int64(max(r.MaxOutputTokens, 0))
	estTokens := estIn + estOut
	ttl := r.TTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	var res aiusage.Reservation
	var denial *aiusage.BudgetError
	err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if err := coordinate(ctx, q); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO ai_budget_counters (tenant_id, period, period_start)
			VALUES (NULL,'day',$2),(NULL,'month',$3),($1,'day',$2),($1,'month',$3) ON CONFLICT DO NOTHING`, r.TenantID, day, month); err != nil {
			return err
		}
		lockCounters := func() (map[counterKey]counterRow, error) {
			counters := map[counterKey]counterRow{}
			rows, err := q.Query(ctx, `SELECT tenant_id IS NOT NULL, period, used_tokens, used_cost_usd::float8 FROM ai_budget_counters
				WHERE (tenant_id IS NULL OR tenant_id = $1) AND ((period='day' AND period_start=$2) OR (period='month' AND period_start=$3))
				ORDER BY tenant_id NULLS FIRST, period FOR UPDATE`, r.TenantID, day, month)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			for rows.Next() {
				var k counterKey
				var p string
				var c counterRow
				if err := rows.Scan(&k.tenant, &p, &c.used, &c.cost); err != nil {
					return nil, err
				}
				k.period = aiusage.Period(p)
				counters[k] = c
			}
			return counters, rows.Err()
		}
		if _, err := lockCounters(); err != nil {
			return err
		}
		crossed, err := chargeExpired(ctx, q)
		if err != nil {
			return err
		}
		res.Crossings = crossed
		counters, err := lockCounters() // re-read: charging expired reservations may have raised them
		if err != nil {
			return err
		}
		var platTok, tenTok int64
		var platCost, tenCost float64
		if err := q.QueryRow(ctx, `SELECT COALESCE(sum(reserved_tokens),0)::bigint, COALESCE(sum(reserved_cost_usd),0)::float8,
			COALESCE(sum(reserved_tokens) FILTER (WHERE tenant_id=$1),0)::bigint, COALESCE(sum(reserved_cost_usd) FILTER (WHERE tenant_id=$1),0)::float8
			FROM ai_budget_calls WHERE status='reserved' AND expires_at > now()`, r.TenantID).Scan(&platTok, &platCost, &tenTok, &tenCost); err != nil {
			return err
		}
		limits, err := loadLimits(ctx, q, r.TenantID)
		if err != nil {
			return err
		}
		pin, pout, err := priceSnapshot(ctx, q, r.Provider, r.Model)
		if err != nil {
			return err
		}
		priced := pin.Valid && pout.Valid
		var estCost float64
		if priced {
			if err := q.QueryRow(ctx, `SELECT (`+costExpr("$1", "$2", "$3::numeric", "$4::numeric")+`)::float8`, estIn, estOut, pin, pout).Scan(&estCost); err != nil {
				return err
			}
		}
		// OMNIRA_AI_REQUIRE_BUDGET: the paid AI is blocked while the platform has no limit or the model has no price. It comes before
		// the limit loop so the refusal names the missing configuration, and a missing platform limit cannot be hidden by a tenant one.
		if s.requireBudget {
			hasPlatformLimit := false
			for _, l := range limits {
				if !l.tenant && (l.tokens != nil || l.costUSD != nil) {
					hasPlatformLimit = true
				}
			}
			switch {
			case !hasPlatformLimit:
				denial = &aiusage.BudgetError{Platform: true, Period: aiusage.PeriodMonth, Reason: aiusage.DenyNotConfigured}
			case !priced:
				denial = &aiusage.BudgetError{Platform: true, Period: aiusage.PeriodMonth, Reason: aiusage.DenyPriceMissing}
			}
		}
		// platform limits first: the error names the platform when both would refuse
		for _, l := range limits {
			c := counters[counterKey{l.tenant, l.period}]
			resTok, resCost := platTok, platCost
			if l.tenant {
				resTok, resCost = tenTok, tenCost
			}
			reason := ""
			switch {
			case l.tokens != nil && c.used+resTok+estTokens > *l.tokens:
				reason = aiusage.DenyTokens
			case l.costUSD != nil && !priced:
				reason = aiusage.DenyPriceMissing
			case l.costUSD != nil && c.cost+resCost+estCost > *l.costUSD:
				reason = aiusage.DenyCost
			}
			if reason != "" && (denial == nil || (!l.tenant && !denial.Platform)) {
				denial = &aiusage.BudgetError{Platform: !l.tenant, Period: l.period, Reason: reason}
			}
		}
		if denial != nil {
			var scope any
			if !denial.Platform {
				scope = r.TenantID
			}
			if _, err := q.Exec(ctx, `UPDATE ai_budget_counters SET denied = denied + 1 WHERE tenant_id IS NOT DISTINCT FROM $1::uuid AND period=$2 AND period_start=$3`,
				scope, string(denial.Period), denial.Period.Start(now)); err != nil {
				return err
			}
			_, err := q.Exec(ctx, `INSERT INTO ai_budget_calls (tenant_id, feature, provider, model, status, reason, expires_at, settled_at)
				VALUES ($1,$2,$3,$4,'denied',$5, now(), now())`, r.TenantID, trim(r.Feature, 60), trim(r.Provider, 40), trim(r.Model, 100),
				fmt.Sprintf("%s %s %s", denial.Scope(), denial.Period, denial.Reason))
			return err
		}
		var pinArg, poutArg any // nil = unpriced (NULL snapshot, NULL reserved cost)
		if priced {
			pinArg, poutArg = pin, pout
		}
		return q.QueryRow(ctx, `INSERT INTO ai_budget_calls (tenant_id, feature, provider, model, status, reserved_tokens,
			  price_input_usd_per_mtok, price_output_usd_per_mtok, reserved_cost_usd, expires_at)
			VALUES ($1,$2,$3,$4,'reserved',$5, $6::numeric, $7::numeric, `+costExpr("$8", "$9", "$6::numeric", "$7::numeric")+`, now() + $10::interval) RETURNING id`,
			r.TenantID, trim(r.Feature, 60), trim(r.Provider, 40), trim(r.Model, 100), estTokens, pinArg, poutArg, estIn, estOut,
			fmt.Sprintf("%d seconds", int(ttl.Seconds()))).Scan(&res.ID)
	})
	if err != nil {
		return aiusage.Reservation{}, err
	}
	if denial != nil {
		return aiusage.Reservation{}, denial // crossings of the sweep are already audited and logged
	}
	return res, nil
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Settle replaces the reservation by the reported usage priced with the reservation's own price snapshot, adds it to the four
// counters and reports first-time threshold crossings (each also written as an audit event). A call that is no longer 'reserved'
// (already settled, or expired and charged at its reserved value) is a no-op.
func (s *PostgresBudget) Settle(ctx context.Context, id uuid.UUID, inputTokens, outputTokens int, callErr error) ([]aiusage.Crossing, error) {
	in, out := int64(max(inputTokens, 0)), int64(max(outputTokens, 0))
	var crossings []aiusage.Crossing
	err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if err := coordinate(ctx, q); err != nil {
			return err
		}
		var tenantID uuid.UUID
		var created time.Time
		err := q.QueryRow(ctx, `SELECT tenant_id, created_at FROM ai_budget_calls WHERE id=$1 AND status='reserved'`, id).Scan(&tenantID, &created)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `SELECT 1 FROM ai_budget_counters WHERE tenant_id IS NULL AND
			((period='day' AND period_start=$1) OR (period='month' AND period_start=$2)) ORDER BY period FOR UPDATE`,
			aiusage.PeriodDay.Start(created), aiusage.PeriodMonth.Start(created)); err != nil {
			return err
		}
		status, reason := "settled", ""
		if callErr != nil {
			status, reason = "released", trim(callErr.Error(), 200)
		}
		tag, err := q.Exec(ctx, `UPDATE ai_budget_calls SET status=$2, input_tokens=$3::bigint, output_tokens=$4::bigint, reason=$5, settled_at=now(),
			cost_usd = CASE WHEN price_input_usd_per_mtok IS NULL THEN NULL ELSE `+costExpr("$3::bigint", "$4::bigint", "price_input_usd_per_mtok", "price_output_usd_per_mtok")+` END
			WHERE id=$1 AND status='reserved'`, id, status, in, out, reason)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 { // charged as expired meanwhile
			return nil
		}
		tenantID, created, counters, err := chargeCall(ctx, q, id)
		if err != nil {
			return err
		}
		crossings, err = crossThresholds(ctx, q, tenantID, created, counters)
		return err
	})
	return crossings, err
}

// crossThresholds records the 80% / 100% crossings of the limits that apply to the counters just updated (once per period).
func crossThresholds(ctx context.Context, q platformdb.Querier, tenantID uuid.UUID, created time.Time, counters map[counterKey]counterRow) ([]aiusage.Crossing, error) {
	var crossings []aiusage.Crossing
	limits, err := loadLimits(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	ratios := map[counterKey]float64{}
	for _, l := range limits {
		k := counterKey{l.tenant, l.period}
		c := counters[k]
		if l.tokens != nil {
			ratios[k] = maxRatio(ratios[k], c.used, float64(*l.tokens))
		}
		if l.costUSD != nil {
			ratios[k] = maxRatioF(ratios[k], c.cost, *l.costUSD)
		}
	}
	for _, k := range []counterKey{{false, aiusage.PeriodDay}, {false, aiusage.PeriodMonth}, {true, aiusage.PeriodDay}, {true, aiusage.PeriodMonth}} {
		ratio, ok := ratios[k]
		if !ok {
			continue
		}
		c := counters[k]
		var scope *uuid.UUID
		if k.tenant {
			scope = &tenantID
		}
		start := k.period.Start(created)
		for _, lvl := range []struct {
			level   int
			at      float64
			already bool
			column  string
		}{{80, 0.8, c.alerted80, "alerted_80_at"}, {100, 1.0, c.alerted100, "alerted_100_at"}} {
			if lvl.already || ratio < lvl.at {
				continue
			}
			tag, err := q.Exec(ctx, `UPDATE ai_budget_counters SET `+lvl.column+` = now() WHERE tenant_id IS NOT DISTINCT FROM $1::uuid AND period=$2 AND period_start=$3 AND `+lvl.column+` IS NULL`,
				scope, string(k.period), start)
			if err != nil {
				return nil, err
			}
			if tag.RowsAffected() == 0 {
				continue
			}
			cr := aiusage.Crossing{Period: k.period, Level: lvl.level, Ratio: ratio}
			if scope != nil {
				cr.TenantID = *scope
			}
			crossings = append(crossings, cr)
			meta, _ := json.Marshal(map[string]any{"period": k.period, "period_start": start.Format("2006-01-02"), "level": lvl.level, "ratio": ratio})
			if _, err := q.Exec(ctx, `INSERT INTO audit_events (id, tenant_id, actor_id, action, resource_type, resource_id, outcome, correlation_id, metadata)
				VALUES ($1, $2, NULL, $3, 'ai_budget', $4, 'success', $5, $6)`,
				uuid.New(), scope, fmt.Sprintf("ai_budget.threshold_%d", lvl.level), string(k.period), uuid.NewString(), meta); err != nil {
				return nil, err
			}
		}
	}
	return crossings, nil
}

func maxRatio(cur float64, used int64, limit float64) float64 {
	if limit <= 0 {
		return max(cur, 1)
	}
	return max(cur, float64(used)/limit)
}

func maxRatioF(cur, used, limit float64) float64 {
	if limit <= 0 {
		return max(cur, 1)
	}
	return max(cur, used/limit)
}

func isOperator(ctx context.Context, q platformdb.Querier, actor uuid.UUID) error {
	var ok bool
	if err := q.QueryRow(ctx, `SELECT is_platform_operator($1)`, actor).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrNotOperator
	}
	return nil
}

func validLimit(period aiusage.Period, tokens *int64, costUSD *float64) error {
	if !period.Valid() || (tokens != nil && *tokens < 0) || (costUSD != nil && *costUSD < 0) {
		return ErrInvalidLimit
	}
	return nil
}

func audit(ctx context.Context, q platformdb.Querier, tenant *uuid.UUID, actor uuid.UUID, action string, meta map[string]any) error {
	b, _ := json.Marshal(meta)
	_, err := q.Exec(ctx, `INSERT INTO audit_events (id, tenant_id, actor_id, action, resource_type, resource_id, outcome, correlation_id, metadata)
		VALUES ($1, $2, $3, $4, 'ai_budget', $5, 'success', $6, $7)`, uuid.New(), tenant, actor, action, actor.String(), uuid.NewString(), b)
	return err
}

func upsertLimit(ctx context.Context, q platformdb.Querier, actor uuid.UUID, tenant *uuid.UUID, setBy string, period aiusage.Period, tokens *int64, costUSD *float64) error {
	if tokens == nil && costUSD == nil {
		_, err := q.Exec(ctx, `DELETE FROM ai_budget_limits WHERE tenant_id IS NOT DISTINCT FROM $1::uuid AND set_by=$2 AND period=$3`, tenant, setBy, string(period))
		return err
	}
	_, err := q.Exec(ctx, `INSERT INTO ai_budget_limits (tenant_id, set_by, period, max_tokens, max_cost_usd, updated_by, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,now())
		ON CONFLICT (tenant_id, set_by, period) DO UPDATE SET max_tokens=EXCLUDED.max_tokens, max_cost_usd=EXCLUDED.max_cost_usd,
		  updated_by=EXCLUDED.updated_by, updated_at=now()`, tenant, setBy, string(period), tokens, costUSD, actor)
	return err
}

// SetOperatorLimit sets (or, with both values nil, removes) the platform limit (tenant nil) or an organization's ceiling. The
// operator check is repeated here inside the system session: the handler's check is never trusted alone.
func (s *PostgresBudget) SetOperatorLimit(ctx context.Context, actor uuid.UUID, tenant *uuid.UUID, period aiusage.Period, tokens *int64, costUSD *float64) error {
	if err := validLimit(period, tokens, costUSD); err != nil {
		return err
	}
	return s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if err := isOperator(ctx, q, actor); err != nil {
			return err
		}
		if err := upsertLimit(ctx, q, actor, tenant, aiusage.SetByOperator, period, tokens, costUSD); err != nil {
			return err
		}
		return audit(ctx, q, tenant, actor, "ai_budget.limit_set", map[string]any{"set_by": "operator", "period": period, "max_tokens": tokens, "max_cost_usd": costUSD})
	})
}

// SetTenantLimit sets (or removes) an organization's own limit. The caller (HTTP handler) already authorized the actor with
// tenant.manage on tenantID resolved by the server; the value can never exceed the operator's ceiling for the same period.
func (s *PostgresBudget) SetTenantLimit(ctx context.Context, actor, tenantID uuid.UUID, period aiusage.Period, tokens *int64, costUSD *float64) error {
	if err := validLimit(period, tokens, costUSD); err != nil {
		return err
	}
	return s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		// defense in depth: the actor must still be an active administrator of the organization
		var admin bool
		if err := q.QueryRow(ctx, `SELECT has_active_admin_membership($1, $2)`, tenantID, actor).Scan(&admin); err != nil {
			return err
		}
		if !admin {
			return ErrNotOperator
		}
		var ceilTok *int64
		var ceilCost *float64
		err := q.QueryRow(ctx, `SELECT max_tokens, max_cost_usd::float8 FROM ai_budget_limits WHERE tenant_id=$1 AND set_by='operator' AND period=$2`, tenantID, string(period)).
			Scan(&ceilTok, &ceilCost)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// every applicable row is enforced (the effective limit is the lowest), so only a value above the ceiling is refused
		if (ceilTok != nil && tokens != nil && *tokens > *ceilTok) || (ceilCost != nil && costUSD != nil && *costUSD > *ceilCost) {
			return ErrAboveCeiling
		}
		if err := upsertLimit(ctx, q, actor, &tenantID, aiusage.SetByTenant, period, tokens, costUSD); err != nil {
			return err
		}
		return audit(ctx, q, &tenantID, actor, "ai_budget.limit_set", map[string]any{"set_by": "tenant", "period": period, "max_tokens": tokens, "max_cost_usd": costUSD})
	})
}

// SetPrice sets the price of a model (US$ per million tokens). Only an operator. Prices are never seeded by OMNIRA.
func (s *PostgresBudget) SetPrice(ctx context.Context, actor uuid.UUID, provider, model string, inPerM, outPerM float64) error {
	provider, model = strings.TrimSpace(strings.ToLower(provider)), strings.TrimSpace(model)
	if provider == "" || model == "" || len(provider) > 40 || len(model) > 100 || inPerM < 0 || outPerM < 0 {
		return ErrInvalidLimit
	}
	return s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if err := isOperator(ctx, q, actor); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO ai_model_prices (provider, model, input_usd_per_mtok, output_usd_per_mtok, updated_by, updated_at) VALUES ($1,$2,$3,$4,$5,now())
			ON CONFLICT (provider, model) DO UPDATE SET input_usd_per_mtok=EXCLUDED.input_usd_per_mtok, output_usd_per_mtok=EXCLUDED.output_usd_per_mtok,
			  updated_by=EXCLUDED.updated_by, updated_at=now()`, provider, model, inPerM, outPerM, actor); err != nil {
			return err
		}
		return audit(ctx, q, nil, actor, "ai_budget.price_set", map[string]any{"provider": provider, "model": model, "input": inPerM, "output": outPerM})
	})
}

// DeletePrice makes a model's price unknown again.
func (s *PostgresBudget) DeletePrice(ctx context.Context, actor uuid.UUID, provider, model string) error {
	return s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if err := isOperator(ctx, q, actor); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `DELETE FROM ai_model_prices WHERE provider=$1 AND model=$2`, strings.ToLower(strings.TrimSpace(provider)), strings.TrimSpace(model)); err != nil {
			return err
		}
		return audit(ctx, q, nil, actor, "ai_budget.price_deleted", map[string]any{"provider": provider, "model": model})
	})
}

// SetBilled records what the provider invoiced for a month (reconciliation with the internal estimate; not billing).
func (s *PostgresBudget) SetBilled(ctx context.Context, actor uuid.UUID, provider string, month time.Time, amountUSD float64, note string) error {
	provider = strings.TrimSpace(strings.ToLower(provider))
	if provider == "" || len(provider) > 40 || amountUSD < 0 || len(note) > 300 {
		return ErrInvalidLimit
	}
	return s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if err := isOperator(ctx, q, actor); err != nil {
			return err
		}
		if _, err := q.Exec(ctx, `INSERT INTO ai_billed_amounts (provider, month, amount_usd, note, recorded_by, recorded_at) VALUES ($1,$2,$3,$4,$5,now())
			ON CONFLICT (provider, month) DO UPDATE SET amount_usd=EXCLUDED.amount_usd, note=EXCLUDED.note, recorded_by=EXCLUDED.recorded_by, recorded_at=now()`,
			provider, aiusage.PeriodMonth.Start(month), amountUSD, note, actor); err != nil {
			return err
		}
		return audit(ctx, q, nil, actor, "ai_budget.billed_set", map[string]any{"provider": provider, "month": aiusage.PeriodMonth.Start(month).Format("2006-01"), "amount_usd": amountUSD})
	})
}

func scanLimits(rows pgx.Rows) ([]aiusage.Limit, error) {
	defer rows.Close()
	out := []aiusage.Limit{}
	for rows.Next() {
		var l aiusage.Limit
		var p string
		if err := rows.Scan(&l.TenantID, &l.SetBy, &p, &l.MaxTokens, &l.MaxCostUSD, &l.UpdatedAt); err != nil {
			return nil, err
		}
		l.Period = aiusage.Period(p)
		out = append(out, l)
	}
	return out, rows.Err()
}

const limitCols = `tenant_id, set_by, period, max_tokens, max_cost_usd::float8, updated_at`

func readUsage(ctx context.Context, q platformdb.Querier, tenant *uuid.UUID, period aiusage.Period, now time.Time) (aiusage.Usage, error) {
	u := aiusage.Usage{PeriodStart: period.Start(now)}
	err := q.QueryRow(ctx, `SELECT calls, denied, used_tokens, used_cost_usd::float8, unpriced_calls FROM ai_budget_counters
		WHERE tenant_id IS NOT DISTINCT FROM $1::uuid AND period=$2 AND period_start=$3`, tenant, string(period), u.PeriodStart).
		Scan(&u.Calls, &u.Denied, &u.UsedTokens, &u.UsedCostUSD, &u.UnpricedCalls)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, nil
	}
	return u, err
}

// TenantOverview reads an organization's limits and usage IN THE CALLER'S SESSION (ctx must carry it): RLS shows the rows only
// to an active administrator of that organization; anyone else gets an empty overview.
func (s *PostgresBudget) TenantOverview(ctx context.Context, tenantID uuid.UUID, now time.Time) (aiusage.TenantOverview, error) {
	q := platformdb.QuerierFromContext(ctx, s.pool)
	var ov aiusage.TenantOverview
	rows, err := q.Query(ctx, `SELECT `+limitCols+` FROM ai_budget_limits WHERE tenant_id=$1 ORDER BY set_by, period`, tenantID)
	if err != nil {
		return ov, err
	}
	if ov.Limits, err = scanLimits(rows); err != nil {
		return ov, err
	}
	if ov.Day, err = readUsage(ctx, q, &tenantID, aiusage.PeriodDay, now); err != nil {
		return ov, err
	}
	ov.Month, err = readUsage(ctx, q, &tenantID, aiusage.PeriodMonth, now)
	return ov, err
}

// PlatformOverview is the operator's view: platform limits and usage, every organization's month, prices and billed amounts.
func (s *PostgresBudget) PlatformOverview(ctx context.Context, actor uuid.UUID, now time.Time) (aiusage.PlatformOverview, error) {
	var ov aiusage.PlatformOverview
	ov.RequireBudget = s.requireBudget
	ov.BlockedReasons = []string{}
	ov.UnpricedModels = []aiusage.ModelRef{}
	err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if err := isOperator(ctx, q, actor); err != nil {
			return err
		}
		rows, err := q.Query(ctx, `SELECT `+limitCols+` FROM ai_budget_limits ORDER BY tenant_id NULLS FIRST, set_by, period`)
		if err != nil {
			return err
		}
		all, err := scanLimits(rows)
		if err != nil {
			return err
		}
		byTenant := map[uuid.UUID][]aiusage.Limit{}
		ov.Limits = []aiusage.Limit{}
		for _, l := range all {
			if l.TenantID == nil {
				ov.Limits = append(ov.Limits, l)
			} else {
				byTenant[*l.TenantID] = append(byTenant[*l.TenantID], l)
			}
		}
		if ov.Day, err = readUsage(ctx, q, nil, aiusage.PeriodDay, now); err != nil {
			return err
		}
		if ov.Month, err = readUsage(ctx, q, nil, aiusage.PeriodMonth, now); err != nil {
			return err
		}
		// why the paid AI is blocked (OMNIRA_AI_REQUIRE_BUDGET): no platform limit, and/or a model called in the last 30 days without a price
		if s.requireBudget {
			if len(ov.Limits) == 0 {
				ov.BlockedReasons = append(ov.BlockedReasons, aiusage.DenyNotConfigured)
			}
			mrows, err := q.Query(ctx, `SELECT DISTINCT c.provider, c.model FROM ai_budget_calls c
				WHERE c.created_at > now() - interval '30 days' AND NOT EXISTS (SELECT 1 FROM ai_model_prices p WHERE p.provider=c.provider AND p.model=c.model)
				ORDER BY 1, 2 LIMIT 50`)
			if err != nil {
				return err
			}
			for mrows.Next() {
				var m aiusage.ModelRef
				if err := mrows.Scan(&m.Provider, &m.Model); err != nil {
					mrows.Close()
					return err
				}
				ov.UnpricedModels = append(ov.UnpricedModels, m)
			}
			mrows.Close()
			if err := mrows.Err(); err != nil {
				return err
			}
			if len(ov.UnpricedModels) > 0 {
				ov.BlockedReasons = append(ov.BlockedReasons, aiusage.DenyPriceMissing)
			}
		}
		month := aiusage.PeriodMonth.Start(now)
		rows, err = q.Query(ctx, `SELECT t.id, t.legal_name, COALESCE(c.calls,0), COALESCE(c.denied,0), COALESCE(c.used_tokens,0), COALESCE(c.used_cost_usd,0)::float8, COALESCE(c.unpriced_calls,0)
			FROM tenants t LEFT JOIN ai_budget_counters c ON c.tenant_id=t.id AND c.period='month' AND c.period_start=$1
			ORDER BY COALESCE(c.used_tokens,0) DESC, t.legal_name LIMIT 500`, month)
		if err != nil {
			return err
		}
		ov.Tenants = []aiusage.TenantLine{}
		for rows.Next() {
			var tl aiusage.TenantLine
			tl.Month.PeriodStart = month
			if err := rows.Scan(&tl.TenantID, &tl.Name, &tl.Month.Calls, &tl.Month.Denied, &tl.Month.UsedTokens, &tl.Month.UsedCostUSD, &tl.Month.UnpricedCalls); err != nil {
				rows.Close()
				return err
			}
			tl.Limits = byTenant[tl.TenantID]
			if tl.Limits == nil {
				tl.Limits = []aiusage.Limit{}
			}
			ov.Tenants = append(ov.Tenants, tl)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = q.Query(ctx, `SELECT provider, model, input_usd_per_mtok::float8, output_usd_per_mtok::float8, updated_at FROM ai_model_prices ORDER BY provider, model`)
		if err != nil {
			return err
		}
		ov.Prices = []aiusage.Price{}
		for rows.Next() {
			var p aiusage.Price
			if err := rows.Scan(&p.Provider, &p.Model, &p.InputPerM, &p.OutputPerM, &p.UpdatedAt); err != nil {
				rows.Close()
				return err
			}
			ov.Prices = append(ov.Prices, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = q.Query(ctx, `SELECT provider, to_char(month,'YYYY-MM'), amount_usd::float8, note, recorded_at FROM ai_billed_amounts ORDER BY month DESC, provider LIMIT 24`)
		if err != nil {
			return err
		}
		defer rows.Close()
		ov.Billed = []aiusage.Billed{}
		for rows.Next() {
			var b aiusage.Billed
			if err := rows.Scan(&b.Provider, &b.Month, &b.AmountUSD, &b.Note, &b.RecordedAt); err != nil {
				return err
			}
			ov.Billed = append(ov.Billed, b)
		}
		return rows.Err()
	})
	return ov, err
}
