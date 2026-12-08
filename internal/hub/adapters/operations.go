package adapters

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
)

// operationDTO is one place a person can work in the single Workspace: the pair (tenant, acting). Own membership and
// delegated service through a hub are both operations; a person who is a member of a tenant AND serves it through a hub
// gets TWO operations, never one merged context (ADR-0040: never the sum of both).
//
// Acting is exactly the value the client sends in X-Omnira-Acting-As on /api/v1/tenants/{tenant_id}/... requests
// ("member" or "hub:<id>"). The list only describes: every request is authorized again by AuthorizationMiddleware /
// serveDelegated and by RLS, so a stale or forged entry here grants nothing.
type operationDTO struct {
	Key        string     `json:"key"`
	TenantID   uuid.UUID  `json:"tenant_id"`
	TenantName string     `json:"tenant_name"`
	Acting     string     `json:"acting"`
	HubID      *uuid.UUID `json:"hub_id,omitempty"`
	HubName    *string    `json:"hub_name,omitempty"`
}

// ListMyOperations — GET /api/v1/me/operations. Mount behind UserSessionMiddleware (app.current_user_id set, RLS applies).
func (h *HTTPHandler) ListMyOperations(w http.ResponseWriter, r *http.Request) {
	principal, err := authn.FromContext(r.Context())
	if err != nil || principal.UserID == uuid.Nil {
		httpError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Own memberships: same rule as GET /api/v1/tenants (active membership, active tenant).
	// Delegated: the same live chain the serving path decides with (delegated_permissions: hub membership, active
	// contract, active grant, scope), and only where the person can read conversations there and serving is enabled.
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(), `
		SELECT t.id, COALESCE(NULLIF(t.trade_name, ''), t.legal_name), NULL::uuid, NULL::text
		FROM memberships m
		JOIN tenants t ON t.id = m.tenant_id AND t.status = 'active'
		WHERE m.user_id = $1 AND m.status = 'active'
		UNION
		SELECT t.id, COALESCE(NULLIF(t.trade_name, ''), t.legal_name), sh.id, sh.name
		FROM effective_access_grants g
		JOIN service_hubs sh ON sh.id = g.hub_id AND sh.status = 'active'
		JOIN tenants t ON t.id = g.tenant_id AND t.status = 'active'
		WHERE $2::boolean AND g.user_id = $1 AND g.status = 'active'
		  AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
		  AND COALESCE('conversation.read' = ANY (delegated_permissions(t.id, $1, g.hub_id)), false)
		ORDER BY 4 NULLS FIRST, 2, 1`, principal.UserID, tenancyadapters.DelegatedServingEnabled())
	if err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []operationDTO{}
	for rows.Next() {
		var (
			op      operationDTO
			hubID   *uuid.UUID
			hubName *string
		)
		if err := rows.Scan(&op.TenantID, &op.TenantName, &hubID, &hubName); err != nil {
			httpError(w, "internal server error", http.StatusInternalServerError)
			return
		}
		if hubID == nil {
			op.Acting = "member"
			op.Key = "m:" + op.TenantID.String()
		} else {
			op.Acting = "hub:" + hubID.String()
			op.Key = "h:" + hubID.String() + ":" + op.TenantID.String()
			op.HubID, op.HubName = hubID, hubName
		}
		out = append(out, op)
	}
	if err := rows.Err(); err != nil {
		httpError(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
