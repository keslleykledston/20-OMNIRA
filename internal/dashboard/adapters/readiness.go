package adapters

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Readiness is "Pronto para atender?" on the company administrator's Dashboard: whether the minimum setup to receive customers exists,
// computed from what is already stored (no table of its own, nothing to keep in sync). Read in the administrator's RLS session.
type Readiness struct {
	// ChannelActive: at least one line (channel connection) in status active. Whether a WhatsApp session is up right now is a live
	// provider state, shown on the Channels page, not here.
	ChannelActive bool `json:"channel_active"`
	// AgentWithQueue: someone with an active membership AND an active agent profile is an active member of a queue.
	AgentWithQueue bool `json:"agent_with_queue"`
	// SectorWithHours: an active sector has hours, its own calendar or the company's default calendar.
	SectorWithHours bool `json:"sector_with_hours"`
	DefaultQueue    bool `json:"default_queue"`
	// CRMConfigured: an external application (CRM/ERP, ADR-0048) that is not revoked. Optional item.
	CRMConfigured bool `json:"crm_configured"`
	// CRMTested: one of its live credentials (not revoked, not expired) was really used by the application.
	CRMTested bool `json:"crm_tested"`
	// FirstConversation: a customer conversation ever reached the company (staff conversations do not count).
	FirstConversation bool `json:"first_conversation"`
}

const readinessSQL = `
SELECT
  EXISTS (SELECT 1 FROM channel_connections c WHERE c.tenant_id = $1 AND c.status = 'active'),
  EXISTS (SELECT 1 FROM queue_members qm
            JOIN memberships m ON m.tenant_id = qm.tenant_id AND m.user_id = qm.user_id AND m.status = 'active'
            JOIN agent_profiles ap ON ap.tenant_id = m.tenant_id AND ap.membership_id = m.id AND ap.status = 'active'
           WHERE qm.tenant_id = $1 AND qm.active),
  EXISTS (SELECT 1 FROM sectors s JOIN tenants t ON t.id = s.tenant_id
           WHERE s.tenant_id = $1 AND s.active AND (s.calendar_id IS NOT NULL OR t.default_calendar_id IS NOT NULL)),
  EXISTS (SELECT 1 FROM queues q WHERE q.tenant_id = $1 AND q.is_default),
  EXISTS (SELECT 1 FROM external_app_installations i WHERE i.tenant_id = $1 AND i.status <> 'revoked'),
  EXISTS (SELECT 1 FROM external_app_installations i
            JOIN external_app_credentials k ON k.tenant_id = i.tenant_id AND k.installation_id = i.id
           WHERE i.tenant_id = $1 AND i.status <> 'revoked' AND k.revoked_at IS NULL AND k.expires_at > now() AND k.last_used_at IS NOT NULL),
  EXISTS (SELECT 1 FROM conversations cv WHERE cv.tenant_id = $1 AND cv.conversation_kind <> 'internal')`

// GetReadiness — GET /api/v1/tenants/{tenant_id}/dashboard/readiness, for whoever holds tenant.manage on an active membership (the
// company administrator). Agents and supervisors get 403 and the Dashboard shows them nothing.
func (h *Handler) GetReadiness(w http.ResponseWriter, r *http.Request) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	var ok bool
	if err := q.QueryRow(r.Context(), `
		SELECT EXISTS(
		  SELECT 1 FROM memberships m
		  JOIN role_permissions rp ON rp.role_id = m.role_id
		  WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.status='active' AND rp.permission_key='tenant.manage')`,
		tc.TenantID, tc.ActorID).Scan(&ok); err != nil {
		log.Printf("dashboard readiness: authorize: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var rd Readiness
	if err := q.QueryRow(r.Context(), readinessSQL, tc.TenantID).Scan(
		&rd.ChannelActive, &rd.AgentWithQueue, &rd.SectorWithHours, &rd.DefaultQueue, &rd.CRMConfigured, &rd.CRMTested, &rd.FirstConversation,
	); err != nil {
		log.Printf("dashboard readiness: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(rd)
}
