package adapters

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/entitlements"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

var _ ports.ERPCentralStore = (*ERPCentralStore)(nil)

// ERPCentralStore is the persistence of the ERP central of a group (group-operations F6): the switch, the proof that a demand belongs to the conversation, the link of an
// EXISTING ERP ticket to a demand's local ticket and the write intents of "preview, then confirm". Every query runs in the caller's own session (RLS).
type ERPCentralStore struct {
	pool  *pgxpool.Pool
	local *LocalTicketStore
}

func NewERPCentralStore(pool *pgxpool.Pool) *ERPCentralStore {
	return &ERPCentralStore{pool: pool, local: NewLocalTicketStore(pool)}
}

func (s *ERPCentralStore) q(ctx context.Context) platformdb.Querier {
	return platformdb.QuerierFromContext(ctx, s.pool)
}

func (s *ERPCentralStore) Enabled(ctx context.Context, tenant uuid.UUID) (bool, error) {
	var on bool
	err := s.q(ctx).QueryRow(ctx, `SELECT group_ops_flag($1, 'group_erp_central')`, tenant).Scan(&on)
	return on, err
}

func (s *ERPCentralStore) HubStatusAllowed(ctx context.Context, tenant uuid.UUID) (bool, error) {
	return entitlements.EnabledOn(ctx, s.q(ctx), tenant, entitlements.HubTicketStatus)
}

func (s *ERPCentralStore) CaseInConversation(ctx context.Context, tenant, conversation, caseID uuid.UUID) (bool, error) {
	var ok bool
	err := s.q(ctx).QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM service_cases c WHERE c.tenant_id = $1 AND c.id = $3 AND service_case_in_conversation($1, $3, $2))`,
		tenant, conversation, caseID).Scan(&ok)
	return ok, err
}

func (s *ERPCentralStore) CaseEvidenceMessageIDs(ctx context.Context, tenant, caseID uuid.UUID, limit int) ([]uuid.UUID, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT l.message_id FROM service_case_message_links l JOIN messages m ON m.tenant_id = l.tenant_id AND m.id = l.message_id
		WHERE l.tenant_id = $1 AND l.service_case_id = $2 AND NOT m.private ORDER BY m.created_at, l.message_id LIMIT $3`, tenant, caseID, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *ERPCentralStore) TicketOfCase(ctx context.Context, tenant, caseID uuid.UUID) (*domain.Ticket, error) {
	return scanLocalTicket(s.q(ctx).QueryRow(ctx, `SELECT `+caseTicketColumns+` FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, tenant, caseID))
}

func (s *ERPCentralStore) LinkedExternalIDs(ctx context.Context, provider string, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	tenant, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.q(ctx).Query(ctx, `SELECT external_ticket_id FROM tickets WHERE tenant_id = $1 AND provider = $2 AND external_ticket_id = ANY($3)`, tenant, provider, ids)
	if err != nil {
		return nil, fmt.Errorf("tickets: linked external ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// LinkExisting: the demand's own local ticket (EnsureCaseTicket proves the demand belongs to the conversation under the caller's RLS) and the projection of the ERP ticket on it.
// Same ERP id again = replay. Another ERP id on the demand = ErrCaseHasOtherTicket. An ERP id already tied elsewhere = ErrTicketLinkedElsewhere (the database's unique index).
func (s *ERPCentralStore) LinkExisting(ctx context.Context, conversation, caseID uuid.UUID, subject, provider, externalID, status, statusLabel string) (bool, *domain.Ticket, error) {
	t, err := s.local.EnsureCaseTicket(ctx, conversation, caseID, subject)
	if err != nil {
		return false, nil, err
	}
	if t.ExternalTicketID != nil && strings.TrimSpace(*t.ExternalTicketID) != "" {
		if *t.ExternalTicketID == externalID && t.Provider != nil && *t.Provider == provider {
			return true, t, nil
		}
		return false, nil, ports.ErrCaseHasOtherTicket
	}
	if err := s.local.EnrichExternalProjection(ctx, t.ID, provider, externalID, status, statusLabel, time.Now().UTC()); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return false, nil, ports.ErrTicketLinkedElsewhere
		}
		if errors.Is(err, ErrLocalTicketExternalIdentityMismatch) {
			return false, nil, ports.ErrCaseHasOtherTicket
		}
		return false, nil, err
	}
	linked, err := s.TicketOfCase(ctx, t.TenantID, caseID)
	if err != nil || linked == nil {
		return false, nil, fmt.Errorf("tickets: the linked ticket is not visible: %v", err)
	}
	return false, linked, nil
}

func (s *ERPCentralStore) DescribeMessages(ctx context.Context, tenant, conversation uuid.UUID, ids []uuid.UUID, caseID *uuid.UUID) ([]ports.MessageBrief, bool, error) {
	if len(ids) == 0 {
		return nil, true, nil
	}
	rows, err := s.q(ctx).Query(ctx, `
		SELECT m.id, m.direction, m.message_type, m.created_at, char_length(COALESCE(m.body, '')),
		       ($4::uuid IS NOT NULL AND EXISTS (SELECT 1 FROM service_case_message_links l WHERE l.tenant_id = m.tenant_id AND l.service_case_id = $4 AND l.message_id = m.id))
		FROM messages m WHERE m.tenant_id = $1 AND m.conversation_id = $2 AND m.id = ANY($3) AND NOT m.private`, tenant, conversation, ids, caseID)
	if err != nil {
		return nil, false, fmt.Errorf("tickets: describe selected messages: %w", err)
	}
	defer rows.Close()
	byID := map[uuid.UUID]ports.MessageBrief{}
	for rows.Next() {
		var b ports.MessageBrief
		if err := rows.Scan(&b.ID, &b.Direction, &b.Kind, &b.CreatedAt, &b.TextChars, &b.IsEvidence); err != nil {
			return nil, false, err
		}
		byID[b.ID] = b
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	out := make([]ports.MessageBrief, 0, len(ids))
	for _, id := range ids {
		b, ok := byID[id]
		if !ok {
			return nil, false, nil
		}
		out = append(out, b)
	}
	return out, true, nil
}

func (s *ERPCentralStore) UnresolvedFollowup(ctx context.Context, tenant, localTicket uuid.UUID, requestHash string) (uuid.UUID, string, bool, error) {
	var (
		id  uuid.UUID
		key string
	)
	err := s.q(ctx).QueryRow(ctx, `SELECT id, idempotency_key FROM ticket_external_note_attempts
		WHERE tenant_id = $1 AND local_ticket_id = $2 AND request_hash = $3 AND state = 'outcome_unknown' AND external_followup_id IS NULL AND manual_resolution IS NULL
		ORDER BY created_at DESC LIMIT 1`, tenant, localTicket, requestHash).Scan(&id, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", false, nil
	}
	if err != nil {
		return uuid.Nil, "", false, fmt.Errorf("tickets: look for an unresolved follow-up: %w", err)
	}
	return id, key, true, nil
}

func (s *ERPCentralStore) DisplayName(ctx context.Context, user uuid.UUID) (string, error) {
	tenant, err := attemptTenantOf(ctx)
	if err != nil {
		return "", err
	}
	var name string
	err = s.q(ctx).QueryRow(ctx, `SELECT COALESCE(NULLIF(btrim(u.display_name), ''), tenant_peer_name($1, u.id), '') FROM users u WHERE u.id = $2`, tenant, user).Scan(&name)
	if err != nil {
		return "", nil // the name is a courtesy of the preview: its absence never blocks a write
	}
	if strings.Contains(name, "@") {
		return "", nil
	}
	return name, nil
}

func (s *ERPCentralStore) CreateIntent(ctx context.Context, in ports.NewWriteIntent) (uuid.UUID, error) {
	tenant, err := attemptTenantOf(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	q := s.q(ctx)
	// housekeeping of the person's own old intents (RLS: nobody else's): an intent that expired a day ago has nothing left to say
	_, _ = q.Exec(ctx, `DELETE FROM erp_write_intents WHERE tenant_id = $1 AND user_id = $2 AND expires_at < now() - interval '1 day'`, tenant, in.ActorUserID)
	id := uuid.New()
	if _, err := q.Exec(ctx, `
		INSERT INTO erp_write_intents (id, tenant_id, conversation_id, user_id, action, service_case_id, external_ticket_id, payload_hash, token_hash, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		id, tenant, in.ConversationID, in.ActorUserID, in.Action, in.ServiceCaseID, in.ExternalTicketID, in.PayloadHash, in.TokenHash, in.ExpiresAt); err != nil {
		return uuid.Nil, fmt.Errorf("tickets: record the write intent: %w", err)
	}
	return id, nil
}

func (s *ERPCentralStore) EquivalentWrite(ctx context.Context, tenant, conversation uuid.UUID, externalTicketID, payloadHash, tokenHash, key string, now time.Time) (ports.EquivalentWriteState, uuid.UUID, error) {
	var (
		state string
		id    *uuid.UUID
	)
	err := s.q(ctx).QueryRow(ctx, `SELECT state, attempt_id FROM erp_write_equivalent_guard($1,$2,$3,$4,$5,$6,$7)`, tenant, conversation, externalTicketID, payloadHash, tokenHash, key, now).Scan(&state, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ports.EquivalentNone, uuid.Nil, nil
	}
	if err != nil {
		return ports.EquivalentNone, uuid.Nil, fmt.Errorf("tickets: look for an equivalent write: %w", err)
	}
	out := uuid.Nil
	if id != nil {
		out = *id
	}
	return ports.EquivalentWriteState(state), out, nil
}

func (s *ERPCentralStore) ConsumeIntent(ctx context.Context, tenant, conversation, actor uuid.UUID, tokenHash, payloadHash, externalTicketID string, caseID *uuid.UUID, key string, now time.Time) (ports.IntentOutcome, error) {
	q := s.q(ctx)
	// one winner: the row is consumed only while it is the person's, of this conversation, unexpired, unconsumed, and says EXACTLY this payload, ticket and demand
	tag, err := q.Exec(ctx, `
		UPDATE erp_write_intents SET consumed_at = $9, idempotency_key = $8
		WHERE tenant_id = $1 AND conversation_id = $2 AND user_id = $3 AND token_hash = $4 AND payload_hash = $5 AND external_ticket_id = $6
		  AND service_case_id IS NOT DISTINCT FROM $7 AND consumed_at IS NULL AND expires_at > $9`,
		tenant, conversation, actor, tokenHash, payloadHash, externalTicketID, caseID, key, now)
	if err != nil {
		return "", fmt.Errorf("tickets: consume the write intent: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return ports.IntentConsumed, nil
	}
	var (
		payload, ext, usedKey *string
		caseOf                *uuid.UUID
		expires               time.Time
		consumed              *time.Time
	)
	err = q.QueryRow(ctx, `SELECT payload_hash, external_ticket_id, service_case_id, expires_at, consumed_at, idempotency_key FROM erp_write_intents
		WHERE tenant_id = $1 AND conversation_id = $2 AND user_id = $3 AND token_hash = $4`, tenant, conversation, actor, tokenHash).Scan(&payload, &ext, &caseOf, &expires, &consumed, &usedKey)
	if err != nil {
		return ports.IntentUnknown, nil
	}
	same := payload != nil && *payload == payloadHash && ext != nil && *ext == externalTicketID && ((caseOf == nil && caseID == nil) || (caseOf != nil && caseID != nil && *caseOf == *caseID))
	switch {
	case consumed != nil && same && usedKey != nil && *usedKey == key:
		return ports.IntentReplay, nil
	case consumed != nil:
		return ports.IntentUsed, nil
	case !same:
		return ports.IntentMismatched, nil
	case !expires.After(now):
		return ports.IntentExpired, nil
	}
	return ports.IntentUnknown, nil
}

func (s *ERPCentralStore) ReleaseIntent(ctx context.Context, tenant, actor uuid.UUID, tokenHash, key string) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE erp_write_intents SET consumed_at = NULL, idempotency_key = NULL
		WHERE tenant_id = $1 AND user_id = $2 AND token_hash = $3 AND idempotency_key = $4 AND consumed_at IS NOT NULL`, tenant, actor, tokenHash, key)
	return err
}
