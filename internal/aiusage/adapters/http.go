package adapters

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/aiusage"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/ratelimit"
)

// EstimateNotice is shown next to every cost: the figures are OMNIRA's own estimate, not the provider's invoice.
const EstimateNotice = "Valores estimados pela OMNIRA a partir dos tokens informados pelo provedor e dos preços cadastrados aqui. " +
	"Não são o valor faturado pelo provedor; confira a fatura do provedor. Sem preço cadastrado, o custo fica \"desconhecido\"."

// OperatorHandler is the admin console's AI budget page (platform-wide, never tenant-scoped). Authority is IsPlatformOperator
// from the caller's own session; anyone else gets the uniform 404 (no enumeration oracle). The store re-checks inside the
// system session before every write.
type OperatorHandler struct {
	pool  *pgxpool.Pool
	store *PostgresBudget
	now   func() time.Time
}

func NewOperatorHandler(pool *pgxpool.Pool, store *PostgresBudget) *OperatorHandler {
	return &OperatorHandler{pool: pool, store: store, now: time.Now}
}

func (h *OperatorHandler) scope(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	principal, err := authn.FromContext(r.Context())
	if err != nil || principal.UserID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return uuid.Nil, false
	}
	if !ratelimit.EnforceUser(w, r, principal.UserID) {
		return uuid.Nil, false
	}
	var isOp bool
	if err := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(), `SELECT is_platform_operator($1)`, principal.UserID).Scan(&isOp); err != nil {
		log.Printf("aiusage: operator check: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return uuid.Nil, false
	}
	if !isOp {
		http.Error(w, "not found", http.StatusNotFound)
		return uuid.Nil, false
	}
	return principal.UserID, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError maps the administration errors (shared with the organization's Settings handler).
func WriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, aiusage.ErrNotOperator):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, aiusage.ErrAboveCeiling):
		http.Error(w, "the limit is above the ceiling set by the platform operator", http.StatusUnprocessableEntity)
	case errors.Is(err, aiusage.ErrInvalidLimit):
		http.Error(w, "invalid value", http.StatusBadRequest)
	default:
		log.Printf("aiusage: budget admin: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// Get: GET /api/v1/platform/ai-budget
func (h *OperatorHandler) Get(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.scope(w, r)
	if !ok {
		return
	}
	h.respond(w, r, actor)
}

func (h *OperatorHandler) respond(w http.ResponseWriter, r *http.Request, actor uuid.UUID) {
	ov, err := h.store.PlatformOverview(r.Context(), actor, h.now())
	if err != nil {
		WriteError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"overview": ov, "notice": EstimateNotice, "periods_timezone": "UTC"})
}

// LimitRequest sets a limit; both values null removes it.
type LimitRequest struct {
	TenantID   *uuid.UUID `json:"tenant_id"`
	Period     string     `json:"period"`
	MaxTokens  *int64     `json:"max_tokens"`
	MaxCostUSD *float64   `json:"max_cost_usd"`
}

// PutLimit: PUT /api/v1/platform/ai-budget/limits — the platform limit (tenant_id null) or an organization's ceiling.
func (h *OperatorHandler) PutLimit(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.scope(w, r)
	if !ok {
		return
	}
	var req LimitRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := h.store.SetOperatorLimit(r.Context(), actor, req.TenantID, aiusage.Period(req.Period), req.MaxTokens, req.MaxCostUSD); err != nil {
		WriteError(w, err)
		return
	}
	h.respond(w, r, actor)
}

type priceRequest struct {
	Provider   string  `json:"provider"`
	Model      string  `json:"model"`
	InputPerM  float64 `json:"input_usd_per_million_tokens"`
	OutputPerM float64 `json:"output_usd_per_million_tokens"`
}

// PutPrice: PUT /api/v1/platform/ai-budget/prices
func (h *OperatorHandler) PutPrice(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.scope(w, r)
	if !ok {
		return
	}
	var req priceRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := h.store.SetPrice(r.Context(), actor, req.Provider, req.Model, req.InputPerM, req.OutputPerM); err != nil {
		WriteError(w, err)
		return
	}
	h.respond(w, r, actor)
}

// DeletePrice: DELETE /api/v1/platform/ai-budget/prices?provider=...&model=...
func (h *OperatorHandler) DeletePrice(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.scope(w, r)
	if !ok {
		return
	}
	if err := h.store.DeletePrice(r.Context(), actor, r.URL.Query().Get("provider"), r.URL.Query().Get("model")); err != nil {
		WriteError(w, err)
		return
	}
	h.respond(w, r, actor)
}

type billedRequest struct {
	Provider  string  `json:"provider"`
	Month     string  `json:"month"` // YYYY-MM
	AmountUSD float64 `json:"amount_usd"`
	Note      string  `json:"note"`
}

// PutBilled: PUT /api/v1/platform/ai-budget/billed — what the provider invoiced for a month (reconciliation only).
func (h *OperatorHandler) PutBilled(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.scope(w, r)
	if !ok {
		return
	}
	var req billedRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	month, err := time.Parse("2006-01", req.Month)
	if err != nil {
		http.Error(w, "invalid month (use YYYY-MM)", http.StatusBadRequest)
		return
	}
	if err := h.store.SetBilled(r.Context(), actor, req.Provider, month, req.AmountUSD, req.Note); err != nil {
		WriteError(w, err)
		return
	}
	h.respond(w, r, actor)
}
