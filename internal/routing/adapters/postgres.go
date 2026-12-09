package adapters

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// PostgresAssignmentRepository is the manual claim ("take it myself"). The automatic distribution is the central routing engine's
// (internal/routing/engine, ADR-0044), which embeds this type for the claim; the legacy round-robin that lived here was retired.
type PostgresAssignmentRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresAssignmentRepository(pool *pgxpool.Pool) *PostgresAssignmentRepository {
	return &PostgresAssignmentRepository{pool: pool}
}

// ClaimUnassigned uses one SQL statement. Concurrent callers cannot both
// update the NULL owner, and history is inserted only for the winning update.
// Manual claim: never presence-gated, regardless of routing_require_presence.
func (r *PostgresAssignmentRepository) ClaimUnassigned(ctx context.Context, conversationID, userID uuid.UUID, reason string) (bool, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || userID == uuid.Nil || tc.ActorID != userID {
		return false, errors.New("routing: tenant actor mismatch")
	}
	var claimed bool
	err = platformdb.QuerierFromContext(ctx, r.pool).QueryRow(ctx, `
		WITH eligible AS (
		  SELECT 1 FROM conversations c
		  JOIN memberships m ON m.tenant_id=c.tenant_id AND m.user_id=$3 AND m.status='active'
		  JOIN agent_profiles ap ON ap.tenant_id=m.tenant_id AND ap.membership_id=m.id AND ap.status='active'
		  WHERE c.tenant_id=$1 AND c.id=$2 -- taking a chat yourself ignores queue availability/capacity (those govern automatic routing)
		), claimed AS (
		  UPDATE conversations
		  SET assigned_to_user_id=$3, assigned_at=now(), updated_at=now()
		  WHERE tenant_id=$1 AND id=$2 AND assigned_to_user_id IS NULL AND control_kind IS NULL AND EXISTS(SELECT 1 FROM eligible)
		  RETURNING tenant_id, id
		), recorded AS (
		  INSERT INTO assignment_events(tenant_id,conversation_id,from_user_id,to_user_id,changed_by,reason)
		  SELECT tenant_id,id,NULL,$3,$3,$4 FROM claimed
		  RETURNING id
		)
		SELECT EXISTS(SELECT 1 FROM recorded)`, tc.TenantID, conversationID, userID, reason).Scan(&claimed)
	return claimed, err
}
