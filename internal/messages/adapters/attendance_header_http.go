package adapters

import (
	"encoding/json"
	"errors"
	"net/http"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// AttendanceHeaderHandler serves the settings of the attendance header (E1.3, docs/product/PILOT-K3G-E1-CABECALHO-DE-ATENDIMENTO.md): the
// company's switch and line, and the name each person attends under. Nothing here sends a message. Mount it behind authn + the tenant-session
// middleware: the company and the person come only from the TenantContext, and RLS (migration 000246) is the second barrier.
type AttendanceHeaderHandler struct {
	pool  *pgxpool.Pool
	audit auditports.AuditEventRepository
}

func NewAttendanceHeaderHandler(p *pgxpool.Pool, a auditports.AuditEventRepository) *AttendanceHeaderHandler {
	return &AttendanceHeaderHandler{pool: p, audit: a}
}

// permAttendanceHeaderManage changes the company's switch and line (not delegable to a Hub).
const permAttendanceHeaderManage = "tenant.manage"

type attendanceHeaderView struct {
	Enabled bool   `json:"enabled"`
	Header  string `json:"header"`
	// MyName is the caller's attendance name in this company ("" = not set); MyDefaultName is what is used while it is empty (the full
	// name of the registration, cleaned as it would be sent).
	MyName        string `json:"my_name"`
	MyDefaultName string `json:"my_default_name"`
	CanManage     bool   `json:"can_manage"`
}

func (h *AttendanceHeaderHandler) direct(w http.ResponseWriter, r *http.Request) (*tenancydomain.TenantContext, platformdb.Querier, bool) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return nil, nil, false
	}
	if tc.Source != tenancydomain.AccessSourceDirect { // a Hub agent has no attendance name in the company it serves
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, nil, false
	}
	return tc, platformdb.QuerierFromContext(r.Context(), h.pool), true
}

func (h *AttendanceHeaderHandler) view(w http.ResponseWriter, r *http.Request, tc *tenancydomain.TenantContext, q platformdb.Querier) {
	var v attendanceHeaderView
	var full string
	err := q.QueryRow(r.Context(), `
		SELECT COALESCE(hs.enabled, false), COALESCE(hs.header, ''), COALESCE(an.name, ''), COALESCE(u.display_name, '')
		FROM (SELECT $1::uuid AS tenant_id, $2::uuid AS user_id) k
		LEFT JOIN attendance_header_settings hs ON hs.tenant_id = k.tenant_id
		LEFT JOIN attendance_names an ON an.tenant_id = k.tenant_id AND an.user_id = k.user_id
		LEFT JOIN users u ON u.id = k.user_id`, tc.TenantID, tc.ActorID).Scan(&v.Enabled, &v.Header, &v.MyName, &full)
	if err == nil {
		v.CanManage, err = tenancyadapters.ActorHasPermission(r.Context(), q, tc.TenantID, tc.ActorID, permAttendanceHeaderManage)
	}
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	v.MyDefaultName = channeldomain.CleanAttendanceName(full)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// Get serves GET /tenants/{t}/attendance-header: what the company sends and the caller's own name.
func (h *AttendanceHeaderHandler) Get(w http.ResponseWriter, r *http.Request) {
	if tc, q, ok := h.direct(w, r); ok {
		h.view(w, r, tc, q)
	}
}

func decodeSmall(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid body", http.StatusBadRequest)
		}
		return false
	}
	return true
}

func (h *AttendanceHeaderHandler) record(r *http.Request, tc *tenancydomain.TenantContext, action auditdomain.AuditAction, resource auditdomain.ResourceType, id uuid.UUID, meta map[string]any) error {
	if h.audit == nil {
		return nil
	}
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, resource, id, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return err
	}
	for k, v := range meta {
		ev.SetMetadata(k, v)
	}
	return h.audit.Store(r.Context(), ev)
}

// Put serves PUT /tenants/{t}/attendance-header {enabled, header}: the company's switch and line, for who holds tenant.manage. The line is
// cleaned before it is stored (one line, no * _ ~ or backtick) and refused when longer than 60 characters.
func (h *AttendanceHeaderHandler) Put(w http.ResponseWriter, r *http.Request) {
	tc, q, ok := h.direct(w, r)
	if !ok {
		return
	}
	allowed, err := tenancyadapters.ActorHasPermission(r.Context(), q, tc.TenantID, tc.ActorID, permAttendanceHeaderManage)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var req struct {
		Enabled *bool   `json:"enabled"`
		Header  *string `json:"header"`
	}
	if !decodeSmall(w, r, &req) {
		return
	}
	if req.Enabled == nil || req.Header == nil {
		http.Error(w, "enabled and header are required", http.StatusUnprocessableEntity)
		return
	}
	header := channeldomain.CleanAttendanceLine(*req.Header)
	if utf8.RuneCountInString(header) > channeldomain.MaxAttendanceHeaderLength {
		http.Error(w, "header is too long (max 60 characters)", http.StatusUnprocessableEntity)
		return
	}
	if _, err := q.Exec(r.Context(), `
		INSERT INTO attendance_header_settings (tenant_id, enabled, header, updated_by) VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id) DO UPDATE SET enabled = EXCLUDED.enabled, header = EXCLUDED.header, updated_by = EXCLUDED.updated_by, updated_at = now()`,
		tc.TenantID, *req.Enabled, header, tc.ActorID); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	// the change and its audit are one unit (the request's transaction): a failed audit fails the write
	if err := h.record(r, tc, auditdomain.ActionAttendanceHeaderUpdated, auditdomain.ResourceTenant, tc.TenantID,
		map[string]any{"enabled": *req.Enabled, "has_header": header != ""}); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	h.view(w, r, tc, q)
}

// PutMyName serves PUT /tenants/{t}/attendance-header/my-name {name}: the caller's own attendance name in this company. An empty name
// removes it (the full name of the registration is used again).
func (h *AttendanceHeaderHandler) PutMyName(w http.ResponseWriter, r *http.Request) {
	tc, q, ok := h.direct(w, r)
	if !ok {
		return
	}
	var req struct {
		Name *string `json:"name"`
	}
	if !decodeSmall(w, r, &req) {
		return
	}
	if req.Name == nil {
		http.Error(w, "name is required", http.StatusUnprocessableEntity)
		return
	}
	name := channeldomain.CleanAttendanceLine(*req.Name)
	if utf8.RuneCountInString(name) > channeldomain.MaxAttendanceNameLength {
		http.Error(w, "name is too long (max 40 characters)", http.StatusUnprocessableEntity)
		return
	}
	var err error
	if name == "" {
		_, err = q.Exec(r.Context(), `DELETE FROM attendance_names WHERE tenant_id = $1 AND user_id = $2`, tc.TenantID, tc.ActorID)
	} else {
		_, err = q.Exec(r.Context(), `
			INSERT INTO attendance_names (tenant_id, user_id, name, updated_by) VALUES ($1,$2,$3,$2)
			ON CONFLICT (tenant_id, user_id) DO UPDATE SET name = EXCLUDED.name, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			tc.TenantID, tc.ActorID, name)
	}
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if err := h.record(r, tc, auditdomain.ActionAttendanceNameUpdated, auditdomain.ResourceAgentProfile, tc.ActorID, map[string]any{"set": name != ""}); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	h.view(w, r, tc, q)
}
