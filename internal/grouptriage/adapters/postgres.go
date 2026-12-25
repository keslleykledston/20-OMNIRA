// Package adapters: PostgreSQL store and HTTP handlers of the group reply obligations (group-operations F3). Every query runs in the CALLER'S transaction
// (platformdb.QuerierFromContext), so RLS decides what exists for the caller: another company's rows, a group the caller may not read and a revoked grant all answer "not found".
package adapters

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/grouptriage/application"
	"github.com/omnira/omnira/internal/grouptriage/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
)

// Store is the PostgreSQL access of the obligations.
type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) q(ctx context.Context) platformdb.Querier {
	return platformdb.QuerierFromContext(ctx, s.pool)
}

const columns = `id, conversation_id, origin_message_id, service_case_id, topic_thread_id, status, note, assigned_user_id, created_by_user_id, closed_by_user_id, closed_at, reopen_count, version, created_at, updated_at`

func scan(row pgx.Row) (*domain.Obligation, error) {
	var o domain.Obligation
	var status string
	if err := row.Scan(&o.ID, &o.ConversationID, &o.OriginMessageID, &o.ServiceCaseID, &o.TopicThreadID, &status, &o.Note, &o.AssignedUserID, &o.CreatedByUserID, &o.ClosedByUserID,
		&o.ClosedAt, &o.ReopenCount, &o.Version, &o.CreatedAt, &o.UpdatedAt); err != nil {
		return nil, err
	}
	o.Status = domain.Status(status)
	return &o, nil
}

// mapErr turns the database's refusals into the domain's.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "42501": // row-level security: not allowed to write it
			return domain.ErrForbidden
		case "23514", "23503", "22P02": // trigger/check/foreign-key refusals: the request names something that is not valid for this obligation
			return domain.ErrInvalid
		}
	}
	return err
}

// Enabled reads group_reply_obligations through group_ops_flag (member, delegate or Hub reach alike).
func (s *Store) Enabled(ctx context.Context, tenant uuid.UUID) (bool, error) {
	var on bool
	err := s.q(ctx).QueryRow(ctx, `SELECT group_ops_flag($1,'group_reply_obligations')`, tenant).Scan(&on)
	return on, err
}

// HasPermission asks the database (member or delegated context).
func (s *Store) HasPermission(ctx context.Context, tenant, user uuid.UUID, key string) (bool, error) {
	return tenancyadapters.ActorHasPermission(ctx, s.q(ctx), tenant, user, key)
}

// IsGroup: the conversation as the caller may see it; ErrNotFound when it is not visible (another company, no group.read, revoked, unknown).
func (s *Store) IsGroup(ctx context.Context, tenant, conversation uuid.UUID) (bool, error) {
	var kind *string
	err := s.q(ctx).QueryRow(ctx, `SELECT conversation_kind FROM conversations WHERE tenant_id=$1 AND id=$2`, tenant, conversation).Scan(&kind)
	if err != nil {
		return false, mapErr(err)
	}
	return kind != nil && *kind == "group", nil
}

// MessageInConversation: the message exists in the conversation as the caller sees it (a private note never).
func (s *Store) MessageInConversation(ctx context.Context, tenant, conversation, message uuid.UUID) error {
	var ok bool
	return mapErr(s.q(ctx).QueryRow(ctx, `SELECT true FROM messages WHERE tenant_id=$1 AND conversation_id=$2 AND id=$3 AND NOT private`, tenant, conversation, message).Scan(&ok))
}

// ServiceCaseVisible / TopicVisible: the reference exists for the caller (RLS), so a reference to something the caller cannot read is refused like a missing one.
func (s *Store) ServiceCaseVisible(ctx context.Context, tenant, id uuid.UUID) error {
	var ok bool
	return mapErr(s.q(ctx).QueryRow(ctx, `SELECT true FROM service_cases WHERE tenant_id=$1 AND id=$2`, tenant, id).Scan(&ok))
}

func (s *Store) TopicVisible(ctx context.Context, tenant, id uuid.UUID) error {
	var ok bool
	return mapErr(s.q(ctx).QueryRow(ctx, `SELECT true FROM topic_threads WHERE tenant_id=$1 AND id=$2`, tenant, id).Scan(&ok))
}

// Create inserts an OPEN obligation, or returns the one already open for the same message (idempotent: created=false).
func (s *Store) Create(ctx context.Context, n application.NewObligation) (*domain.Obligation, bool, error) {
	o, err := scan(s.q(ctx).QueryRow(ctx, `
		INSERT INTO group_reply_obligations (tenant_id, conversation_id, origin_message_id, service_case_id, topic_thread_id, assigned_user_id, note)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (tenant_id, conversation_id, origin_message_id) WHERE status = 'open' AND origin_message_id IS NOT NULL DO NOTHING
		RETURNING `+columns, n.Tenant, n.Conversation, n.OriginMessage, n.ServiceCase, n.Topic, n.Assignee, n.Note))
	if err == nil {
		return o, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, mapErr(err)
	}
	o, err = scan(s.q(ctx).QueryRow(ctx, `SELECT `+columns+` FROM group_reply_obligations WHERE tenant_id=$1 AND conversation_id=$2 AND origin_message_id=$3 AND status='open'`, n.Tenant, n.Conversation, n.OriginMessage))
	return o, false, mapErr(err)
}

func (s *Store) Get(ctx context.Context, tenant, conversation, id uuid.UUID) (*domain.Obligation, error) {
	o, err := scan(s.q(ctx).QueryRow(ctx, `SELECT `+columns+` FROM group_reply_obligations WHERE tenant_id=$1 AND conversation_id=$2 AND id=$3`, tenant, conversation, id))
	return o, mapErr(err)
}

// List: newest first, at most 200; status "" or "all" = every state.
func (s *Store) List(ctx context.Context, tenant, conversation uuid.UUID, status string) ([]*domain.Obligation, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT `+columns+` FROM group_reply_obligations
		WHERE tenant_id=$1 AND conversation_id=$2 AND ($3 = '' OR $3 = 'all' OR status = $3) ORDER BY created_at DESC, id DESC LIMIT 200`, tenant, conversation, status)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*domain.Obligation{}
	for rows.Next() {
		o, err := scan(rows)
		if err != nil {
			return nil, mapErr(err)
		}
		out = append(out, o)
	}
	return out, mapErr(rows.Err())
}

// Transition moves the obligation to `to` when it is in one of `from` AND still at `version`. Zero rows: the row is read again to say why (not found / version conflict /
// invalid state). The note, when given, replaces the stored one (a resolution or dismissal reason).
func (s *Store) Transition(ctx context.Context, tenant, conversation, id uuid.UUID, version int, to domain.Status, from []domain.Status, note *string) (*domain.Obligation, error) {
	fromS := make([]string, len(from))
	for i, f := range from {
		fromS[i] = string(f)
	}
	o, err := scan(s.q(ctx).QueryRow(ctx, `
		UPDATE group_reply_obligations SET status=$5, note=COALESCE($7, note)
		WHERE tenant_id=$1 AND conversation_id=$2 AND id=$3 AND version=$4 AND status = ANY($6::text[])
		RETURNING `+columns, tenant, conversation, id, version, string(to), fromS, note))
	if err == nil {
		return o, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, mapErr(err)
	}
	return nil, s.whyNot(ctx, tenant, conversation, id, version)
}

// Update applies a Patch at `version`.
func (s *Store) Update(ctx context.Context, tenant, conversation, id uuid.UUID, version int, p domain.Patch) (*domain.Obligation, error) {
	o, err := scan(s.q(ctx).QueryRow(ctx, `
		UPDATE group_reply_obligations SET
		  service_case_id  = CASE WHEN $5  THEN $6  ELSE service_case_id  END,
		  topic_thread_id  = CASE WHEN $7  THEN $8  ELSE topic_thread_id  END,
		  assigned_user_id = CASE WHEN $9  THEN $10 ELSE assigned_user_id END,
		  note             = CASE WHEN $11 THEN $12 ELSE note             END
		WHERE tenant_id=$1 AND conversation_id=$2 AND id=$3 AND version=$4
		RETURNING `+columns, tenant, conversation, id, version,
		p.ServiceCaseSet, p.ServiceCaseID, p.TopicThreadSet, p.TopicThreadID, p.AssigneeSet, p.AssignedUserID, p.NoteSet, p.Note))
	if err == nil {
		return o, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, mapErr(err)
	}
	return nil, s.whyNot(ctx, tenant, conversation, id, version)
}

// whyNot explains an UPDATE that touched no row: the obligation is not visible (404), moved since the caller read it (409 version) or is in another state (409 state).
func (s *Store) whyNot(ctx context.Context, tenant, conversation, id uuid.UUID, version int) error {
	cur, err := s.Get(ctx, tenant, conversation, id)
	if err != nil {
		return err
	}
	if cur.Version != version {
		return domain.ErrVersionConflict
	}
	return domain.ErrInvalidState
}
