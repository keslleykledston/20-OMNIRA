package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/aiusage"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

var (
	// ErrNotOperator: the actor is not an active platform operator (the handler answers the uniform 404).
	ErrNotOperator = errors.New("aiusage: not a platform operator")
	// ErrAboveCeiling: an organization's own limit above the ceiling the operator gave it.
	ErrAboveCeiling = errors.New("aiusage: the limit is above the ceiling set by the platform operator")
	// ErrInvalidLimit: negative values or an unknown period.
	ErrInvalidLimit = errors.New("aiusage: invalid limit")
)

// PostgresBudget is the atomic accounting behind aiusage.Guard (migration 000228). Reserve/Settle run in a system session (the
// guard acts for the platform, not for a person); the read of an organization's overview runs in the CALLER's session so RLS
// decides what they see.
type PostgresBudget struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

var _ aiusage.BudgetStore = (*PostgresBudget)(nil)

func NewPostgresBudget(pool *pgxpool.Pool) *PostgresBudget {
	return &PostgresBudget{pool: pool, now: time.Now}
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

// price returns US$ per million tokens (in, out) and whether the model has a configured price.
func price(ctx context.Context, q platformdb.Querier, provider, model string) (float64, float64, bool, error) {
	var in, out float64
	err := q.QueryRow(ctx, `SELECT input_usd_per_mtok::float8, output_usd_per_mtok::float8 FROM ai_model_prices WHERE provider=$1 AND model=$2`, provider, model).Scan(&in, &out)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, false, nil
	}
	return in, out, err == nil, err
}

func cost(inPerM, outPerM float64, in, out int64) float64 {
	return (float64(in)*inPerM + float64(out)*outPerM) / 1_000_000
}

// Reserve: lock the four counters (platform day/month, tenant day/month — always in that order, so concurrent calls never
// deadlock), add the live reservations, check every limit, then record either the reservation or the refusal.
func (s *PostgresBudget) Reserve(ctx context.Context, r aiusage.ReserveRequest) (aiusage.Reservation, error) {
	if r.TenantID == uuid.Nil || r.Feature == "" {
		return aiusage.Reservation{}, aiusage.ErrUnattributed
	}
	now := s.now().UTC()
	day, month := aiusage.PeriodDay.Start(now), aiusage.PeriodMonth.Start(now)
	estTokens := int64(max(r.EstInputTokens, 0) + max(r.MaxOutputTokens, 0))
	ttl := r.TTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	var res aiusage.Reservation
	var denial *aiusage.BudgetError
	err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		if _, err := q.Exec(ctx, `INSERT INTO ai_budget_counters (tenant_id, period, period_start)
			VALUES (NULL,'day',$2),(NULL,'month',$3),($1,'day',$2),($1,'month',$3) ON CONFLICT DO NOTHING`, r.TenantID, day, month); err != nil {
			return err
		}
		counters := map[counterKey]counterRow{}
		rows, err := q.Query(ctx, `SELECT tenant_id IS NOT NULL, period, used_tokens, used_cost_usd::float8 FROM ai_budget_counters
			WHERE (tenant_id IS NULL OR tenant_id = $1) AND ((period='day' AND period_start=$2) OR (period='month' AND period_start=$3))
			ORDER BY tenant_id NULLS FIRST, period FOR UPDATE`, r.TenantID, day, month)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k counterKey
			var p string
			var c counterRow
			if err := rows.Scan(&k.tenant, &p, &c.used, &c.cost); err != nil {
				rows.Close()
				return err
			}
			k.period = aiusage.Period(p)
			counters[k] = c
		}
		rows.Close()
		if err := rows.Err(); err != nil {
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
		inP, outP, priced, err := price(ctx, q, r.Provider, r.Model)
		if err != nil {
			return err
		}
		estCost := cost(inP, outP, int64(max(r.EstInputTokens, 0)), int64(max(r.MaxOutputTokens, 0)))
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
			case l.costUSD != nil && c.cost+resCost+estCost > *l.costUSD+1e-9:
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
		var resCost *float64
		if priced {
			resCost = &estCost
		}
		return q.QueryRow(ctx, `INSERT INTO ai_budget_calls (tenant_id, feature, provider, model, status, reserved_tokens, reserved_cost_usd, expires_at)
			VALUES ($1,$2,$3,$4,'reserved',$5,$6, now() + $7::interval) RETURNING id`,
			r.TenantID, trim(r.Feature, 60), trim(r.Provider, 40), trim(r.Model, 100), estTokens, resCost, fmt.Sprintf("%d seconds", int(ttl.Seconds()))).Scan(&res.ID)
	})
	if err != nil {
		return aiusage.Reservation{}, err
	}
	if denial != nil {
		return aiusage.Reservation{}, denial
	}
	return res, nil
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Settle replaces the reservation by the reported usage, adds it to the four counters and reports first-time threshold crossings
// (each also written as an audit event). A call that is no longer 'reserved' (already settled) is a no-op.
func (s *PostgresBudget) Settle(ctx context.Context, id uuid.UUID, inputTokens, outputTokens int, callErr error) ([]aiusage.Crossing, error) {
	in, out := int64(max(inputTokens, 0)), int64(max(outputTokens, 0))
	var crossings []aiusage.Crossing
	err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		var tenantID uuid.UUID
		var created time.Time
		var provider, model string
		err := q.QueryRow(ctx, `SELECT tenant_id, created_at, provider, model FROM ai_budget_calls WHERE id=$1 AND status='reserved' FOR UPDATE`, id).
			Scan(&tenantID, &created, &provider, &model)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		inP, outP, priced, err := price(ctx, q, provider, model)
		if err != nil {
			return err
		}
		var callCost *float64
		addCost, unpriced := 0.0, 0
		if priced {
			c := cost(inP, outP, in, out)
			callCost, addCost = &c, c
		} else if in+out > 0 {
			unpriced = 1
		}
		status, reason := "settled", ""
		if callErr != nil {
			status, reason = "released", trim(callErr.Error(), 200)
		}
		if _, err := q.Exec(ctx, `UPDATE ai_budget_calls SET status=$2, input_tokens=$3, output_tokens=$4, cost_usd=$5, reason=$6, settled_at=now() WHERE id=$1`,
			id, status, in, out, callCost, reason); err != nil {
			return err
		}
		day, month := aiusage.PeriodDay.Start(created), aiusage.PeriodMonth.Start(created)
		counters := map[counterKey]counterRow{}
		for _, k := range []struct {
			tenant *uuid.UUID
			period aiusage.Period
			start  time.Time
		}{{nil, aiusage.PeriodDay, day}, {nil, aiusage.PeriodMonth, month}, {&tenantID, aiusage.PeriodDay, day}, {&tenantID, aiusage.PeriodMonth, month}} {
			var c counterRow
			if err := q.QueryRow(ctx, `INSERT INTO ai_budget_counters AS c (tenant_id, period, period_start, calls, used_tokens, used_cost_usd, unpriced_calls)
				VALUES ($1,$2,$3,1,$4,$5,$6)
				ON CONFLICT (tenant_id, period, period_start) DO UPDATE SET calls = c.calls + 1, used_tokens = c.used_tokens + EXCLUDED.used_tokens,
				  used_cost_usd = c.used_cost_usd + EXCLUDED.used_cost_usd, unpriced_calls = c.unpriced_calls + EXCLUDED.unpriced_calls
				RETURNING used_tokens, used_cost_usd::float8, alerted_80_at IS NOT NULL, alerted_100_at IS NOT NULL`,
				k.tenant, string(k.period), k.start, in+out, addCost, unpriced).Scan(&c.used, &c.cost, &c.alerted80, &c.alerted100); err != nil {
				return err
			}
			counters[counterKey{k.tenant != nil, k.period}] = c
		}
		limits, err := loadLimits(ctx, q, tenantID)
		if err != nil {
			return err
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
					return err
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
					return err
				}
			}
		}
		return nil
	})
	return crossings, err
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
		month := aiusage.PeriodMonth.Start(now)
		rows, err = q.Query(ctx, `SELECT t.id, t.legal_name, COALESCE(c.calls,0), COALESCE(c.denied,0), COALESCE(c.used_tokens,0), COALESCE(c.used_cost_usd,0)::float8, COALESCE(c.unpriced_calls,0)
			FROM tenants t LEFT JOIN ai_budget_counters c ON c.tenant_id=t.id AND c.period='month' AND c.period_start=$1
			WHERE c.tenant_id IS NOT NULL OR EXISTS (SELECT 1 FROM ai_budget_limits l WHERE l.tenant_id=t.id)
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
