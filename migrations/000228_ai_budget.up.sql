-- AI cost control (simp/ai-cost): every call to the PLATFORM's AI key passes one guard (internal/aiusage.Guard) that reserves budget
-- before the call and settles it with the tokens the provider reported. Limits per organization and for the whole platform, per day
-- and/or per month (UTC), in tokens and/or estimated US$. Costs are INTERNAL ESTIMATES from prices an operator typed in; with no
-- price the cost is unknown (NULL), and a token limit still works. Nothing here is billing.
SET LOCAL lock_timeout = '5s';

-- Price per model, typed by a platform operator. No row = price unknown. Never seeded: OMNIRA does not invent prices.
CREATE TABLE ai_model_prices (
  provider            TEXT NOT NULL CHECK (char_length(provider) BETWEEN 1 AND 40),
  model               TEXT NOT NULL CHECK (char_length(model) BETWEEN 1 AND 100),
  input_usd_per_mtok  NUMERIC(12,6) NOT NULL CHECK (input_usd_per_mtok >= 0),
  output_usd_per_mtok NUMERIC(12,6) NOT NULL CHECK (output_usd_per_mtok >= 0),
  updated_by          UUID,
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (provider, model)
);

-- A limit. tenant_id NULL = the whole platform (only an operator sets it). set_by='operator' on a tenant is the ceiling the operator
-- gives that organization; set_by='tenant' is the organization's own limit, never above the ceiling. Every applicable row must hold.
CREATE TABLE ai_budget_limits (
  id           UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id    UUID REFERENCES tenants(id) ON DELETE CASCADE,
  set_by       TEXT NOT NULL CHECK (set_by IN ('operator', 'tenant')),
  period       TEXT NOT NULL CHECK (period IN ('day', 'month')),
  max_tokens   BIGINT CHECK (max_tokens IS NULL OR max_tokens >= 0),
  max_cost_usd NUMERIC(14,6) CHECK (max_cost_usd IS NULL OR max_cost_usd >= 0),
  updated_by   UUID,
  updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (tenant_id IS NOT NULL OR set_by = 'operator'),
  CHECK (max_tokens IS NOT NULL OR max_cost_usd IS NOT NULL),
  UNIQUE NULLS NOT DISTINCT (tenant_id, set_by, period)
);

-- Settled consumption per scope and period (tenant_id NULL = platform). Updated only by the guard, under row lock.
CREATE TABLE ai_budget_counters (
  tenant_id      UUID REFERENCES tenants(id) ON DELETE CASCADE,
  period         TEXT NOT NULL CHECK (period IN ('day', 'month')),
  period_start   DATE NOT NULL,
  calls          INT NOT NULL DEFAULT 0 CHECK (calls >= 0),
  denied         INT NOT NULL DEFAULT 0 CHECK (denied >= 0),
  used_tokens    BIGINT NOT NULL DEFAULT 0 CHECK (used_tokens >= 0),
  used_cost_usd  NUMERIC(24,12) NOT NULL DEFAULT 0 CHECK (used_cost_usd >= 0),
  unpriced_calls INT NOT NULL DEFAULT 0 CHECK (unpriced_calls >= 0), -- calls whose model had no price: their cost is not in used_cost_usd
  alerted_80_at  TIMESTAMPTZ,
  alerted_100_at TIMESTAMPTZ,
  UNIQUE NULLS NOT DISTINCT (tenant_id, period, period_start)
);

-- One row per guarded call: the reservation, then what the provider reported. 'denied' = refused by a limit (nothing was sent).
CREATE TABLE ai_budget_calls (
  id                UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id         UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  feature           TEXT NOT NULL CHECK (char_length(feature) BETWEEN 1 AND 60),
  provider          TEXT NOT NULL CHECK (char_length(provider) BETWEEN 1 AND 40),
  model             TEXT NOT NULL DEFAULT '' CHECK (char_length(model) <= 100),
  -- expired = never settled before expires_at (settle failed / process died): charged at the RESERVED value, never dropped
  status            TEXT NOT NULL CHECK (status IN ('reserved', 'settled', 'released', 'denied', 'expired')),
  reserved_tokens   BIGINT NOT NULL DEFAULT 0 CHECK (reserved_tokens >= 0),
  reserved_cost_usd NUMERIC(24,12) CHECK (reserved_cost_usd IS NULL OR reserved_cost_usd >= 0),
  -- price snapshot taken at reservation (NULL = unpriced); the settle uses it, so a price change during the call changes nothing
  price_input_usd_per_mtok  NUMERIC(12,6) CHECK (price_input_usd_per_mtok IS NULL OR price_input_usd_per_mtok >= 0),
  price_output_usd_per_mtok NUMERIC(12,6) CHECK (price_output_usd_per_mtok IS NULL OR price_output_usd_per_mtok >= 0),
  CHECK ((price_input_usd_per_mtok IS NULL) = (price_output_usd_per_mtok IS NULL)),
  input_tokens      INT NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
  output_tokens     INT NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
  -- NULL = price unknown. Costs keep 12 decimals and are rounded UP (a priced call with tokens never costs zero)
  cost_usd          NUMERIC(24,12) CHECK (cost_usd IS NULL OR cost_usd >= 0),
  reason            TEXT NOT NULL DEFAULT '' CHECK (char_length(reason) <= 200),
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at        TIMESTAMPTZ NOT NULL,                                   -- a reservation never settled stops counting here
  settled_at        TIMESTAMPTZ
);
CREATE INDEX ai_budget_calls_live_idx ON ai_budget_calls (tenant_id, expires_at) WHERE status = 'reserved';
CREATE INDEX ai_budget_calls_tenant_idx ON ai_budget_calls (tenant_id, created_at DESC);

-- What the provider actually invoiced for a month, typed by an operator, to compare with the internal estimate. Not billing.
CREATE TABLE ai_billed_amounts (
  provider    TEXT NOT NULL CHECK (char_length(provider) BETWEEN 1 AND 40),
  month       DATE NOT NULL CHECK (extract(day FROM month) = 1),
  amount_usd  NUMERIC(14,2) NOT NULL CHECK (amount_usd >= 0),
  note        TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 300),
  recorded_by UUID,
  recorded_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (provider, month)
);

-- RLS: writes only by the system session (the guard, or a handler that already authorized the caller); a tenant administrator reads
-- only the rows of their own organization; platform rows (tenant_id NULL), prices and billed amounts only by the system session.
ALTER TABLE ai_model_prices ENABLE ROW LEVEL SECURITY;
ALTER TABLE ai_model_prices FORCE ROW LEVEL SECURITY;
CREATE POLICY ai_model_prices_system ON ai_model_prices FOR ALL USING (is_system_admin()) WITH CHECK (is_system_admin());

ALTER TABLE ai_billed_amounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE ai_billed_amounts FORCE ROW LEVEL SECURITY;
CREATE POLICY ai_billed_amounts_system ON ai_billed_amounts FOR ALL USING (is_system_admin()) WITH CHECK (is_system_admin());

ALTER TABLE ai_budget_limits ENABLE ROW LEVEL SECURITY;
ALTER TABLE ai_budget_limits FORCE ROW LEVEL SECURITY;
CREATE POLICY ai_budget_limits_read ON ai_budget_limits FOR SELECT
  USING (is_system_admin() OR (tenant_id IS NOT NULL AND has_active_admin_membership(tenant_id, current_user_id())));
CREATE POLICY ai_budget_limits_write ON ai_budget_limits FOR ALL USING (is_system_admin()) WITH CHECK (is_system_admin());

ALTER TABLE ai_budget_counters ENABLE ROW LEVEL SECURITY;
ALTER TABLE ai_budget_counters FORCE ROW LEVEL SECURITY;
CREATE POLICY ai_budget_counters_read ON ai_budget_counters FOR SELECT
  USING (is_system_admin() OR (tenant_id IS NOT NULL AND has_active_admin_membership(tenant_id, current_user_id())));
CREATE POLICY ai_budget_counters_write ON ai_budget_counters FOR ALL USING (is_system_admin()) WITH CHECK (is_system_admin());

ALTER TABLE ai_budget_calls ENABLE ROW LEVEL SECURITY;
ALTER TABLE ai_budget_calls FORCE ROW LEVEL SECURITY;
CREATE POLICY ai_budget_calls_read ON ai_budget_calls FOR SELECT
  USING (is_system_admin() OR has_active_admin_membership(tenant_id, current_user_id()));
CREATE POLICY ai_budget_calls_write ON ai_budget_calls FOR ALL USING (is_system_admin()) WITH CHECK (is_system_admin());

GRANT SELECT, INSERT, UPDATE, DELETE ON ai_model_prices, ai_budget_limits, ai_billed_amounts TO omnira_app;
GRANT SELECT, INSERT, UPDATE ON ai_budget_counters, ai_budget_calls TO omnira_app;
