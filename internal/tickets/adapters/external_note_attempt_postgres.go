package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"

	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// ErrNoteAttemptInvalidTransition: a transition was asked from a state that does not allow it.
var ErrNoteAttemptInvalidTransition = errors.New("tickets: invalid external note attempt state transition")

// noteInFlightStale: an in_flight attempt this old is not running (the request has a 20 s timeout, the process died or lost the commit). It is read as
// outcome_unknown, never as failed and never sent again by the application.
const noteInFlightStale = "2 minutes"

// noteDuplicateWindow: the same text, to the same ticket, confirmed (or still going) this recently under ANOTHER key is read as the same note sent twice, not as a
// new one. After it, sending the same text again is a new note.
const noteDuplicateWindow = "30 seconds"

// NoteAttemptStore implements ports.NoteAttemptStore on ticket_external_note_attempts, inside the caller's tenant session (SET LOCAL + RLS).
type NoteAttemptStore struct{ pool *pgxpool.Pool }

func NewNoteAttemptStore(pool *pgxpool.Pool) *NoteAttemptStore { return &NoteAttemptStore{pool: pool} }

const noteAttemptColumns = `id, tenant_id, local_ticket_id, conversation_id, actor_user_id, idempotency_key, request_hash, content_chars, is_private,
	provider, external_ticket_id, state, failure_code, external_followup_id,
	message_count, attachment_count, manual_resolution, resolved_by_user_id, resolved_at, created_at, updated_at`

func scanNoteAttempt(row pgx.Row) (*domain.ExternalNoteAttempt, error) {
	a := &domain.ExternalNoteAttempt{}
	if err := row.Scan(&a.ID, &a.TenantID, &a.LocalTicketID, &a.ConversationID, &a.ActorUserID, &a.IdempotencyKey, &a.RequestHash, &a.ContentChars, &a.Private,
		&a.Provider, &a.ExternalTicketID, &a.State, &a.FailureCode, &a.FollowupID, &a.MessageCount, &a.AttachmentCount, &a.ManualResolution, &a.ResolvedByUserID, &a.ResolvedAt,
		&a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	return a, nil
}

func (s *NoteAttemptStore) Acquire(ctx context.Context, cmd ports.AcquireNoteAttemptCommand) (*domain.ExternalNoteAttempt, ports.AcquireOutcome, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, "", err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	// The same text to the same ticket is serialized until the holder's transaction ends (the provider call is inside it): a second click, tab or agent waits,
	// then finds the first one's result (same key: its replay; another key: a recent duplicate) instead of racing it to the CRM.
	if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, tenantID.String()+"|"+cmd.LocalTicketID.String()+"|"+cmd.RequestHash); err != nil {
		return nil, "", fmt.Errorf("tickets: lock note attempt: %w", err)
	}
	// a dead in_flight (older than the request can live) is uncertain, so it does not hold the slot of the same text for ever
	if _, err := q.Exec(ctx, `
		UPDATE ticket_external_note_attempts SET state = 'outcome_unknown', failure_code = 'STALE_IN_FLIGHT', updated_at = now()
		WHERE tenant_id = $1 AND local_ticket_id = $2 AND request_hash = $3 AND state = 'in_flight'
		  AND updated_at < now() - interval '`+noteInFlightStale+`'`, tenantID, cmd.LocalTicketID, cmd.RequestHash); err != nil {
		return nil, "", fmt.Errorf("tickets: expire stale note attempts: %w", err)
	}
	existing, err := scanNoteAttempt(q.QueryRow(ctx, `SELECT `+noteAttemptColumns+` FROM ticket_external_note_attempts WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, cmd.IdempotencyKey))
	if err == nil {
		if existing.RequestHash != cmd.RequestHash {
			return nil, ports.AcquireIdempotencyMismatch, nil
		}
		return existing, ports.AcquireExistingSameIntent, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", fmt.Errorf("tickets: load existing external note attempt: %w", err)
	}
	// the same text, confirmed a moment ago under another key: a second click of another tab, not a new note
	recent, err := scanNoteAttempt(q.QueryRow(ctx, `SELECT `+noteAttemptColumns+` FROM ticket_external_note_attempts
		WHERE tenant_id = $1 AND local_ticket_id = $2 AND request_hash = $3 AND state IN ('in_flight', 'confirmed_success')
		  AND updated_at > now() - interval '`+noteDuplicateWindow+`'
		ORDER BY created_at DESC LIMIT 1`, tenantID, cmd.LocalTicketID, cmd.RequestHash))
	if err == nil {
		return recent, ports.AcquireBlockedByUnresolvedOperation, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", fmt.Errorf("tickets: look for a recent duplicate note: %w", err)
	}
	a, err := scanNoteAttempt(q.QueryRow(ctx, `
		INSERT INTO ticket_external_note_attempts
		  (id, tenant_id, local_ticket_id, conversation_id, actor_user_id, idempotency_key, request_hash, content_chars, is_private, provider, external_ticket_id, state,
		   message_count, attachment_count)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'in_flight', $12, $13)
		RETURNING `+noteAttemptColumns,
		uuid.New(), tenantID, cmd.LocalTicketID, cmd.ConversationID, cmd.ActorUserID, cmd.IdempotencyKey, cmd.RequestHash, cmd.ContentChars, cmd.Private,
		cmd.Provider, cmd.ExternalTicketID, cmd.MessageCount, cmd.AttachmentCount))
	if err != nil {
		return nil, "", fmt.Errorf("tickets: acquire external note attempt: %w", err)
	}
	return a, ports.AcquireAcquired, nil
}

func (s *NoteAttemptStore) transition(ctx context.Context, attemptID uuid.UUID, to domain.AttemptState, code, followup *string) (*domain.ExternalNoteAttempt, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	a, err := scanNoteAttempt(q.QueryRow(ctx, `
		UPDATE ticket_external_note_attempts
		SET state = $3, failure_code = $4, external_followup_id = $5, updated_at = now()
		WHERE tenant_id = $1 AND id = $2 AND state = 'in_flight'
		RETURNING `+noteAttemptColumns, tenantID, attemptID, string(to), code, followup))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoteAttemptInvalidTransition
	}
	if err != nil {
		return nil, fmt.Errorf("tickets: mark note attempt %s: %w", to, err)
	}
	return a, nil
}

func (s *NoteAttemptStore) MarkConfirmedSuccess(ctx context.Context, attemptID uuid.UUID, followupID string) (*domain.ExternalNoteAttempt, error) {
	return s.transition(ctx, attemptID, domain.AttemptConfirmedSuccess, nil, &followupID)
}

func (s *NoteAttemptStore) MarkConfirmedFailure(ctx context.Context, attemptID uuid.UUID, failureCode string) (*domain.ExternalNoteAttempt, error) {
	return s.transition(ctx, attemptID, domain.AttemptConfirmedFailure, &failureCode, nil)
}

func (s *NoteAttemptStore) MarkOutcomeUnknown(ctx context.Context, attemptID uuid.UUID, failureCode string) (*domain.ExternalNoteAttempt, error) {
	return s.transition(ctx, attemptID, domain.AttemptOutcomeUnknown, &failureCode, nil)
}

func (s *NoteAttemptStore) Find(ctx context.Context, attemptID uuid.UUID) (*domain.ExternalNoteAttempt, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	a, err := scanNoteAttempt(platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx,
		`SELECT `+noteAttemptColumns+` FROM ticket_external_note_attempts WHERE tenant_id = $1 AND id = $2`, tenantID, attemptID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("tickets: find external note attempt: %w", err)
	}
	return a, nil
}

var _ ports.NoteAttemptStore = (*NoteAttemptStore)(nil)
