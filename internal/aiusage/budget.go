package aiusage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// Budget control of the PLATFORM's AI key (simp/ai-cost, docs/ops/INTELLIGENCE.md). Every call goes through Guard (guard.go):
// reserve before, settle after. Costs are internal estimates from operator-typed prices, never the provider's invoice.

// Period of a limit. Periods are calendar UTC: a day starts at 00:00 UTC, a month on day 1 00:00 UTC.
type Period string

const (
	PeriodDay   Period = "day"
	PeriodMonth Period = "month"
)

func (p Period) Valid() bool { return p == PeriodDay || p == PeriodMonth }

// Start is the first day of the period that contains t (UTC).
func (p Period) Start(t time.Time) time.Time {
	u := t.UTC()
	if p == PeriodDay {
		return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	}
	return time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// Who set a limit.
const (
	SetByOperator = "operator"
	SetByTenant   = "tenant"
)

// Reasons a call is refused.
const (
	DenyTokens       = "tokens"        // the token limit would be crossed
	DenyCost         = "cost"          // the estimated cost limit would be crossed
	DenyPriceMissing = "price_missing" // a cost limit exists but the model has no price: the guard cannot bound it, so it refuses
	// DenyNotConfigured: the platform has no limit at all (no row with tenant NULL and max_tokens or max_cost_usd), so the paid AI
	// stays blocked until the operator sets one (OMNIRA_AI_REQUIRE_BUDGET, default on). With a limit but no price for the model the
	// reason is DenyPriceMissing. Both are ErrBudgetExceeded: consumers degrade as when AI is off.
	DenyNotConfigured = "budget_not_configured"
)

// ErrBudgetExceeded is the typed error every consumer checks with errors.Is: a limit refused the call; nothing was sent to the
// provider. Consumers degrade exactly as they do when AI is off (the platform keeps working without AI).
var ErrBudgetExceeded = errors.New("aiusage: AI budget limit reached")

// ErrUnattributed: a call without tenant or feature. The guard refuses it: every platform AI call must be attributable.
var ErrUnattributed = errors.New("aiusage: AI call without tenant or feature")

var (
	// ErrNotOperator: the actor may not change this (not an active platform operator / organization administrator).
	ErrNotOperator = errors.New("aiusage: not allowed to change the AI budget")
	// ErrAboveCeiling: an organization's own limit above the ceiling the operator gave it.
	ErrAboveCeiling = errors.New("aiusage: the limit is above the ceiling set by the platform operator")
	// ErrInvalidLimit: negative values, an unknown period or a malformed price.
	ErrInvalidLimit = errors.New("aiusage: invalid limit")
)

// BudgetError carries which limit refused the call. errors.Is(err, ErrBudgetExceeded) is true.
type BudgetError struct {
	Platform bool // the platform-wide limit (otherwise the organization's)
	Period   Period
	Reason   string
}

func (e *BudgetError) Error() string {
	scope := "organization"
	if e.Platform {
		scope = "platform"
	}
	return fmt.Sprintf("%s: %s %s limit (%s)", ErrBudgetExceeded.Error(), scope, e.Period, e.Reason)
}

func (e *BudgetError) Is(target error) bool { return target == ErrBudgetExceeded }

// Scope names a counter in metrics and logs ("platform" / "tenant"); no tenant id goes into a metric label.
func (e *BudgetError) Scope() string {
	if e.Platform {
		return "platform"
	}
	return "tenant"
}

// ReserveRequest is one call about to be made.
type ReserveRequest struct {
	TenantID        uuid.UUID
	Feature         string
	Provider        string
	Model           string
	EstInputTokens  int
	MaxOutputTokens int
	TTL             time.Duration // after this the reservation stops counting even if never settled (a crashed process)
}

// Reservation is the handle returned by Reserve.
type Reservation struct {
	ID uuid.UUID
	// Crossings are thresholds crossed while Reserve charged expired reservations (already audited by the store).
	Crossings []Crossing
}

// Crossing is a threshold crossed for the first time in a period (once per scope, period and level).
type Crossing struct {
	TenantID uuid.UUID // uuid.Nil = platform
	Period   Period
	Level    int // 80 or 100
	Ratio    float64
}

// BudgetStore is the atomic accounting behind the guard (Postgres in production).
type BudgetStore interface {
	// Reserve checks every applicable limit and, when all hold, reserves the estimate. A refusal returns a *BudgetError and
	// is itself recorded. It must be atomic against concurrent reservations.
	Reserve(ctx context.Context, r ReserveRequest) (Reservation, error)
	// Settle replaces the reservation by what the provider reported (success or not: a failed call frees the reservation and
	// counts only the tokens the provider reported). Idempotent. Returns the thresholds this call crossed.
	Settle(ctx context.Context, id uuid.UUID, inputTokens, outputTokens int, callErr error) ([]Crossing, error)
}

// GuardMetrics are the Prometheus counters of the guard (see Counters).
type GuardMetrics interface {
	Call(outcome string) // allowed | denied | error | unattributed | store_error
	Denied(scope, reason string)
	Crossed(scope string, level int)
}

// Limit is one configured limit. TenantID nil = the platform.
type Limit struct {
	TenantID   *uuid.UUID `json:"tenant_id"`
	SetBy      string     `json:"set_by"`
	Period     Period     `json:"period"`
	MaxTokens  *int64     `json:"max_tokens"`
	MaxCostUSD *float64   `json:"max_cost_usd"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

// Usage is the settled consumption of one scope in one period. UsedCostUSD only sums priced calls; UnpricedCalls says how many
// calls are missing from it.
type Usage struct {
	PeriodStart   time.Time `json:"period_start"`
	Calls         int       `json:"calls"`
	Denied        int       `json:"denied"`
	UsedTokens    int64     `json:"used_tokens"`
	UsedCostUSD   float64   `json:"estimated_cost_usd"`
	UnpricedCalls int       `json:"unpriced_calls"`
}

// TenantOverview is what an organization administrator sees.
type TenantOverview struct {
	Limits []Limit `json:"limits"`
	Day    Usage   `json:"day"`
	Month  Usage   `json:"month"`
}

type Price struct {
	Provider   string    `json:"provider"`
	Model      string    `json:"model"`
	InputPerM  float64   `json:"input_usd_per_million_tokens"`
	OutputPerM float64   `json:"output_usd_per_million_tokens"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Billed struct {
	Provider   string    `json:"provider"`
	Month      string    `json:"month"` // YYYY-MM
	AmountUSD  float64   `json:"amount_usd"`
	Note       string    `json:"note"`
	RecordedAt time.Time `json:"recorded_at"`
}

type TenantLine struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Name     string    `json:"name"`
	Month    Usage     `json:"month"`
	Limits   []Limit   `json:"limits"`
}

// ModelRef names a provider/model pair (the key of ai_model_prices).
type ModelRef struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// PlatformOverview is what a platform operator sees. RequireBudget is OMNIRA_AI_REQUIRE_BUDGET: when true the paid AI is blocked
// while there is no platform limit (BlockedReasons has DenyNotConfigured) or while a model that was called has no price
// (DenyPriceMissing, UnpricedModels lists the models seen in the last 30 days without a price).
type PlatformOverview struct {
	RequireBudget  bool         `json:"require_budget"`
	BlockedReasons []string     `json:"blocked_reasons"`
	UnpricedModels []ModelRef   `json:"unpriced_models"`
	Limits         []Limit      `json:"limits"`
	Day            Usage        `json:"day"`
	Month          Usage        `json:"month"`
	Tenants        []TenantLine `json:"tenants"`
	Prices         []Price      `json:"prices"`
	Billed         []Billed     `json:"billed"`
}
