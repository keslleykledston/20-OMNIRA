package adapters

import (
	"encoding/json"
	"net/http"
	"strings"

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
	// Limited (include=limited): an instance this person reaches through the hub WITHOUT the full context (no conversation.read delegated there,
	// or delegated serving off): the Workspace cannot open it, only the Hub's own text view of that instance (W5/W6). Acting is still
	// "hub:<id>" (the pair it describes); a tenant route sent with it is refused like any other request without the keys.
	Limited bool `json:"limited,omitempty"`
	// Waiting (include=waiting): conversations of a delegated or limited operation waiting for an answer (open, customer messages nobody
	// answered), counted from the hub's projection under the caller's own session, inside the contract's queue scope. Absent for a member
	// operation: its list has filters of the instance's own (sector scope, internal contacts) that only the instance's list applies.
	Waiting *int `json:"waiting,omitempty"`
}

// ListMyOperations — GET /api/v1/me/operations[?include=waiting,limited]. Mount behind UserSessionMiddleware (app.current_user_id set, RLS applies).
func (h *HTTPHandler) ListMyOperations(w http.ResponseWriter, r *http.Request) {
	principal, err := authn.FromContext(r.Context())
	if err != nil || principal.UserID == uuid.Nil {
		httpError(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	include := map[string]bool{}
	if raw := strings.TrimSpace(r.URL.Query().Get("include")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "waiting" && part != "limited" {
				httpError(w, "invalid include", http.StatusBadRequest)
				return
			}
			include[part] = true
		}
	}
	if include["waiting"] {
		h.noJIT(r.Context())
	}
	// Own memberships: same rule as GET /api/v1/tenants (active membership, active tenant).
	// Delegated: the same live chain the serving path decides with (delegated_permissions: hub membership, active contract, active grant,
	// scope), and only where the person can read conversations there and serving is enabled.
	// Limited (opt-in): every other live (hub, instance) pair of the person (hub_reach(): the chain the Hub's own reads use), unless the person
	// is a member of that instance (their member workspace already opens it).
	// Waiting (opt-in): the hub's projection for that pair under the caller's RLS, narrowed again to the contract's queue scope by the conversation's
	// REAL queue, so a person who is also a member never has the member's view counted as the delegated operation's.
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(), `
		WITH ops AS (
			SELECT t.id AS tenant_id, COALESCE(NULLIF(t.trade_name, ''), t.legal_name) AS name, NULL::uuid AS hub_id, NULL::text AS hub_name, false AS limited
			FROM memberships m
			JOIN tenants t ON t.id = m.tenant_id AND t.status = 'active'
			WHERE m.user_id = $1 AND m.status = 'active'
			UNION
			SELECT t.id, COALESCE(NULLIF(t.trade_name, ''), t.legal_name), sh.id, sh.name, false
			FROM effective_access_grants g
			JOIN service_hubs sh ON sh.id = g.hub_id AND sh.status = 'active'
			JOIN tenants t ON t.id = g.tenant_id AND t.status = 'active'
			WHERE $2::boolean AND g.user_id = $1 AND g.status = 'active'
			  AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
			  AND COALESCE('conversation.read' = ANY (delegated_permissions(t.id, $1, g.hub_id)), false)
			UNION
			SELECT t.id, COALESCE(NULLIF(t.trade_name, ''), t.legal_name), sh.id, sh.name, true
			FROM hub_reach() r
			JOIN service_hubs sh ON sh.id = r.hub_id
			JOIN tenants t ON t.id = r.tenant_id
			WHERE $3::boolean
			  AND NOT ($2::boolean AND COALESCE('conversation.read' = ANY (delegated_permissions(t.id, $1, r.hub_id)), false))
			  AND NOT EXISTS (SELECT 1 FROM memberships m WHERE m.tenant_id = t.id AND m.user_id = $1 AND m.status = 'active')
		)
		SELECT o.tenant_id, o.name, o.hub_id, o.hub_name, o.limited,
		       CASE WHEN $4::boolean AND o.hub_id IS NOT NULL THEN (
		         SELECT count(*)::int FROM `+liveInbox+` i
		         JOIN hub_reach() r ON r.hub_id = i.hub_id AND r.tenant_id = i.tenant_id
		         WHERE i.hub_id = o.hub_id AND i.tenant_id = o.tenant_id
		           AND COALESCE(i.status, 'open') <> 'closed' AND COALESCE(i.unread_count, 0) > 0
		           AND (r.unrestricted OR i.queue_id::text = ANY (r.queue_texts)))
		       END
		FROM ops o
		ORDER BY 4 NULLS FIRST, 2, 1`, principal.UserID, tenancyadapters.DelegatedServingEnabled(), include["limited"], include["waiting"])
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
		if err := rows.Scan(&op.TenantID, &op.TenantName, &hubID, &hubName, &op.Limited, &op.Waiting); err != nil {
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
