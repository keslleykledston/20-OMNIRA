package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/retention/application"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// PermissionManage: only people who manage the tenant configure retention, read the report, hold and erase (the same key as the AI integration settings).
const PermissionManage = "tenant.manage"

type Handler struct {
	pool  *pgxpool.Pool
	svc   *application.Service
	audit auditports.AuditEventRepository
}

func NewHandler(pool *pgxpool.Pool, svc *application.Service, audit auditports.AuditEventRepository) *Handler {
	return &Handler{pool: pool, svc: svc, audit: audit}
}

// Routes registers the handlers; wrap adds authentication and the tenant session. NOT delegable: a Hub agent never administers an instance's retention.
func (h *Handler) Routes(mux *http.ServeMux, wrap func(http.HandlerFunc) http.Handler) {
	const base = "/api/v1/tenants/{tenant_id}/retention"
	mux.Handle("GET "+base, wrap(h.Get))
	mux.Handle("PUT "+base, wrap(h.Put))
	mux.Handle("POST "+base+"/simulate", wrap(h.Simulate))
	mux.Handle("POST "+base+"/execute", wrap(h.Execute))
	mux.Handle("GET "+base+"/runs", wrap(h.Runs))
	mux.Handle("GET "+base+"/holds", wrap(h.Holds))
	mux.Handle("POST "+base+"/holds", wrap(h.CreateHold))
	mux.Handle("POST "+base+"/holds/{hold_id}/release", wrap(h.ReleaseHold))
}

// Auditor adapts the audit repository to the service port.
type Auditor struct {
	repo auditports.AuditEventRepository
}

func NewAuditor(repo auditports.AuditEventRepository) *Auditor { return &Auditor{repo: repo} }

func (a *Auditor) Event(ctx context.Context, tenant, actor uuid.UUID, action string, meta map[string]any) {
	ev, err := auditdomain.NewAuditEvent(tenant, actor, auditdomain.AuditAction(action), auditdomain.ResourceTenant, tenant, auditdomain.OutcomeSuccess, uuid.New())
	if err != nil {
		return
	}
	ev.Metadata = meta
	if err := a.repo.Store(ctx, ev); err != nil {
		log.Printf("retention: audit event not stored: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeCode(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code, "code": code})
}

// prep: authenticated, a DIRECT member of the tenant, holding tenant.manage. The tenant comes from the session middleware, never from the body.
func (h *Handler) prep(w http.ResponseWriter, r *http.Request) (*tenancydomain.TenantContext, bool) {
	ctx := r.Context()
	if _, err := authn.FromContext(ctx); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc == nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil || tc.Source != tenancydomain.AccessSourceDirect {
		writeCode(w, http.StatusForbidden, "not_permitted")
		return nil, false
	}
	can, err := tenancyadapters.ActorHasPermission(ctx, platformdb.QuerierFromContext(ctx, h.pool), tc.TenantID, tc.ActorID, PermissionManage)
	if err != nil {
		http.Error(w, "failed to check permission", http.StatusInternalServerError)
		return nil, false
	}
	if !can {
		writeCode(w, http.StatusForbidden, "not_permitted")
		return nil, false
	}
	return tc, true
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrForbidden):
		writeCode(w, http.StatusForbidden, "not_permitted")
	case errors.Is(err, application.ErrInvalid):
		writeCode(w, http.StatusUnprocessableEntity, "invalid")
	case errors.Is(err, application.ErrExecuteDisabled):
		writeCode(w, http.StatusConflict, "server_switch_off")
	case errors.Is(err, application.ErrNotEnforced):
		writeCode(w, http.StatusConflict, "tenant_switch_off")
	case errors.Is(err, application.ErrNotConfirmed):
		writeCode(w, http.StatusConflict, "not_confirmed")
	case errors.Is(err, application.ErrHoldExists):
		writeCode(w, http.StatusConflict, "hold_exists")
	case errors.Is(err, application.ErrHoldNotFound), errors.Is(err, application.ErrConversationHeld):
		writeCode(w, http.StatusNotFound, "not_found")
	default:
		log.Printf("retention: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	v, err := h.svc.Get(r.Context(), tc.TenantID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *Handler) Put(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	var patch application.PolicyPatch
	if err := decode(r, &patch); err != nil {
		writeCode(w, http.StatusBadRequest, "invalid_body")
		return
	}
	v, err := h.svc.Update(r.Context(), tc.TenantID, tc.ActorID, patch)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *Handler) Simulate(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	run, err := h.svc.Simulate(r.Context(), tc.TenantID, tc.ActorID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) Execute(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if err := decode(r, &body); err != nil {
		writeCode(w, http.StatusBadRequest, "invalid_body")
		return
	}
	run, err := h.svc.ExecuteCopilot(r.Context(), tc.TenantID, tc.ActorID, body.Confirm)
	if err != nil {
		// a refusal is recorded (the run row and the audit event) in the same session; commit it before answering
		if run.ID != uuid.Nil {
			_ = platformdb.ReleaseSession(r.Context(), w)
		}
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) Runs(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	runs, err := h.svc.Runs(r.Context(), tc.TenantID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) Holds(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	holds, err := h.svc.Holds(r.Context(), tc.TenantID, r.URL.Query().Get("active") == "1")
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"holds": holds})
}

func (h *Handler) CreateHold(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	var body struct {
		Scope          string     `json:"scope"`
		ConversationID *uuid.UUID `json:"conversation_id"`
		Reason         string     `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		writeCode(w, http.StatusBadRequest, "invalid_body")
		return
	}
	hold, err := h.svc.CreateHold(r.Context(), tc.TenantID, tc.ActorID, body.Scope, body.ConversationID, body.Reason)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, hold)
}

func (h *Handler) ReleaseHold(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.prep(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("hold_id"))
	if err != nil {
		writeCode(w, http.StatusBadRequest, "invalid_id")
		return
	}
	hold, err := h.svc.ReleaseHold(r.Context(), tc.TenantID, tc.ActorID, id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, hold)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
