package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/retention/application"
	"github.com/omnira/omnira/internal/retention/domain"
)

// ErrForbidden: the database refused because the caller is not an administrator of the tenant (the report and erasure functions check it themselves).
var ErrForbidden = errors.New("retention: not authorized")

// Store keeps the policy, holds and runs, in the CALLER'S tenant session: RLS limits every read and write to the administrator's own tenant.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

var _ application.Store = (*Store)(nil)

func (s *Store) q(ctx context.Context) platformdb.Querier {
	return platformdb.QuerierFromContext(ctx, s.pool)
}

func mapErr(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "42501":
			return ErrForbidden
		case "55000":
			return application.ErrNotEnforced
		case "23505":
			return application.ErrHoldExists
		case "23503":
			return application.ErrConversationHeld
		}
	}
	return err
}

func (s *Store) GetPolicy(ctx context.Context, tenant uuid.UUID) (domain.Policy, bool, error) {
	var p domain.Policy
	err := s.q(ctx).QueryRow(ctx, `SELECT messages_days, media_days, media_days_explicit, copilot_private_days, summaries_days, media_analysis_days, ai_cache_hours, audit_days, enforcement_enabled
		FROM tenant_retention_policies WHERE tenant_id = $1`, tenant).
		Scan(&p.MessagesDays, &p.MediaDays, &p.MediaDaysExplicit, &p.CopilotPrivateDays, &p.SummariesDays, &p.MediaAnalysisDays, &p.AICacheHours, &p.AuditDays, &p.EnforcementEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Defaults(), false, nil
	}
	return p, err == nil, mapErr(err)
}

func (s *Store) UpsertPolicy(ctx context.Context, tenant, actor uuid.UUID, p domain.Policy) error {
	_, err := s.q(ctx).Exec(ctx, `INSERT INTO tenant_retention_policies (tenant_id, messages_days, media_days, copilot_private_days, summaries_days, media_analysis_days, ai_cache_hours, audit_days, enforcement_enabled, updated_by, media_days_explicit)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		ON CONFLICT (tenant_id) DO UPDATE SET messages_days=$2, media_days=$3, copilot_private_days=$4, summaries_days=$5, media_analysis_days=$6, ai_cache_hours=$7, audit_days=$8,
		  enforcement_enabled=$9, updated_by=$10, media_days_explicit=$11, updated_at=now()`,
		tenant, p.MessagesDays, p.MediaDays, p.CopilotPrivateDays, p.SummariesDays, p.MediaAnalysisDays, p.AICacheHours, p.AuditDays, p.EnforcementEnabled, actor, p.MediaDaysExplicit)
	return mapErr(err)
}

func (s *Store) Report(ctx context.Context, tenant uuid.UUID, c domain.Cutoffs) (json.RawMessage, error) {
	var raw []byte
	err := s.q(ctx).QueryRow(ctx, `SELECT retention_report($1,$2,$3,$4,$5,$6,$7,$8)`, tenant, c.Messages, c.Media, c.Copilot, c.Summaries, c.Analysis, c.Audit, c.MediaOwn).Scan(&raw)
	return raw, mapErr(err)
}

func (s *Store) PurgeCopilot(ctx context.Context, tenant uuid.UUID, cutoff time.Time, batch int) (json.RawMessage, error) {
	var raw []byte
	err := s.q(ctx).QueryRow(ctx, `SELECT retention_copilot_purge($1,$2,$3)`, tenant, cutoff, batch).Scan(&raw)
	return raw, mapErr(err)
}

func (s *Store) SaveRun(ctx context.Context, tenant, actor uuid.UUID, kind, status string, p domain.Policy, report json.RawMessage) (application.Run, error) {
	pol, _ := json.Marshal(p)
	r := application.Run{Kind: kind, Status: status, Policy: pol, Report: report}
	err := s.q(ctx).QueryRow(ctx, `INSERT INTO retention_runs (tenant_id, kind, status, requested_by, policy, report) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id, created_at`,
		tenant, kind, status, actor, pol, []byte(report)).Scan(&r.ID, &r.CreatedAt)
	return r, mapErr(err)
}

func (s *Store) ListRuns(ctx context.Context, tenant uuid.UUID, limit int) ([]application.Run, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT id, kind, status, policy, report, created_at FROM retention_runs WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT $2`, tenant, limit)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []application.Run{}
	for rows.Next() {
		var r application.Run
		var pol, rep []byte
		if err := rows.Scan(&r.ID, &r.Kind, &r.Status, &pol, &rep, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Policy, r.Report = pol, rep
		out = append(out, r)
	}
	return out, rows.Err()
}

const holdCols = `id, scope, conversation_id, reason, created_by, created_at, released_at`

func scanHold(row pgx.Row) (application.Hold, error) {
	var h application.Hold
	err := row.Scan(&h.ID, &h.Scope, &h.ConversationID, &h.Reason, &h.CreatedBy, &h.CreatedAt, &h.ReleasedAt)
	return h, err
}

func (s *Store) CreateHold(ctx context.Context, tenant, actor uuid.UUID, scope string, conversation *uuid.UUID, reason string) (application.Hold, error) {
	h, err := scanHold(s.q(ctx).QueryRow(ctx, `INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason, created_by) VALUES ($1,$2,$3,$4,$5) RETURNING `+holdCols,
		tenant, scope, conversation, reason, actor))
	return h, mapErr(err)
}

func (s *Store) ReleaseHold(ctx context.Context, tenant, actor, id uuid.UUID) (application.Hold, error) {
	h, err := scanHold(s.q(ctx).QueryRow(ctx, `UPDATE retention_legal_holds SET released_at = now(), released_by = $3 WHERE tenant_id = $1 AND id = $2 AND released_at IS NULL RETURNING `+holdCols, tenant, id, actor))
	if errors.Is(err, pgx.ErrNoRows) {
		return application.Hold{}, application.ErrHoldNotFound
	}
	return h, mapErr(err)
}

func (s *Store) ListHolds(ctx context.Context, tenant uuid.UUID, activeOnly bool) ([]application.Hold, error) {
	q := `SELECT ` + holdCols + ` FROM retention_legal_holds WHERE tenant_id = $1`
	if activeOnly {
		q += ` AND released_at IS NULL`
	}
	rows, err := s.q(ctx).Query(ctx, q+` ORDER BY created_at DESC LIMIT 200`, tenant)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []application.Hold{}
	for rows.Next() {
		h, err := scanHold(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
