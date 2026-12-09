package adapters

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

// ErrFollowupResolutionNotApplicable: the follow-up is not in a state where a person's decision means anything (it has an id, was refused, or was decided already).
var ErrFollowupResolutionNotApplicable = errors.New("tickets: the follow-up outcome is not waiting for a decision")

// FollowupFileStore implements ports.FollowupFileStore on ticket_external_followup_files, inside the caller's tenant session (SET LOCAL + RLS).
type FollowupFileStore struct{ pool *pgxpool.Pool }

func NewFollowupFileStore(pool *pgxpool.Pool) *FollowupFileStore {
	return &FollowupFileStore{pool: pool}
}

const followupFileColumns = `id, tenant_id, attempt_id, conversation_id, position, source_message_id, source_media_id, file_name, mime, size_bytes, sha256, state,
	failure_code, external_attachment_id, send_count, manual_resolution, resolved_by_user_id, resolved_at, created_at, updated_at`

func scanFollowupFile(row pgx.Row) (*domain.FollowupFile, error) {
	f := &domain.FollowupFile{}
	if err := row.Scan(&f.ID, &f.TenantID, &f.AttemptID, &f.ConversationID, &f.Position, &f.SourceMessageID, &f.SourceMediaID, &f.Name, &f.MIME, &f.SizeBytes, &f.SHA256,
		&f.State, &f.FailureCode, &f.ExternalAttachmentID, &f.SendCount, &f.ManualResolution, &f.ResolvedByUserID, &f.ResolvedAt, &f.CreatedAt, &f.UpdatedAt); err != nil {
		return nil, err
	}
	return f, nil
}

func (s *FollowupFileStore) Add(ctx context.Context, attemptID, conversationID uuid.UUID, files []ports.NewFollowupFile) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	for _, f := range files {
		if _, err := q.Exec(ctx, `
			INSERT INTO ticket_external_followup_files
			  (tenant_id, attempt_id, conversation_id, position, source_message_id, source_media_id, file_name, mime, size_bytes, sha256, state)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending')`,
			tenantID, attemptID, conversationID, f.Position, f.SourceMessageID, f.SourceMediaID, f.Name, f.MIME, f.SizeBytes, f.SHA256); err != nil {
			return fmt.Errorf("tickets: record follow-up file: %w", err)
		}
	}
	return nil
}

func (s *FollowupFileStore) List(ctx context.Context, attemptID uuid.UUID) ([]domain.FollowupFile, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx,
		`SELECT `+followupFileColumns+` FROM ticket_external_followup_files WHERE tenant_id = $1 AND attempt_id = $2 ORDER BY position`, tenantID, attemptID)
	if err != nil {
		return nil, fmt.Errorf("tickets: list follow-up files: %w", err)
	}
	defer rows.Close()
	var out []domain.FollowupFile
	for rows.Next() {
		f, err := scanFollowupFile(rows)
		if err != nil {
			return nil, fmt.Errorf("tickets: read follow-up file: %w", err)
		}
		out = append(out, *f)
	}
	return out, rows.Err()
}

func stateStrings(in []domain.FileState) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = string(s)
	}
	return out
}

func (s *FollowupFileStore) BeginSend(ctx context.Context, attemptID uuid.UUID, fileIDs []uuid.UUID, from []domain.FileState) ([]domain.FollowupFile, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx, `
		UPDATE ticket_external_followup_files
		SET state = 'pending', failure_code = NULL, send_count = send_count + 1, updated_at = now()
		WHERE tenant_id = $1 AND attempt_id = $2 AND id = ANY($3) AND state = ANY($4)
		RETURNING `+followupFileColumns, tenantID, attemptID, fileIDs, stateStrings(from))
	if err != nil {
		return nil, fmt.Errorf("tickets: begin follow-up file send: %w", err)
	}
	defer rows.Close()
	var out []domain.FollowupFile
	for rows.Next() {
		f, err := scanFollowupFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortFilesByPosition(out)
	return out, nil
}

func sortFilesByPosition(f []domain.FollowupFile) {
	for i := 1; i < len(f); i++ {
		for j := i; j > 0 && f[j].Position < f[j-1].Position; j-- {
			f[j], f[j-1] = f[j-1], f[j]
		}
	}
}

func (s *FollowupFileStore) Settle(ctx context.Context, fileID uuid.UUID, to domain.FileState, failureCode, externalAttachmentID string) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	var code, ext *string
	if failureCode != "" {
		code = &failureCode
	}
	if externalAttachmentID != "" {
		ext = &externalAttachmentID
	}
	tag, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `
		UPDATE ticket_external_followup_files SET state = $3, failure_code = $4, external_attachment_id = $5, updated_at = now()
		WHERE tenant_id = $1 AND id = $2 AND state = 'pending'`, tenantID, fileID, string(to), code, ext)
	if err != nil {
		return fmt.Errorf("tickets: settle follow-up file: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNoteAttemptInvalidTransition
	}
	return nil
}

func (s *FollowupFileStore) SettleAll(ctx context.Context, attemptID uuid.UUID, to domain.FileState, failureCode string) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	if _, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `
		UPDATE ticket_external_followup_files SET state = $3, failure_code = $4, updated_at = now()
		WHERE tenant_id = $1 AND attempt_id = $2 AND state = 'pending'`, tenantID, attemptID, string(to), failureCode); err != nil {
		return fmt.Errorf("tickets: settle follow-up files: %w", err)
	}
	return nil
}

func (s *FollowupFileStore) ResolveFiles(ctx context.Context, attemptID, actor uuid.UUID, fileIDs []uuid.UUID, decision domain.ManualResolution) (int, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return 0, err
	}
	to, code := domain.FileConfirmed, ""
	if decision == domain.ResolutionMissing {
		to, code = domain.FileRejected, "MANUAL_NOT_FOUND"
	}
	var failure *string
	if code != "" {
		failure = &code
	}
	tag, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `
		UPDATE ticket_external_followup_files
		SET state = $4, failure_code = $5, manual_resolution = $6, resolved_by_user_id = $7, resolved_at = now(), updated_at = now()
		WHERE tenant_id = $1 AND attempt_id = $2 AND id = ANY($3) AND state = 'uncertain'`,
		tenantID, attemptID, fileIDs, string(to), failure, string(decision), actor)
	if err != nil {
		return 0, fmt.Errorf("tickets: resolve follow-up files: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func (s *FollowupFileStore) ResolveFollowup(ctx context.Context, attemptID, actor uuid.UUID, decision domain.ManualResolution) (*domain.ExternalNoteAttempt, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	a, err := scanNoteAttempt(platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		UPDATE ticket_external_note_attempts
		SET manual_resolution = $3, resolved_by_user_id = $4, resolved_at = now(), updated_at = now()
		WHERE tenant_id = $1 AND id = $2 AND state = 'outcome_unknown' AND external_followup_id IS NULL AND manual_resolution IS NULL
		RETURNING `+noteAttemptColumns, tenantID, attemptID, string(decision), actor))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrFollowupResolutionNotApplicable
	}
	if err != nil {
		return nil, fmt.Errorf("tickets: resolve follow-up: %w", err)
	}
	return a, nil
}

func (s *FollowupFileStore) KnownFollowupIDs(ctx context.Context, provider, externalTicketID string) ([]string, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx, `
		SELECT external_followup_id FROM ticket_external_note_attempts
		WHERE tenant_id = $1 AND provider = $2 AND external_ticket_id = $3 AND external_followup_id IS NOT NULL`, tenantID, provider, externalTicketID)
	if err != nil {
		return nil, fmt.Errorf("tickets: list known follow-up ids: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// reconciledByRead marks (in failure_code, which a confirmed attempt otherwise leaves empty) that the id was found by reading the CRM, not returned by the write.
const reconciledByRead = "RECONCILED_BY_READ"

func (s *FollowupFileStore) AdoptFollowupID(ctx context.Context, attemptID uuid.UUID, followupID string) (*domain.ExternalNoteAttempt, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	a, err := scanNoteAttempt(platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		UPDATE ticket_external_note_attempts a
		SET state = 'confirmed_success', failure_code = $4, external_followup_id = $3, updated_at = now()
		WHERE a.tenant_id = $1 AND a.id = $2 AND a.state = 'outcome_unknown' AND a.external_followup_id IS NULL AND a.manual_resolution IS NULL
		  AND NOT EXISTS (SELECT 1 FROM ticket_external_note_attempts o
		                  WHERE o.tenant_id = a.tenant_id AND o.provider = a.provider AND o.external_ticket_id = a.external_ticket_id AND o.external_followup_id = $3)
		RETURNING `+noteAttemptColumns, tenantID, attemptID, followupID, reconciledByRead))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ports.ErrFollowupIDNotAdoptable
	}
	if err != nil {
		return nil, fmt.Errorf("tickets: adopt follow-up id: %w", err)
	}
	return a, nil
}

func (s *FollowupFileStore) ReconcileFiles(ctx context.Context, attemptID uuid.UUID, updates []ports.FileReadResult) (int, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return 0, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	n := 0
	for _, u := range updates {
		var code, ext *string
		switch u.To {
		case domain.FileConfirmed:
			if u.ExternalAttachmentID == "" {
				return n, fmt.Errorf("tickets: a file confirmed by reading needs the CRM's attachment id")
			}
			ext = &u.ExternalAttachmentID
		case domain.FileRejected:
			c := u.FailureCode
			code = &c
		default:
			return n, fmt.Errorf("tickets: a read can only confirm or reject a file, not %q", u.To)
		}
		tag, err := q.Exec(ctx, `
			UPDATE ticket_external_followup_files
			SET state = $4, failure_code = $5, external_attachment_id = $6, updated_at = now()
			WHERE tenant_id = $1 AND attempt_id = $2 AND id = $3 AND state = 'uncertain'`, tenantID, attemptID, u.FileID, string(u.To), code, ext)
		if err != nil {
			return n, fmt.Errorf("tickets: reconcile follow-up file: %w", err)
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

func (s *FollowupFileStore) Lock(ctx context.Context, attemptID uuid.UUID) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	if _, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "followup|"+tenantID.String()+"|"+attemptID.String()); err != nil {
		return fmt.Errorf("tickets: lock follow-up attempt: %w", err)
	}
	return nil
}

var _ ports.FollowupFileStore = (*FollowupFileStore)(nil)
