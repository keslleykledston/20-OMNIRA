package adapters

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	sectorsadapters "github.com/omnira/omnira/internal/sectors/adapters"
)

var _ application.SubjectStore = (*Store)(nil)

// SubjectsEnabled reads group_case_subjects through group_ops_flag (member, delegate or Hub reach alike).
func (s *Store) SubjectsEnabled(ctx context.Context, tenant uuid.UUID) (bool, error) {
	var on bool
	err := s.q(ctx).QueryRow(ctx, `SELECT group_ops_flag($1,'group_case_subjects')`, tenant).Scan(&on)
	return on, err
}

// CaseStatusInConversation: the occurrence exists for the caller (RLS: company, group guard, Hub grant) AND is tied to this conversation by its origin or a linked session.
func (s *Store) CaseStatusInConversation(ctx context.Context, tenant, conversation, caseID uuid.UUID) (string, error) {
	var status string
	err := s.q(ctx).QueryRow(ctx, `SELECT c.status FROM service_cases c WHERE c.tenant_id = $1 AND c.id = $3 AND service_case_in_conversation($1, $3, $2)`,
		tenant, conversation, caseID).Scan(&status)
	return status, mapErr(err)
}

// the occurrences tied to a conversation: by the origin session, by any linked session (a case can be referred to by several attendances) or DIRECTLY (a subject opened with no session, F8/B1)
const casesOfConversation = `c.id IN (
	SELECT l.case_id FROM service_case_sessions l JOIN service_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.session_id WHERE l.tenant_id = $1 AND s.conversation_id = $2
	UNION
	SELECT c2.id FROM service_cases c2 JOIN service_sessions s2 ON s2.tenant_id = c2.tenant_id AND s2.id = c2.origin_session_id WHERE c2.tenant_id = $1 AND s2.conversation_id = $2
	UNION
	SELECT c3.id FROM service_cases c3 WHERE c3.tenant_id = $1 AND c3.conversation_id = $2)`

const subjectColumns = `c.id, c.case_number, c.title, c.status, c.priority, c.classification, c.assigned_agent_id, c.assigned_team_id, c.opened_at, c.resolved_at, c.reopen_count, c.version,
	(SELECT count(*) FROM service_case_message_links l WHERE l.tenant_id = c.tenant_id AND l.service_case_id = c.id),
	(SELECT count(*) FROM group_reply_obligations o WHERE o.tenant_id = c.tenant_id AND o.service_case_id = c.id AND o.status = 'open'),
	(SELECT m.created_at FROM service_case_message_links l JOIN messages m ON m.tenant_id = l.tenant_id AND m.id = l.message_id
	  WHERE l.tenant_id = c.tenant_id AND l.service_case_id = c.id AND l.relation = 'origin'),
	(SELECT cv.queue_id FROM conversations cv WHERE cv.tenant_id = c.tenant_id AND cv.id = $2)`

func (s *Store) subjects(ctx context.Context, extra string, args ...any) ([]*domain.Subject, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT `+subjectColumns+` FROM service_cases c WHERE c.tenant_id = $1 AND `+casesOfConversation+extra, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*domain.Subject{}
	for rows.Next() {
		var sub domain.Subject
		if err := rows.Scan(&sub.ID, &sub.CaseNumber, &sub.Title, &sub.Status, &sub.Priority, &sub.Classification, &sub.AssignedAgentID, &sub.AssignedTeamID, &sub.OpenedAt,
			&sub.ResolvedAt, &sub.ReopenCount, &sub.Version, &sub.EvidenceCount, &sub.OpenObligations, &sub.OriginMessageAt, &sub.ConversationQ); err != nil {
			return nil, mapErr(err)
		}
		out = append(out, &sub)
	}
	return out, mapErr(rows.Err())
}

// ListSubjects: newest first. status working = open | investigating | waiting; all = every state; otherwise that state. caseID narrows to one occurrence.
func (s *Store) ListSubjects(ctx context.Context, tenant, conversation uuid.UUID, status string, caseID *uuid.UUID, limit int) ([]*domain.Subject, error) {
	return s.subjects(ctx, ` AND ($3 = 'all' OR ($3 = 'working' AND c.status IN ('open','investigating','waiting')) OR c.status = $3) AND ($4::uuid IS NULL OR c.id = $4)
		ORDER BY c.opened_at DESC, c.id DESC LIMIT $5`, tenant, conversation, status, caseID, limit)
}

// SubjectsOfMessage: the occurrences of this conversation the message is tied to.
func (s *Store) SubjectsOfMessage(ctx context.Context, tenant, conversation, message uuid.UUID) ([]*domain.Subject, error) {
	return s.subjects(ctx, ` AND EXISTS (SELECT 1 FROM service_case_message_links k WHERE k.tenant_id = c.tenant_id AND k.service_case_id = c.id AND k.message_id = $3)
		ORDER BY c.opened_at DESC, c.id DESC LIMIT 100`, tenant, conversation, message)
}

const evidenceSelect = `SELECT l.service_case_id, l.message_id, l.relation, l.created_by, l.created_at, m.created_at, m.direction
	FROM service_case_message_links l JOIN messages m ON m.tenant_id = l.tenant_id AND m.id = l.message_id`

func scanEvidence(row pgx.Row) (*domain.Evidence, error) {
	var e domain.Evidence
	var rel string
	if err := row.Scan(&e.CaseID, &e.MessageID, &rel, &e.CreatedByUserID, &e.CreatedAt, &e.MessageCreatedAt, &e.Direction); err != nil {
		return nil, err
	}
	e.Relation = domain.Relation(rel)
	return &e, nil
}

func (s *Store) ListEvidence(ctx context.Context, tenant, caseID uuid.UUID) ([]*domain.Evidence, error) {
	rows, err := s.q(ctx).Query(ctx, evidenceSelect+` WHERE l.tenant_id = $1 AND l.service_case_id = $2 ORDER BY m.created_at, l.message_id LIMIT 500`, tenant, caseID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*domain.Evidence{}
	for rows.Next() {
		e, err := scanEvidence(rows)
		if err != nil {
			return nil, mapErr(err)
		}
		out = append(out, e)
	}
	return out, mapErr(rows.Err())
}

// AddEvidence inserts the link or returns the one that stands (created=false, whatever its relation). A second message of ORIGIN is refused (409 invalid state).
func (s *Store) AddEvidence(ctx context.Context, tenant, caseID, message uuid.UUID, relation domain.Relation) (*domain.Evidence, bool, error) {
	tag, err := s.q(ctx).Exec(ctx, `INSERT INTO service_case_message_links (tenant_id, service_case_id, message_id, relation) VALUES ($1,$2,$3,$4)
		ON CONFLICT (tenant_id, service_case_id, message_id) DO NOTHING`, tenant, caseID, message, string(relation))
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" { // the one-origin index
			return nil, false, domain.ErrInvalidState
		}
		return nil, false, mapErr(err)
	}
	e, err := scanEvidence(s.q(ctx).QueryRow(ctx, evidenceSelect+` WHERE l.tenant_id = $1 AND l.service_case_id = $2 AND l.message_id = $3`, tenant, caseID, message))
	if err != nil {
		return nil, false, mapErr(err)
	}
	return e, tag.RowsAffected() == 1, nil
}

func (s *Store) RemoveEvidence(ctx context.Context, tenant, caseID, message uuid.UUID) error {
	tag, err := s.q(ctx).Exec(ctx, `DELETE FROM service_case_message_links WHERE tenant_id = $1 AND service_case_id = $2 AND message_id = $3 AND relation <> 'origin'`, tenant, caseID, message)
	if err != nil {
		return mapErr(err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var rel string
	err = s.q(ctx).QueryRow(ctx, `SELECT relation FROM service_case_message_links WHERE tenant_id = $1 AND service_case_id = $2 AND message_id = $3`, tenant, caseID, message).Scan(&rel)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return domain.ErrNotFound
	case err != nil:
		return mapErr(err)
	case rel == string(domain.RelationOrigin):
		return domain.ErrInvalidState
	}
	return domain.ErrForbidden // it stands and is not the origin: the policy refused the delete
}

// SLAPolicy: the demand target that applies to the queue, as the owner reads it for a caller who may use the switch (nil: no policy).
func (s *Store) SLAPolicy(ctx context.Context, tenant, queue uuid.UUID) (*domain.Policy, error) {
	var p domain.Policy
	err := s.q(ctx).QueryRow(ctx, `SELECT demand_seconds, risk_percent, counting FROM group_case_sla_policy($1, $2)`, tenant, queue).Scan(&p.Seconds, &p.RiskPercent, &p.Counting)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &p, mapErr(err)
}

// DueAfter reuses the calendar arithmetic of the queues (internal/sectors): business time on the queue's inherited calendar (queue, sector, tenant default), wall-clock otherwise.
// A caller that cannot read calendars (a Hub delegate) gets the same arithmetic on the calendar group_calendar_spec hands over for THIS conversation's queue (F8/B4); when
// even that answers nothing the SLA stays "calendar_unavailable".
func (s *Store) DueAfter(ctx context.Context, tenant, conversation, queue uuid.UUID, from time.Time, d time.Duration, business bool) (time.Time, error) {
	due, err := sectorsadapters.DueAfter(ctx, s.q(ctx), tenant, queue, from, d, business)
	if errors.Is(err, sectorsadapters.ErrNotFound) && business {
		due, err = sectorsadapters.DueAfterForGroup(ctx, s.q(ctx), tenant, conversation, queue, from, d, business)
	}
	if errors.Is(err, sectorsadapters.ErrNotFound) {
		return time.Time{}, application.ErrCalendarUnavailable
	}
	return due, err
}
