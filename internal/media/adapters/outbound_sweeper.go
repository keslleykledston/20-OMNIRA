package adapters

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// OutboundSweeper (ADR-0024) removes files nobody will send any more and applies the retention of the ones that were sent:
//   - an upload that was never attached to a message and expired (24 h) or was taken out of the composer: the row is deleted;
//   - a sent file older than the retention window (60 days, like inbound media; a sent audio is never transcribed, so it gets the longer window of migration 250): the row is marked purged and stays as the record.
//
// Unsent uploads: the ROW is deleted first, in one statement that takes the row lock the send path also takes (so a send and a sweep of the same upload
// cannot both win), and the FILE is removed afterwards (a crash in between leaves an orphan file, which the orphan pass collects).
// Sent files: erased under the per-tenant retention lock (see Once), because a legal hold must be able to stop them.
// Messages still queued are never purged: their file has not been delivered yet.
type OutboundSweeper struct {
	pool      *pgxpool.Pool
	files     *OutboundFiles
	retention time.Duration
	orphanAge time.Duration
	// usePolicy: the sent files follow the tenant's retention policy (media_days) instead of `retention` (OMNIRA_RETENTION_MEDIA_FROM_POLICY). A legal hold protects in both modes.
	usePolicy bool
}

// WithRetentionPolicy: see PostgresRepository.WithRetentionPolicy.
func (s *OutboundSweeper) WithRetentionPolicy(on bool) *OutboundSweeper {
	s.usePolicy = on
	return s
}

func NewOutboundSweeper(pool *pgxpool.Pool, files *OutboundFiles, retention time.Duration) *OutboundSweeper {
	return &OutboundSweeper{pool: pool, files: files, retention: retention, orphanAge: 48 * time.Hour}
}

type outboundRef struct{ tenantID, id uuid.UUID }

func (s *OutboundSweeper) system(ctx context.Context, fn func(ctx context.Context, q platformdb.Querier) error) error {
	return platformdb.WithTenantSession(ctx, s.pool, uuid.Nil, true, func(sctx context.Context) error {
		return fn(sctx, platformdb.QuerierFromContext(sctx, s.pool))
	})
}

// returning runs one statement that ends in RETURNING tenant_id, id and commits it before returning the references.
func (s *OutboundSweeper) returning(ctx context.Context, query string, args ...any) ([]outboundRef, error) {
	var out []outboundRef
	err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		rows, err := q.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r outboundRef
			if err := rows.Scan(&r.tenantID, &r.id); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

// Once runs one sweep and returns how many unsent uploads were deleted and how many sent files were purged.
func (s *OutboundSweeper) Once(ctx context.Context) (deleted, purged int, err error) {
	unsent, err := s.returning(ctx, `
		WITH d AS (
		  SELECT id FROM message_outbound_media
		  WHERE message_id IS NULL AND file_purged_at IS NULL AND expires_at < now()
		  ORDER BY expires_at LIMIT 200 FOR UPDATE SKIP LOCKED)
		DELETE FROM message_outbound_media m USING d WHERE m.id = d.id AND m.message_id IS NULL
		RETURNING m.tenant_id, m.id`)
	if err != nil {
		return 0, 0, err
	}
	// A file that cannot be removed never stops the others; the first failure is returned at the end. (An unsent file whose row is already deleted becomes an
	// orphan that the orphan pass collects; a sent file is left unmarked and retried at the next sweep.)
	var firstErr error
	failed := 0
	fail := func(err error) {
		failed++
		if firstErr == nil {
			firstErr = err
		}
	}
	for _, r := range unsent {
		if err := s.files.Remove(r.tenantID, r.id); err != nil {
			fail(err)
			continue
		}
		deleted++
	}
	// Sent files: candidates are listed first, then EACH is erased under the per-tenant retention lock (the one a legal hold takes when it is created)
	// after re-checking the same eligibility, so a hold created after the list was read still protects the file. The file is removed inside the same
	// transaction that marks the row. Order: lock -> re-check -> REMOVE THE FILE -> mark -> commit. Removal first is idempotent: if the mark or the commit
	// fails, the row stays unmarked and the next sweep removes the already-absent file again (Remove tolerates "not found") and marks it; if the removal
	// fails nothing is marked and the next sweep retries.
	const sentEligible = `
		  om.message_id IS NOT NULL AND om.file_purged_at IS NULL AND m.status <> 'queued'
		  AND om.created_at < retention_media_file_cutoff(om.tenant_id, now() - make_interval(secs => $1::float8), $2, om.kind, 'clean', false)
		  AND NOT retention_media_held(om.tenant_id, om.conversation_id)`
	var cands []outboundRef
	if err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
		rows, err := q.Query(ctx, `SELECT om.tenant_id, om.id FROM message_outbound_media om
		  JOIN messages m ON m.tenant_id = om.tenant_id AND m.id = om.message_id
		  WHERE `+sentEligible+` ORDER BY om.created_at LIMIT 200`, s.retention.Seconds(), s.usePolicy)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r outboundRef
			if err := rows.Scan(&r.tenantID, &r.id); err != nil {
				return err
			}
			cands = append(cands, r)
		}
		return rows.Err()
	}); err != nil {
		return deleted, 0, err
	}
	for _, r := range cands {
		r := r
		done := false
		err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
			if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('omnira.retention.' || $1::text, 0))`, r.tenantID); err != nil {
				return err
			}
			var id uuid.UUID
			err := q.QueryRow(ctx, `SELECT om.id FROM message_outbound_media om
			  JOIN messages m ON m.tenant_id = om.tenant_id AND m.id = om.message_id
			  WHERE om.tenant_id = $3 AND om.id = $4 AND`+sentEligible+` FOR UPDATE OF om`, s.retention.Seconds(), s.usePolicy, r.tenantID, r.id).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := s.files.Remove(r.tenantID, r.id); err != nil {
				return err
			}
			if _, err := q.Exec(ctx, `UPDATE message_outbound_media SET file_purged_at = now() WHERE tenant_id = $1 AND id = $2`, r.tenantID, r.id); err != nil {
				return err
			}
			done = true
			return nil
		})
		if err != nil {
			if ctx.Err() != nil {
				return deleted, purged, err
			}
			fail(err)
			continue
		}
		if done {
			purged++
		}
	}
	if failed > 0 {
		return deleted, purged, fmt.Errorf("outbound media: %d file(s) could not be swept (retried next sweep); first: %w", failed, firstErr)
	}
	return deleted, purged, nil
}

// Orphans removes files that no record owns (a crash between writing the file and inserting its row) and stale ".part" temporaries, once
// they are old enough that no upload can still be in flight.
func (s *OutboundSweeper) Orphans(ctx context.Context) (int, error) {
	return s.files.Orphans(s.orphanAge, 200, func(tenantID, id uuid.UUID) (bool, error) {
		var exists bool
		err := s.system(ctx, func(ctx context.Context, q platformdb.Querier) error {
			return q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM message_outbound_media WHERE tenant_id=$1 AND id=$2 AND file_purged_at IS NULL)`, tenantID, id).Scan(&exists)
		})
		return exists, err
	})
}

// Run sweeps every interval until ctx ends. Failures are logged and retried at the next tick.
func (s *OutboundSweeper) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if d, p, err := s.Once(ctx); err != nil {
			log.Printf("outbound media: sweep incomplete (unsent=%d purged=%d): %v", d, p, err)
		} else if d+p > 0 {
			log.Printf("outbound media: swept unsent=%d purged=%d", d, p)
		}
		if n, err := s.Orphans(ctx); err != nil {
			log.Printf("outbound media: orphan pass failed: %v", err)
		} else if n > 0 {
			log.Printf("outbound media: removed %d orphan file(s)", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
