package adapters

import (
	"context"
	"time"

	"github.com/omnira/omnira/internal/media/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

var _ ports.AnalysisRepository = (*PostgresRepository)(nil)

// ClaimAnalysis leases due jobs whose input file is cleared and still on disk. A transcript that belongs to the external engine
// (external_transcription_applies, migration 000249) is never returned here: ClaimExternalTranscripts takes it.
func (r *PostgresRepository) ClaimAnalysis(ctx context.Context, kind string, limit int, lease time.Duration) ([]ports.AnalysisWork, error) {
	return r.claim(ctx, kind, false, limit, lease)
}

var _ ports.ExternalTranscriptRepository = (*PostgresRepository)(nil)

func (r *PostgresRepository) ClaimExternalTranscripts(ctx context.Context, limit int, lease time.Duration) ([]ports.AnalysisWork, error) {
	return r.claim(ctx, "transcript", true, limit, lease)
}

func (r *PostgresRepository) claim(ctx context.Context, kind string, external bool, limit int, lease time.Duration) ([]ports.AnalysisWork, error) {
	if limit <= 0 {
		limit = 1
	}
	var out []ports.AnalysisWork
	err := r.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		rows, err := q.Query(ctx, `
			WITH due AS (
			  SELECT a.id FROM message_media_analysis a
			  JOIN tenants t ON t.id = a.tenant_id AND t.status = 'active'
			  WHERE a.status = 'pending' AND a.kind = $1 AND a.next_attempt_at <= now()
			    AND (a.kind <> 'transcript' OR external_transcription_applies(a.tenant_id, a.message_id) = $4)
			  ORDER BY a.next_attempt_at, a.created_at
			  LIMIT $2
			  FOR UPDATE OF a SKIP LOCKED
			  FOR SHARE OF t SKIP LOCKED
			), claimed AS (
			  UPDATE message_media_analysis a
			  SET attempts = a.attempts + 1, next_attempt_at = now() + make_interval(secs => $3::float8), updated_at = now(),
			      engine = CASE WHEN a.kind <> 'transcript' THEN a.engine WHEN $4 THEN 'gemini' ELSE 'whisper-local' END
			  FROM due WHERE a.id = due.id
			  RETURNING a.id, a.tenant_id, a.message_id, a.kind, a.attempts
			)
			SELECT c.id, c.tenant_id, c.message_id, mm.id, c.kind, c.attempts, mm.mime
			FROM claimed c
			JOIN message_media mm ON mm.tenant_id = c.tenant_id AND mm.message_id = c.message_id`,
			kind, limit, lease.Seconds(), external)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var w ports.AnalysisWork
			if err := rows.Scan(&w.ID, &w.TenantID, &w.MessageID, &w.MediaID, &w.Kind, &w.Attempts, &w.Mime); err != nil {
				return err
			}
			out = append(out, w)
		}
		return rows.Err()
	})
	return out, err
}

func (r *PostgresRepository) SaveAnalysis(ctx context.Context, w ports.AnalysisWork, a ports.Analysis) error {
	return r.system(ctx, func(ctx context.Context, db platformdb.Querier) error {
		tag, err := db.Exec(ctx, `
			UPDATE message_media_analysis
			SET status='done', body=$3, language=$4, model=$5, suspicious=$6, reason=$7, updated_at=now()
			WHERE tenant_id=$1 AND id=$2 AND status='pending'`,
			w.TenantID, w.ID, a.Text, a.Language, a.Model, a.Suspicious, a.Reason)
		return requireOne(tag.RowsAffected(), err)
	})
}

func (r *PostgresRepository) SaveAnalysisEmpty(ctx context.Context, w ports.AnalysisWork, reason string) error {
	return r.system(ctx, func(ctx context.Context, db platformdb.Querier) error {
		tag, err := db.Exec(ctx, `UPDATE message_media_analysis SET status='empty', reason=$3, updated_at=now() WHERE tenant_id=$1 AND id=$2 AND status='pending'`,
			w.TenantID, w.ID, reason)
		return requireOne(tag.RowsAffected(), err)
	})
}

func (r *PostgresRepository) FailAnalysis(ctx context.Context, w ports.AnalysisWork, reason string) error {
	return r.system(ctx, func(ctx context.Context, db platformdb.Querier) error {
		tag, err := db.Exec(ctx, `UPDATE message_media_analysis SET status='failed', reason=$3, updated_at=now() WHERE tenant_id=$1 AND id=$2 AND status='pending'`,
			w.TenantID, w.ID, reason)
		return requireOne(tag.RowsAffected(), err)
	})
}

func (r *PostgresRepository) RetryAnalysis(ctx context.Context, w ports.AnalysisWork, delay time.Duration, reason string) error {
	return r.system(ctx, func(ctx context.Context, db platformdb.Querier) error {
		_, err := db.Exec(ctx, `UPDATE message_media_analysis SET next_attempt_at = now() + make_interval(secs => $3::float8), reason=$4, updated_at=now() WHERE tenant_id=$1 AND id=$2 AND status='pending'`,
			w.TenantID, w.ID, delay.Seconds(), reason)
		return err
	})
}

var _ ports.VisionRepository = (*PostgresRepository)(nil)

// EnqueueVision creates pending description / document_text jobs, but ONLY for tenants that switched the external AI on
// (which requires a key and a recorded consent, enforced by the table's CHECK) and only for cleared files still on
// disk and recent enough to matter. A tenant that has not opted in never gets a row, so nothing about its media
// shows up anywhere and nothing is ever sent.
func (r *PostgresRepository) EnqueueVision(ctx context.Context, newerThan time.Time, limit int) (int, error) {
	if limit <= 0 {
		limit = 20
	}
	var n int
	err := r.system(ctx, func(ctx context.Context, db platformdb.Querier) error {
		tag, err := db.Exec(ctx, `
			INSERT INTO message_media_analysis (tenant_id, message_id, kind, engine)
			SELECT mm.tenant_id, mm.message_id,
			       CASE WHEN mm.mime = 'application/pdf' THEN 'document_text' ELSE 'description' END, 'gemini'
			FROM message_media mm
			JOIN tenant_ai_integrations ti ON ti.tenant_id = mm.tenant_id AND ti.provider = 'gemini' AND ti.enabled
			JOIN tenants tn ON tn.id = mm.tenant_id AND tn.status = 'active'
			JOIN messages m ON m.tenant_id = mm.tenant_id AND m.id = mm.message_id
			WHERE mm.status = 'clean' AND mm.file_purged_at IS NULL AND mm.created_at >= $1
			  AND mm.mime IN ('image/jpeg','image/png','image/webp','application/pdf')
			  -- ADR-0062 G3: a group conversation's file is a group's image, the ONE copy the group AI reads (groups/adapters/group_twin.go):
			  -- the group consent decides (group_media_enabled, as for the group pipeline), and only while the group is enabled
			  AND (NOT m.in_group_conversation OR (ti.group_media_enabled AND EXISTS (
			        SELECT 1 FROM conversations c JOIN wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
			        WHERE c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND wg.reading_state = 'enabled')))
			  AND NOT EXISTS (SELECT 1 FROM message_media_analysis a WHERE a.tenant_id = mm.tenant_id AND a.message_id = mm.message_id
			                  AND a.kind IN ('description','document_text'))
			ORDER BY mm.created_at
			LIMIT $2
			FOR SHARE OF tn SKIP LOCKED
			ON CONFLICT (tenant_id, message_id, kind) DO NOTHING`, newerThan, limit)
		n = int(tag.RowsAffected())
		return err
	})
	return n, err
}

func (r *PostgresRepository) SkipAnalysis(ctx context.Context, w ports.AnalysisWork, reason string) error {
	return r.system(ctx, func(ctx context.Context, db platformdb.Querier) error {
		tag, err := db.Exec(ctx, `UPDATE message_media_analysis SET status='skipped', reason=$3, updated_at=now() WHERE tenant_id=$1 AND id=$2 AND status='pending'`,
			w.TenantID, w.ID, reason)
		return requireOne(tag.RowsAffected(), err)
	})
}
