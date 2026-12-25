package adapters

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/groupai/application"
	"github.com/omnira/omnira/internal/groupai/domain"
	"github.com/omnira/omnira/internal/intelligence/contextwindow"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// CopilotStore is the PostgreSQL implementation of application.CopilotStore. Every method opens its OWN short system session (no transaction survives a model call); the work of a
// single company runs in a system session scoped to it and refuses a suspended one.
type CopilotStore struct{ pool *pgxpool.Pool }

var _ application.CopilotStore = (*CopilotStore)(nil)

func NewCopilotStore(pool *pgxpool.Pool) *CopilotStore { return &CopilotStore{pool: pool} }

func (s *CopilotStore) q(ctx context.Context) platformdb.Querier {
	return platformdb.QuerierFromContext(ctx, s.pool)
}

// anyTenant runs fn in a system session that is not scoped to one company (the cross-company queue).
func (s *CopilotStore) anyTenant(ctx context.Context, fn func(ctx context.Context) error) error {
	return platformdb.WithTenantSession(ctx, s.pool, uuid.Nil, true, fn)
}

var errSuspended = errors.New("company is suspended")

// inTenant runs fn in a system session scoped to ONE company, after locking it active (a suspended company is read by nobody).
func (s *CopilotStore) inTenant(ctx context.Context, tenantID uuid.UUID, fn func(ctx context.Context) error) error {
	return platformdb.WithSystemTenantSession(ctx, s.pool, tenantID, func(c context.Context) error {
		if active, err := platformdb.LockTenantActive(c, s.q(c), tenantID); err != nil {
			return err
		} else if !active {
			return errSuspended
		}
		return fn(c)
	})
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------- the queue

// Claim runs in one transaction: expired leases are requeued, then the pending jobs (oldest message first, never a group that is already running) are read with SKIP LOCKED, the pure
// policy of intelligence/contextwindow decides which are READY at `now`, and those become running.
func (s *CopilotStore) Claim(ctx context.Context, now time.Time, policy contextwindow.Policy, limit int, lease time.Duration) ([]application.CopilotJob, error) {
	if limit <= 0 {
		limit = 1
	}
	var out []application.CopilotJob
	err := s.anyTenant(ctx, func(c context.Context) error {
		q := s.q(c)
		// a worker that died: its running job goes back to the queue (merged into the pending one of the group, if any), keeping the number of attempts
		if _, err := q.Exec(c, `
			WITH dead AS (
			  UPDATE group_copilot_jobs SET state = 'requeued', locked_until = NULL, last_error_class = 'lease_expired', updated_at = $1
			  WHERE state = 'running' AND locked_until < $1
			  RETURNING tenant_id, conversation_id, first_message_at, last_message_at, last_message_id, message_count, attempts)
			INSERT INTO group_copilot_jobs AS j (tenant_id, conversation_id, first_message_at, last_message_at, last_message_id, message_count, attempts, last_error_class)
			SELECT tenant_id, conversation_id, first_message_at, last_message_at, last_message_id, message_count, attempts, 'lease_expired' FROM dead
			ON CONFLICT (tenant_id, conversation_id) WHERE state = 'pending' DO UPDATE SET
			  first_message_at = LEAST(j.first_message_at, EXCLUDED.first_message_at),
			  last_message_id  = CASE WHEN EXCLUDED.last_message_at >= j.last_message_at THEN EXCLUDED.last_message_id ELSE j.last_message_id END,
			  last_message_at  = GREATEST(j.last_message_at, EXCLUDED.last_message_at),
			  message_count    = j.message_count + EXCLUDED.message_count,
			  attempts         = GREATEST(j.attempts, EXCLUDED.attempts)`, now); err != nil {
			return err
		}
		rows, err := q.Query(c, `
			SELECT j.id, j.tenant_id, j.conversation_id, j.first_message_at, j.last_message_at, j.last_message_id, j.message_count, j.attempts
			FROM group_copilot_jobs j JOIN tenants t ON t.id = j.tenant_id AND t.status = 'active'
			WHERE j.state = 'pending' AND (j.next_attempt_at IS NULL OR j.next_attempt_at <= $1)
			  AND NOT EXISTS (SELECT 1 FROM group_copilot_jobs r WHERE r.tenant_id = j.tenant_id AND r.conversation_id = j.conversation_id AND r.state = 'running')
			ORDER BY j.last_message_at, j.id
			LIMIT $2
			FOR UPDATE OF j SKIP LOCKED`, now, limit*4)
		if err != nil {
			return err
		}
		var ready []application.CopilotJob
		for rows.Next() {
			var j application.CopilotJob
			if err := rows.Scan(&j.ID, &j.TenantID, &j.ConversationID, &j.FirstAt, &j.LastAt, &j.LastMessageID, &j.Count, &j.Attempt); err != nil {
				rows.Close()
				return err
			}
			// the policy is a pure function of the persisted times and of the clock: ready when silent for Idle, or when MaxAge passed since the first unprocessed message
			if len(ready) < limit {
				if d, perr := policy.Evaluate(contextwindow.Snapshot{FirstAt: j.FirstAt, LastAt: j.LastAt, Count: j.Count}, now, contextwindow.TriggerNone); perr == nil && d.Ready {
					ready = append(ready, j)
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, j := range ready {
			var attempts int
			if err := q.QueryRow(c, `
				UPDATE group_copilot_jobs SET state = 'running', attempts = attempts + 1, started_at = $2, locked_until = $3, updated_at = $2
				WHERE id = $1 AND state = 'pending' RETURNING attempts`, j.ID, now, now.Add(lease)).Scan(&attempts); err != nil {
				return err
			}
			j.Attempt = attempts
			out = append(out, j)
		}
		return nil
	})
	return out, err
}

// move changes the state only for the holder of the current claim (the attempt number fences a worker whose lease expired).
func (s *CopilotStore) move(ctx context.Context, sql string, args ...any) (bool, error) {
	var ok bool
	err := s.anyTenant(ctx, func(c context.Context) error {
		tag, err := s.q(c).Exec(c, sql, args...)
		if err != nil {
			return err
		}
		ok = tag.RowsAffected() == 1
		return nil
	})
	return ok, err
}

func (s *CopilotStore) Complete(ctx context.Context, j application.CopilotJob, skipReason string, now time.Time) (bool, error) {
	state := "completed"
	if skipReason != "" {
		state = "skipped"
	}
	return s.move(ctx, `UPDATE group_copilot_jobs SET state = $3, skip_reason = NULLIF($4, ''), completed_at = $5, locked_until = NULL, last_error_class = NULL, updated_at = $5
		WHERE id = $1 AND attempts = $2 AND state = 'running'`, j.ID, j.Attempt, state, skipReason, now)
}

// Retry puts the work back as a pending job (merged into the one the group may have gotten meanwhile) after the backoff.
func (s *CopilotStore) Retry(ctx context.Context, j application.CopilotJob, class string, now time.Time, delay time.Duration) (bool, error) {
	var ok bool
	err := s.anyTenant(ctx, func(c context.Context) error {
		q := s.q(c)
		tag, err := q.Exec(c, `UPDATE group_copilot_jobs SET state = 'requeued', locked_until = NULL, last_error_class = $3, updated_at = $4
			WHERE id = $1 AND attempts = $2 AND state = 'running'`, j.ID, j.Attempt, class, now)
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
		ok = true
		_, err = q.Exec(c, `
			INSERT INTO group_copilot_jobs AS g (tenant_id, conversation_id, first_message_at, last_message_at, last_message_id, message_count, attempts, next_attempt_at, last_error_class)
			SELECT tenant_id, conversation_id, first_message_at, last_message_at, last_message_id, message_count, attempts, $2::timestamptz, $3::text FROM group_copilot_jobs WHERE id = $1
			ON CONFLICT (tenant_id, conversation_id) WHERE state = 'pending' DO UPDATE SET
			  first_message_at = LEAST(g.first_message_at, EXCLUDED.first_message_at),
			  last_message_id  = CASE WHEN EXCLUDED.last_message_at >= g.last_message_at THEN EXCLUDED.last_message_id ELSE g.last_message_id END,
			  last_message_at  = GREATEST(g.last_message_at, EXCLUDED.last_message_at),
			  message_count    = g.message_count + EXCLUDED.message_count,
			  attempts         = GREATEST(g.attempts, EXCLUDED.attempts),
			  next_attempt_at  = EXCLUDED.next_attempt_at,
			  last_error_class = EXCLUDED.last_error_class`, j.ID, now.Add(delay), class)
		return err
	})
	return ok, err
}

func (s *CopilotStore) Dead(ctx context.Context, j application.CopilotJob, class string, now time.Time) (bool, error) {
	return s.move(ctx, `UPDATE group_copilot_jobs SET state = 'failed', last_error_class = $3, completed_at = $4, locked_until = NULL, updated_at = $4
		WHERE id = $1 AND attempts = $2 AND state = 'running'`, j.ID, j.Attempt, class, now)
}

func (s *CopilotStore) Maintain(ctx context.Context, now time.Time, ttl, keep time.Duration) (int, error) {
	var expired int
	err := s.anyTenant(ctx, func(c context.Context) error {
		q := s.q(c)
		tag, err := q.Exec(c, `UPDATE group_copilot_suggestions SET status = 'expired' WHERE status = 'proposed' AND created_at < $1`, now.Add(-ttl))
		if err != nil {
			return err
		}
		expired = int(tag.RowsAffected())
		_, err = q.Exec(c, `DELETE FROM group_copilot_jobs WHERE state IN ('completed', 'skipped', 'failed', 'requeued') AND updated_at < $1`, now.Add(-keep))
		return err
	})
	return expired, err
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------- reading

func (s *CopilotStore) Eligibility(ctx context.Context, tenantID, conversationID uuid.UUID) (application.CopilotEligibility, error) {
	var el application.CopilotEligibility
	err := s.inTenant(ctx, tenantID, func(c context.Context) error {
		if err := s.q(c).QueryRow(c, `SELECT COALESCE((SELECT e.enabled FROM tenant_entitlements e WHERE e.tenant_id = $1 AND e.capability = 'group_copilot_subjects'), false)`, tenantID).Scan(&el.Flag); err != nil {
			return err
		}
		err := s.q(c).QueryRow(c, `SELECT true, g.enabled, g.ai_enabled FROM conversations c JOIN wa_groups g ON g.tenant_id = c.tenant_id AND g.id = c.wa_group_id
			WHERE c.tenant_id = $1 AND c.id = $2 AND c.conversation_kind = 'group'`, tenantID, conversationID).Scan(&el.IsGroup, &el.GroupEnabled, &el.AIEnabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return el, err
}

// copilotOverlap is how far behind the watermark a message may still turn up: a message whose transaction committed late carries a created_at older than the watermark.
// Inside this window the reading takes every visible message that is NOT in the set of the ones already analyzed (group_copilot_watermarks.analyzed_ids).
const copilotOverlap = "interval '10 minutes'"

// copilotAnalyzedCap is the most ids the overlap set keeps; past it the window starts after the oldest kept message (analyzed_floor), so nothing analyzed is ever read as new.
const copilotAnalyzedCap = 500

// the messages a group would show: not private notes, and a send only once it left (the same rule as the group_message_log view)
const copilotVisibleMessage = `m.tenant_id = $1 AND m.conversation_id = $2 AND m.in_group_conversation AND NOT m.private AND (m.direction = 'inbound' OR m.status IN ('sent', 'delivered', 'read'))`

func (s *CopilotStore) Load(ctx context.Context, j application.CopilotJob, maxMessages, snippetRunes int) (application.CopilotInput, error) {
	var in application.CopilotInput
	err := s.inTenant(ctx, j.TenantID, func(c context.Context) error {
		q := s.q(c)
		var w application.CopilotWatermark
		var rawSet []byte
		var floor *time.Time
		err := q.QueryRow(c, `SELECT last_message_id, last_message_at, analyzed_ids, analyzed_floor FROM group_copilot_watermarks WHERE tenant_id = $1 AND conversation_id = $2`,
			j.TenantID, j.ConversationID).Scan(&w.MessageID, &w.At, &rawSet, &floor)
		switch {
		case err == nil:
			in.Watermark = &w
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return err
		}
		// no watermark yet: only the recent past of the first unread message (never the whole history)
		after, afterID, since := time.Time{}, uuid.Nil, j.FirstAt.Add(-time.Hour)
		hasW := in.Watermark != nil
		if hasW {
			after, afterID = w.At, w.MessageID
		}
		rows, err := q.Query(c, `
			SELECT m.id, m.direction = 'inbound', m.message_type, COALESCE(m.body, ''), m.created_at, COALESCE(NULLIF(btrim(cp.display_name), ''), cp.external_participant_id, '')
			FROM messages m LEFT JOIN channel_participants cp ON cp.tenant_id = m.tenant_id AND cp.id = m.sender_channel_participant_id
			WHERE `+copilotVisibleMessage+` AND (($3 AND ((m.created_at, m.id) > ($4, $5)
			        -- the overlap: a message committed late (created_at behind the watermark) that no run analyzed yet
			        OR (m.created_at > GREATEST($4::timestamptz - `+copilotOverlap+`, COALESCE($8::timestamptz, '-infinity'::timestamptz)) AND NOT ($9::jsonb @> to_jsonb(m.id::text))))
			      ) OR (NOT $3 AND m.created_at >= $6))
			ORDER BY m.created_at, m.id LIMIT $7`, j.TenantID, j.ConversationID, hasW, after, afterID, since, maxMessages+1, floor, analyzedSet(rawSet))
		if err != nil {
			return err
		}
		for rows.Next() {
			var m application.CopilotMessage
			if err := rows.Scan(&m.ID, &m.Inbound, &m.Type, &m.Body, &m.At, &m.Author); err != nil {
				rows.Close()
				return err
			}
			in.Messages = append(in.Messages, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(in.Messages) > maxMessages {
			in.Messages, in.HasMore = in.Messages[:maxMessages], true
		}
		if len(in.Messages) == 0 {
			return nil
		}
		last := in.Messages[len(in.Messages)-1]
		in.LastID, in.LastAt = last.ID, last.At
		for _, m := range in.Messages {
			in.Analyzed = append(in.Analyzed, m.ID)
		}

		// the open subjects, however old they are (a subject opened days ago can be taken up again now)
		srows, err := q.Query(c, `
			SELECT c.id, c.title, c.status, c.opened_at, c.reopen_count,
			  (SELECT count(*) FROM service_case_message_links l WHERE l.tenant_id = c.tenant_id AND l.service_case_id = c.id),
			  COALESCE((SELECT m.body FROM service_case_message_links l JOIN messages m ON m.tenant_id = l.tenant_id AND m.id = l.message_id
			             WHERE l.tenant_id = c.tenant_id AND l.service_case_id = c.id AND l.relation = 'origin'), ''),
			  COALESCE((SELECT array_agg(t.external_ticket_id ORDER BY t.created_at) FROM tickets t WHERE t.tenant_id = c.tenant_id AND t.service_case_id = c.id AND t.external_ticket_id <> ''), '{}')
			FROM service_cases c
			WHERE c.tenant_id = $1 AND c.status IN ('open', 'investigating', 'waiting') AND service_case_in_conversation($1, c.id, $2)
			ORDER BY c.opened_at DESC, c.id DESC LIMIT 15`, j.TenantID, j.ConversationID)
		if err != nil {
			return err
		}
		var caseIDs []uuid.UUID
		reopen := map[uuid.UUID]int{}
		evid := map[uuid.UUID]int{}
		for srows.Next() {
			var v application.CopilotSubjectView
			var rc int
			if err := srows.Scan(&v.ID, &v.Title, &v.Status, &v.OpenedAt, &rc, &v.Evidences, &v.OriginText, &v.Tickets); err != nil {
				srows.Close()
				return err
			}
			if len(v.Tickets) > 3 {
				v.Tickets = v.Tickets[:3]
			}
			in.Subjects = append(in.Subjects, v)
			caseIDs = append(caseIDs, v.ID)
			reopen[v.ID], evid[v.ID] = rc, v.Evidences
		}
		srows.Close()
		if err := srows.Err(); err != nil {
			return err
		}
		orows, err := q.Query(c, `
			SELECT COALESCE(m.body, ''), COALESCE(m.created_at, o.created_at), o.service_case_id
			FROM group_reply_obligations o LEFT JOIN messages m ON m.tenant_id = o.tenant_id AND m.id = o.origin_message_id
			WHERE o.tenant_id = $1 AND o.conversation_id = $2 AND o.status = 'open' ORDER BY o.created_at DESC, o.id DESC LIMIT 20`, j.TenantID, j.ConversationID)
		if err != nil {
			return err
		}
		for orows.Next() {
			var v application.CopilotObligationView
			if err := orows.Scan(&v.OriginText, &v.OriginAt, &v.CaseID); err != nil {
				orows.Close()
				return err
			}
			in.Obligations = append(in.Obligations, v)
		}
		orows.Close()
		if err := orows.Err(); err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(in.Messages))
		for i, m := range in.Messages {
			ids[i] = m.ID
		}
		in.Snapshot, err = snapshot(c, q, j.TenantID, j.ConversationID, caseIDs, ids)
		return err
	})
	return in, err
}

// analyzedSet is the stored overlap set as the JSON text the queries take ('[]' when there is none).
func analyzedSet(raw []byte) string {
	if len(raw) == 0 {
		return "[]"
	}
	return string(raw)
}

// snapshot reads the state every suggestion stands on: the subjects (status, reopenings, evidence) and the cited messages (the subjects they are tied to, their obligations).
func snapshot(ctx context.Context, q platformdb.Querier, tenant, conversation uuid.UUID, cases, messages []uuid.UUID) (domain.StateSnapshot, error) {
	snap := domain.StateSnapshot{Cases: map[uuid.UUID]string{}, Messages: map[uuid.UUID]string{}}
	if len(cases) > 0 {
		rows, err := q.Query(ctx, `
			SELECT c.id, c.status, c.reopen_count, (SELECT count(*) FROM service_case_message_links l WHERE l.tenant_id = c.tenant_id AND l.service_case_id = c.id)
			FROM service_cases c WHERE c.tenant_id = $1 AND c.id = ANY($2)`, tenant, cases)
		if err != nil {
			return snap, err
		}
		for rows.Next() {
			var id uuid.UUID
			var status string
			var reopen, evidence int
			if err := rows.Scan(&id, &status, &reopen, &evidence); err != nil {
				rows.Close()
				return snap, err
			}
			snap.Cases[id] = domain.CaseState(status, reopen, evidence)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return snap, err
		}
	}
	if len(messages) > 0 {
		rows, err := q.Query(ctx, `
			SELECT m.id,
			  COALESCE((SELECT array_agg(l.service_case_id::text) FROM service_case_message_links l WHERE l.tenant_id = m.tenant_id AND l.message_id = m.id), '{}'),
			  COALESCE((SELECT array_agg(o.status) FROM group_reply_obligations o WHERE o.tenant_id = m.tenant_id AND o.origin_message_id = m.id), '{}')
			FROM messages m WHERE m.tenant_id = $1 AND m.conversation_id = $2 AND m.id = ANY($3)`, tenant, conversation, messages)
		if err != nil {
			return snap, err
		}
		for rows.Next() {
			var id uuid.UUID
			var links, obl []string
			if err := rows.Scan(&id, &links, &obl); err != nil {
				rows.Close()
				return snap, err
			}
			snap.Messages[id] = domain.MessageState(links, obl)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return snap, err
		}
	}
	return snap, nil
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------- writing

// Commit writes the suggestions and moves the watermark in ONE transaction, under a lock on the watermark: a run whose reading is no longer the group's current one (another run
// advanced it) is STALE and everything it brings is stored `superseded`; a suggestion whose target changed since the model read it (a person decided meanwhile) is stored `superseded`
// too. Nothing a person decided is ever touched here: this method only inserts suggestions and moves the watermark forward.
func (s *CopilotStore) Commit(ctx context.Context, cm application.CopilotCommit) (application.CopilotCommitResult, error) {
	var res application.CopilotCommitResult
	err := s.inTenant(ctx, cm.Job.TenantID, func(c context.Context) error {
		q := s.q(c)
		t, conv := cm.Job.TenantID, cm.Job.ConversationID
		// the world may have changed while the model answered: the switch or the group's AI consent went OFF -> write nothing
		var on, groupOK bool
		if err := q.QueryRow(c, `SELECT COALESCE((SELECT e.enabled FROM tenant_entitlements e WHERE e.tenant_id = $1 AND e.capability = 'group_copilot_subjects'), false)`, t).Scan(&on); err != nil {
			return err
		}
		err := q.QueryRow(c, `SELECT g.enabled AND g.ai_enabled FROM conversations c JOIN wa_groups g ON g.tenant_id = c.tenant_id AND g.id = c.wa_group_id WHERE c.tenant_id = $1 AND c.id = $2`, t, conv).Scan(&groupOK)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !on || !groupOK {
			return application.ErrCopilotAborted
		}
		// the runs of one group are serialized by the queue (one running job per group) and, here, by a lock on its watermark row
		var curID uuid.UUID
		var curAt time.Time
		var hasCur bool
		err = q.QueryRow(c, `SELECT last_message_id, last_message_at FROM group_copilot_watermarks WHERE tenant_id = $1 AND conversation_id = $2 FOR UPDATE`, t, conv).Scan(&curID, &curAt)
		switch {
		case err == nil:
			hasCur = true
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return err
		}
		stale := false
		switch {
		case cm.Watermark == nil:
			stale = hasCur // the run read the group from its start, and somebody advanced it since
		default:
			stale = !hasCur || curID != cm.Watermark.MessageID
		}
		res.Stale = stale
		// the state NOW of every target the model could have cited
		var cases, msgs []uuid.UUID
		for id := range cm.Snapshot.Cases {
			cases = append(cases, id)
		}
		for id := range cm.Snapshot.Messages {
			msgs = append(msgs, id)
		}
		now, err := snapshot(c, q, t, conv, cases, msgs)
		if err != nil {
			return err
		}
		for _, sg := range cm.Suggestions {
			// the server re-checks that every cited id is a message of THIS conversation and that the subject is one of it (the database refuses anything else)
			valid, err := evidenceValid(c, q, t, conv, sg.Suggestion)
			if err != nil {
				return err
			}
			if !valid {
				res.DroppedEvidence++
				continue
			}
			status, reason := "proposed", (*string)(nil)
			switch {
			case stale:
				r := "stale_watermark"
				status, reason = "superseded", &r
			case now.HashFor(sg.Suggestion) != sg.StateHash:
				r := "state_changed"
				status, reason = "superseded", &r
			}
			tag, err := q.Exec(c, `
				INSERT INTO group_copilot_suggestions (tenant_id, conversation_id, kind, status, service_case_id, external_ticket_id, title, body, evidence_message_ids, confidence,
				  based_on_state_hash, watermark_message_id, fingerprint, prompt_version, provider, model, superseded_reason)
				VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),$9,$10,$11,$12,$13,$14,$15,$16,$17)
				ON CONFLICT (tenant_id, conversation_id, watermark_message_id, fingerprint) DO NOTHING`,
				t, conv, string(sg.Kind), status, sg.CaseID, sg.ExternalTicketID, sg.Title, sg.Text, sg.Evidence, sg.Confidence, sg.StateHash, cm.LastID, sg.Fingerprint,
				domain.CopilotPromptVersion, cm.Provider, cm.Model, reason)
			if err != nil {
				return err
			}
			switch {
			case tag.RowsAffected() == 0:
				res.Duplicates++
			case status == "proposed":
				res.Proposed++
			case *reason == "stale_watermark":
				res.SupersededStale++
			default:
				res.SupersededState++
			}
		}
		if stale {
			return nil // another run owns the watermark: it only moves forward, never by a late answer
		}
		// the watermark only moves forward: a run that read nothing but late messages (created_at behind it) leaves it where it is and only grows the analyzed set
		if _, err := q.Exec(c, `
			INSERT INTO group_copilot_watermarks AS w (tenant_id, conversation_id, last_message_id, last_message_at) VALUES ($1,$2,$3,$4)
			ON CONFLICT (tenant_id, conversation_id) DO UPDATE SET
			  last_message_id = CASE WHEN (EXCLUDED.last_message_at, EXCLUDED.last_message_id) > (w.last_message_at, w.last_message_id) THEN EXCLUDED.last_message_id ELSE w.last_message_id END,
			  last_message_at = CASE WHEN (EXCLUDED.last_message_at, EXCLUDED.last_message_id) > (w.last_message_at, w.last_message_id) THEN EXCLUDED.last_message_at ELSE w.last_message_at END,
			  updated_at = now()`, t, conv, cm.LastID, cm.LastAt); err != nil {
			return err
		}
		// the ids analyzed inside the overlap window behind the (new) watermark: the ones already in the set plus this run's, newest first, at most copilotAnalyzedCap; past the cap the
		// window starts after the oldest kept one (analyzed_floor), so a message of the set is never read as new
		if _, err := q.Exec(c, fmt.Sprintf(`
			WITH cand AS (
			  SELECT m.id, m.created_at, row_number() OVER (ORDER BY m.created_at DESC, m.id DESC) AS rn
			  FROM group_copilot_watermarks w0 JOIN messages m ON m.tenant_id = w0.tenant_id AND m.conversation_id = w0.conversation_id
			  WHERE w0.tenant_id = $1 AND w0.conversation_id = $2 AND `+copilotVisibleMessage+`
			    AND m.created_at > GREATEST(w0.last_message_at - %[1]s, COALESCE(w0.analyzed_floor, '-infinity'::timestamptz)) AND (m.created_at, m.id) <= (w0.last_message_at, w0.last_message_id)
			    AND (m.id = ANY($3::uuid[]) OR w0.analyzed_ids @> to_jsonb(m.id::text)))
			UPDATE group_copilot_watermarks w SET
			  analyzed_ids = COALESCE((SELECT jsonb_agg(c.id::text ORDER BY c.rn) FROM cand c WHERE c.rn <= %[2]d), '[]'::jsonb),
			  -- the floor only moves forward: once ids were dropped from the set, the messages behind it stay out of the window for good
			  analyzed_floor = CASE WHEN EXISTS (SELECT 1 FROM cand WHERE rn > %[2]d) THEN (SELECT c.created_at FROM cand c WHERE c.rn = %[2]d) ELSE w.analyzed_floor END
			WHERE w.tenant_id = $1 AND w.conversation_id = $2`, copilotOverlap, copilotAnalyzedCap), t, conv, cm.Analyzed); err != nil {
			return err
		}
		// more messages are waiting behind this batch (newer than the watermark, or late and not analyzed yet): the group gets its (single) pending job again, due at once
		const behind = `EXISTS (SELECT 1 FROM group_copilot_watermarks w WHERE w.tenant_id = m.tenant_id AND w.conversation_id = m.conversation_id AND (
		    (m.created_at, m.id) > (w.last_message_at, w.last_message_id)
		    OR (m.created_at > GREATEST(w.last_message_at - ` + copilotOverlap + `, COALESCE(w.analyzed_floor, '-infinity'::timestamptz)) AND NOT (w.analyzed_ids @> to_jsonb(m.id::text)))))`
		var more bool
		if err := q.QueryRow(c, `SELECT EXISTS (SELECT 1 FROM messages m WHERE `+copilotVisibleMessage+` AND `+behind+`)`, t, conv).Scan(&more); err != nil {
			return err
		}
		if more {
			tag, err := q.Exec(c, `
				INSERT INTO group_copilot_jobs AS j (tenant_id, conversation_id, first_message_at, last_message_at, last_message_id)
				SELECT $1::uuid, $2::uuid, min(m.created_at), max(m.created_at), (array_agg(m.id ORDER BY m.created_at DESC, m.id DESC))[1]
				FROM messages m WHERE `+copilotVisibleMessage+` AND m.direction = 'inbound' AND `+behind+` HAVING count(*) > 0
				ON CONFLICT (tenant_id, conversation_id) WHERE state = 'pending' DO UPDATE SET
				  first_message_at = LEAST(j.first_message_at, EXCLUDED.first_message_at), last_message_at = GREATEST(j.last_message_at, EXCLUDED.last_message_at),
				  last_message_id = CASE WHEN EXCLUDED.last_message_at >= j.last_message_at THEN EXCLUDED.last_message_id ELSE j.last_message_id END`, t, conv)
			if err != nil {
				return err
			}
			res.Requeued = tag.RowsAffected() > 0
		}
		return nil
	})
	return res, err
}

// evidenceValid: every cited message belongs to the conversation (and is not a private note) and the subject, when there is one, is tied to it.
func evidenceValid(ctx context.Context, q platformdb.Querier, tenant, conversation uuid.UUID, sg domain.Suggestion) (bool, error) {
	var n int
	if err := q.QueryRow(ctx, `SELECT count(*) FROM messages m WHERE m.tenant_id = $1 AND m.conversation_id = $2 AND NOT m.private AND m.id = ANY($3)`, tenant, conversation, sg.Evidence).Scan(&n); err != nil {
		return false, err
	}
	if n != len(sg.Evidence) {
		return false, nil
	}
	if sg.CaseID != nil {
		var ok bool
		if err := q.QueryRow(ctx, `SELECT service_case_in_conversation($1, $2, $3)`, tenant, *sg.CaseID, conversation).Scan(&ok); err != nil {
			return false, err
		}
		return ok, nil
	}
	return true, nil
}
