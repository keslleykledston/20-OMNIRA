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

// BeginSend marks files as being sent (send_count + 1) and is atomic on the state AND the count: a file that is already pending with send_count > 0 was marked by
// another request (or by a dead one) and belongs to the reconciliation; it is never begun again, so two concurrent begins never both get the same file.
func (s *FollowupFileStore) BeginSend(ctx context.Context, attemptID uuid.UUID, fileIDs []uuid.UUID, from []domain.FileState) ([]domain.FollowupFile, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx, `
		UPDATE ticket_external_followup_files
		SET state = 'pending', failure_code = NULL, send_count = send_count + 1, updated_at = now()
		WHERE tenant_id = $1 AND attempt_id = $2 AND id = ANY($3) AND state = ANY($4) AND (state <> 'pending' OR send_count = 0)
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

// ReleaseNeverBegun implements ports.FollowupFileStore.ReleaseNeverBegun: atomic on state AND send_count, like BeginSend. Zero rows = a request marked the file as
// being sent between the reader's List and this UPDATE (or it was settled): the caller must leave the file alone.
func (s *FollowupFileStore) ReleaseNeverBegun(ctx context.Context, fileID uuid.UUID, to domain.FileState, failureCode string) (bool, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return false, err
	}
	var code *string
	if failureCode != "" {
		code = &failureCode
	}
	tag, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx, `
		UPDATE ticket_external_followup_files SET state = $3, failure_code = $4, updated_at = now()
		WHERE tenant_id = $1 AND id = $2 AND state = 'pending' AND send_count = 0`, tenantID, fileID, string(to), code)
	if err != nil {
		return false, fmt.Errorf("tickets: release never-begun follow-up file: %w", err)
	}
	return tag.RowsAffected() == 1, nil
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

// manualCandidate marks (in failure_code, which a confirmed attempt otherwise leaves empty) that the id is the one a PERSON confirmed from a probable match.
const manualCandidate = "MANUAL_CANDIDATE"

func (s *FollowupFileStore) ConfirmFollowupCandidate(ctx context.Context, attemptID, actor uuid.UUID, candidateID string) (*domain.ExternalNoteAttempt, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	a, err := scanNoteAttempt(q.QueryRow(ctx, `
		UPDATE ticket_external_note_attempts a
		SET state = 'confirmed_success', failure_code = $5, external_followup_id = $3, manual_resolution = 'exists', resolved_by_user_id = $4, resolved_at = now(), updated_at = now()
		WHERE a.tenant_id = $1 AND a.id = $2 AND a.state = 'outcome_unknown' AND a.external_followup_id IS NULL AND a.manual_resolution IS NULL
		  AND EXISTS (SELECT 1 FROM ticket_external_followup_reads r
		              WHERE r.tenant_id = a.tenant_id AND r.attempt_id = a.id AND r.file_id IS NULL AND r.verdict = 'probable_match' AND r.candidate_id = $3)
		  AND NOT EXISTS (SELECT 1 FROM ticket_external_note_attempts o
		                  WHERE o.tenant_id = a.tenant_id AND o.provider = a.provider AND o.external_ticket_id = a.external_ticket_id AND o.external_followup_id = $3)
		RETURNING `+noteAttemptColumns, tenantID, attemptID, candidateID, actor, manualCandidate))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ports.ErrFollowupIDNotAdoptable
	}
	if err != nil {
		return nil, fmt.Errorf("tickets: confirm follow-up candidate: %w", err)
	}
	if _, err := q.Exec(ctx, `
		UPDATE ticket_external_followup_reads SET confirmed_by_user_id = $4, confirmed_at = now()
		WHERE tenant_id = $1 AND attempt_id = $2 AND file_id IS NULL AND candidate_id = $3`, tenantID, attemptID, candidateID, actor); err != nil {
		return nil, fmt.Errorf("tickets: stamp the confirmed candidate: %w", err)
	}
	return a, nil
}

func (s *FollowupFileStore) ConfirmFileCandidates(ctx context.Context, attemptID, actor uuid.UUID, candidates map[uuid.UUID]string) (int, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return 0, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	n := 0
	for fileID, cand := range candidates {
		if cand == "" {
			return n, fmt.Errorf("tickets: a confirmed file candidate needs the CRM's attachment id")
		}
		tag, err := q.Exec(ctx, `
			UPDATE ticket_external_followup_files f
			SET state = 'confirmed', failure_code = NULL, external_attachment_id = $4, manual_resolution = 'exists', resolved_by_user_id = $5, resolved_at = now(), updated_at = now()
			WHERE f.tenant_id = $1 AND f.attempt_id = $2 AND f.id = $3 AND f.state = 'uncertain'
			  AND EXISTS (SELECT 1 FROM ticket_external_followup_reads r
			              WHERE r.tenant_id = f.tenant_id AND r.attempt_id = f.attempt_id AND r.file_id = f.id AND r.verdict = 'probable_match' AND r.candidate_id = $4)`,
			tenantID, attemptID, fileID, cand, actor)
		if err != nil {
			return n, fmt.Errorf("tickets: confirm file candidate: %w", err)
		}
		if tag.RowsAffected() == 1 {
			n++
			if _, err := q.Exec(ctx, `
				UPDATE ticket_external_followup_reads SET confirmed_by_user_id = $5, confirmed_at = now()
				WHERE tenant_id = $1 AND attempt_id = $2 AND file_id = $3 AND candidate_id = $4`, tenantID, attemptID, fileID, cand, actor); err != nil {
				return n, fmt.Errorf("tickets: stamp the confirmed candidate: %w", err)
			}
		}
	}
	return n, nil
}

func (s *FollowupFileStore) ReconcileFiles(ctx context.Context, attemptID uuid.UUID, updates []ports.FileReadResult) (int, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return 0, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	n := 0
	for _, u := range updates {
		if u.To != domain.FileConfirmed {
			return n, fmt.Errorf("tickets: a read can only confirm a file it proved, not %q", u.To)
		}
		if u.ExternalAttachmentID == "" {
			return n, fmt.Errorf("tickets: a file confirmed by reading needs the CRM's attachment id")
		}
		// proven = the id OMNIRA already held for this file: the update refuses any other id
		tag, err := q.Exec(ctx, `
			UPDATE ticket_external_followup_files
			SET state = 'confirmed', failure_code = NULL, updated_at = now()
			WHERE tenant_id = $1 AND attempt_id = $2 AND id = $3 AND state = 'uncertain' AND external_attachment_id = $4`, tenantID, attemptID, u.FileID, u.ExternalAttachmentID)
		if err != nil {
			return n, fmt.Errorf("tickets: reconcile follow-up file: %w", err)
		}
		n += int(tag.RowsAffected())
	}
	return n, nil
}

func (s *FollowupFileStore) RecordReads(ctx context.Context, attemptID, actor uuid.UUID, reads []ports.NewFollowupRead) error {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	for _, r := range reads {
		var fileID *uuid.UUID
		if r.FileID != uuid.Nil {
			f := r.FileID
			fileID = &f
		}
		var reason, cand *string
		if r.Reason != "" {
			reason = &r.Reason
		}
		if r.CandidateID != "" {
			cand = &r.CandidateID
		}
		// one row per follow-up / file (the partial unique indexes of 000236); an older reading, and its candidate, is replaced
		const set = `verdict = EXCLUDED.verdict, reason = EXCLUDED.reason, candidate_id = EXCLUDED.candidate_id, candidate_at = EXCLUDED.candidate_at,
			candidate_chars = EXCLUDED.candidate_chars, checked_by_user_id = EXCLUDED.checked_by_user_id, checked_at = now(), confirmed_by_user_id = NULL, confirmed_at = NULL`
		target := `(tenant_id, attempt_id) WHERE file_id IS NULL`
		if fileID != nil {
			target = `(tenant_id, attempt_id, file_id) WHERE file_id IS NOT NULL`
		}
		if _, err := q.Exec(ctx, `
			INSERT INTO ticket_external_followup_reads (tenant_id, attempt_id, file_id, verdict, reason, candidate_id, candidate_at, candidate_chars, checked_by_user_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT `+target+` DO UPDATE SET `+set,
			tenantID, attemptID, fileID, string(r.Verdict), reason, cand, r.CandidateAt, r.CandidateChars, actor); err != nil {
			return fmt.Errorf("tickets: record follow-up read: %w", err)
		}
	}
	return nil
}

func (s *FollowupFileStore) ListReads(ctx context.Context, attemptID uuid.UUID) ([]domain.FollowupRead, error) {
	tenantID, err := attemptTenantOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := platformdb.QuerierFromContext(ctx, s.pool).Query(ctx, `
		SELECT id, tenant_id, attempt_id, file_id, verdict, COALESCE(reason, ''), COALESCE(candidate_id, ''), candidate_at, candidate_chars, checked_by_user_id, checked_at, confirmed_by_user_id, confirmed_at
		FROM ticket_external_followup_reads WHERE tenant_id = $1 AND attempt_id = $2 ORDER BY file_id NULLS FIRST, checked_at`, tenantID, attemptID)
	if err != nil {
		return nil, fmt.Errorf("tickets: list follow-up reads: %w", err)
	}
	defer rows.Close()
	var out []domain.FollowupRead
	for rows.Next() {
		var r domain.FollowupRead
		var v string
		if err := rows.Scan(&r.ID, &r.TenantID, &r.AttemptID, &r.FileID, &v, &r.Reason, &r.CandidateID, &r.CandidateAt, &r.CandidateChars, &r.CheckedBy, &r.CheckedAt, &r.ConfirmedBy, &r.ConfirmedAt); err != nil {
			return nil, fmt.Errorf("tickets: read follow-up read: %w", err)
		}
		r.Verdict = domain.ReadVerdict(v)
		out = append(out, r)
	}
	return out, rows.Err()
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
