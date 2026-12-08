package adapters

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	"github.com/omnira/omnira/internal/password"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/tenancy/domain"
)

// IssueFirstAdminInvitation gives a company its first administrator when the e-mail has no account yet (control plane, ADR-0038;
// docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md): a tenant_admin invitation made exactly like the Team screen's (token, 72 h, temporary
// password, sign-in account prepared at the identity provider, e-mail, audit), written with q, the caller's system transaction, in the
// name of the platform operator, marked first_admin. It is the company's only one: any pending first-administrator invitation of this
// company (whatever its e-mail) and any pending invitation of the same e-mail are revoked (their links stop working), and accepting it
// re-checks that the company still has no administrator (AcceptInvitation). The e-mail may or may not have an account: the work is the same.
//
// Only a database error is returned: the company must not depend on Keycloak or on the e-mail provider. outcome says what happened to
// the delivery: sent | login_failed | delivery_failed | not_sent (no real sender: dev/lab). The invitation stays pending either way and
// the operator can send it again.
func (h *InvitationsHandler) IssueFirstAdminInvitation(ctx context.Context, q platformdb.Querier, tenantID, operatorID uuid.UUID, email string) (uuid.UUID, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if err := lockInvitationLogin(ctx, q, email); err != nil {
		return uuid.Nil, "", err
	}
	rows, err := q.Query(ctx, `UPDATE membership_invitations SET status='revoked', revoked_at=now(), updated_at=now()
		WHERE tenant_id=$1 AND (lower(email)=$2 OR first_admin) AND status='pending' RETURNING id`, tenantID, email)
	if err != nil {
		return uuid.Nil, "", err
	}
	var replaced []string
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return uuid.Nil, "", err
		}
		replaced = append(replaced, id.String())
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return uuid.Nil, "", err
	}
	raw, hash, err := generateInvitationToken()
	if err != nil {
		return uuid.Nil, "", err
	}
	tempPassword, err := password.Generate()
	if err != nil {
		return uuid.Nil, "", err
	}
	tempHash, err := password.Hash(tempPassword)
	if err != nil {
		return uuid.Nil, "", err
	}
	inv := Invitation{Email: email, RoleKey: "tenant_admin", Status: "pending", QueueIDs: []uuid.UUID{}, QueueCapacity: 1,
		ExpiresAt: time.Now().UTC().Add(invitationTTL)}
	if err := q.QueryRow(ctx, `
		INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, temporary_password_hash, created_by, expires_at, first_admin)
		SELECT $1, $2, r.id, $3, $4, $5, $6, true FROM roles r WHERE r.key = 'tenant_admin' AND r.tenant_id IS NULL
		RETURNING id, created_at`, tenantID, email, hash, tempHash, operatorID, inv.ExpiresAt).Scan(&inv.ID, &inv.CreatedAt); err != nil {
		return uuid.Nil, "", err
	}
	tc := &domain.TenantContext{TenantID: tenantID, ActorID: operatorID}
	includePassword, login, loginErr := h.prepareLogin(ctx, tc, inv, tempPassword, replaced)
	extra := planAudit(inv, login)
	extra["via"] = "first-admin"
	h.recordInvitation(ctx, tc, auditdomain.ActionInvitationCreated, inv.ID, email, inv.RoleKey, extra)
	switch {
	case loginErr != nil:
		return inv.ID, "login_failed", nil
	case isNoopSender(h.sender):
		return inv.ID, "not_sent", nil
	}
	if err := h.deliver(ctx, q, tc, &inv, raw, tempPassword, includePassword); err != nil {
		log.Printf("tenancy: first-administrator invitation %s not delivered", inv.ID)
		return inv.ID, "delivery_failed", nil
	}
	return inv.ID, "sent", nil
}
