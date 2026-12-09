package adapters

import (
	"context"
	"errors"
	"fmt"
	"github.com/omnira/omnira/internal/conversationcontrol"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/attendance/domain"
	"github.com/omnira/omnira/internal/attendance/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// PostgresRepository runs every statement on the request's tenant-scoped transaction (RLS by membership) and always
// filters by the tenant of the TenantContext as well: defense in depth, never the only guard.
type PostgresRepository struct{ pool *pgxpool.Pool }

var _ ports.Repository = (*PostgresRepository)(nil)

func NewPostgresRepository(pool *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{pool: pool}
}

func (r *PostgresRepository) q(ctx context.Context) platformdb.Querier {
	return platformdb.QuerierFromContext(ctx, r.pool)
}

func tenantOf(ctx context.Context) (uuid.UUID, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return uuid.Nil, errors.New("attendance: tenant context required")
	}
	return tc.TenantID, nil
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	return err
}

func (r *PostgresRepository) LockConversation(ctx context.Context, id uuid.UUID) (*ports.ConversationFacts, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	f := &ports.ConversationFacts{}
	err = r.q(ctx).QueryRow(ctx, `
		SELECT id, contact_id, status, conversation_kind, assigned_to_user_id
		FROM conversations WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenant, id).
		Scan(&f.ID, &f.ContactID, &f.Status, &f.Kind, &f.AssignedTo)
	if err != nil {
		return nil, notFound(err)
	}
	return f, nil
}

func (r *PostgresRepository) ReadConversation(ctx context.Context, id uuid.UUID) (*ports.ConversationFacts, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	f := &ports.ConversationFacts{}
	err = r.q(ctx).QueryRow(ctx, `
		SELECT id, contact_id, status, conversation_kind, assigned_to_user_id
		FROM conversations WHERE tenant_id=$1 AND id=$2`, tenant, id).Scan(&f.ID, &f.ContactID, &f.Status, &f.Kind, &f.AssignedTo)
	if err != nil {
		return nil, notFound(err)
	}
	return f, nil
}

func (r *PostgresRepository) ContactOfConversation(ctx context.Context, id uuid.UUID) (uuid.UUID, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	var contact *uuid.UUID
	if err := r.q(ctx).QueryRow(ctx, `SELECT contact_id FROM conversations WHERE tenant_id=$1 AND id=$2`, tenant, id).Scan(&contact); err != nil {
		return uuid.Nil, notFound(err)
	}
	if contact == nil {
		return uuid.Nil, nil
	}
	return *contact, nil
}

const closureColumns = `id, tenant_id, conversation_id, contact_id, closed_by_user_id, source, reason, note, summary, summary_truth,
	local_tickets_closed, tickets_kept, created_at`

func scanClosure(row pgx.Row) (*domain.Closure, error) {
	c := &domain.Closure{}
	var contact *uuid.UUID // NULL for a group attendance (migration 000213): uuid.Nil in the domain
	if err := row.Scan(&c.ID, &c.TenantID, &c.ConversationID, &contact, &c.ClosedBy, &c.Source, &c.Reason, &c.Note, &c.Summary,
		&c.SummaryTruth, &c.LocalTicketsClosed, &c.TicketsKept, &c.CreatedAt); err != nil {
		return nil, err
	}
	if contact != nil {
		c.ContactID = *contact
	}
	return c, nil
}

func (r *PostgresRepository) ClosureByConversation(ctx context.Context, conversationID uuid.UUID) (*domain.Closure, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	c, err := scanClosure(r.q(ctx).QueryRow(ctx, `SELECT `+closureColumns+` FROM conversation_closures WHERE tenant_id=$1 AND conversation_id=$2`, tenant, conversationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

const followUpColumns = `id, tenant_id, contact_id, conversation_id, closure_id, kind, text, owner_user_id, due_at, status, truth,
	created_by_user_id, created_at, resolved_at, resolved_by_user_id, resolution_note`

func scanFollowUp(row pgx.Row) (*domain.FollowUp, error) {
	f := &domain.FollowUp{}
	if err := row.Scan(&f.ID, &f.TenantID, &f.ContactID, &f.ConversationID, &f.ClosureID, &f.Kind, &f.Text, &f.OwnerUserID, &f.DueAt, &f.Status,
		&f.Truth, &f.CreatedBy, &f.CreatedAt, &f.ResolvedAt, &f.ResolvedBy, &f.ResolutionNote); err != nil {
		return nil, err
	}
	return f, nil
}

func (r *PostgresRepository) followUps(ctx context.Context, where string, args ...any) ([]domain.FollowUp, error) {
	rows, err := r.q(ctx).Query(ctx, `SELECT `+followUpColumns+` FROM follow_up_items WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.FollowUp{}
	for rows.Next() {
		f, err := scanFollowUp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) FollowUpsOfClosure(ctx context.Context, closureID uuid.UUID) ([]domain.FollowUp, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	return r.followUps(ctx, `tenant_id=$1 AND closure_id=$2 ORDER BY created_at, id`, tenant, closureID)
}

func (r *PostgresRepository) IsActiveMember(ctx context.Context, userID uuid.UUID) (bool, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return false, err
	}
	var ok bool
	err = r.q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM memberships WHERE tenant_id=$1 AND user_id=$2 AND status='active')`, tenant, userID).Scan(&ok)
	return ok, err
}

func (r *PostgresRepository) CloseLocalTickets(ctx context.Context, conversationID uuid.UUID) (closed, kept int, err error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return 0, 0, err
	}
	// Only local tickets that belong to this conversation alone are closed. An ERP-linked ticket is authoritative there
	// (ADR-0013) and a topic-scoped one belongs to a subject that may cross conversations (ADR-0017): both are left, and counted.
	err = r.q(ctx).QueryRow(ctx, `
		WITH closed AS (
		  UPDATE tickets SET status='closed', closed_at=now(), updated_at=now()
		  WHERE tenant_id=$1 AND conversation_id=$2 AND status IN ('open','in_progress','waiting')
		    AND external_ticket_id IS NULL AND NOT topic_scoped
		  RETURNING 1)
		SELECT (SELECT count(*) FROM closed)::int,
		       (SELECT count(*) FROM tickets WHERE tenant_id=$1 AND conversation_id=$2 AND status IN ('open','in_progress','waiting')
		          AND (external_ticket_id IS NOT NULL OR topic_scoped))::int`, tenant, conversationID).Scan(&closed, &kept)
	return closed, kept, err
}

func (r *PostgresRepository) MarkClosed(ctx context.Context, conversationID uuid.UUID) error {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	tag, err := r.q(ctx).Exec(ctx, `
		UPDATE conversations SET status='closed', closed_at=now(), updated_at=now(), automation_mode='none'
		WHERE tenant_id=$1 AND id=$2 AND status='open'`, tenant, conversationID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("attendance: conversation %s was not open", conversationID)
	}
	// ADR-0048: a closed conversation does not stay held by an external application (the contact's next message starts a new one)
	if _, err := (conversationcontrol.Service{}).ReleaseOnClose(ctx, r.q(ctx), tenant, conversationID); err != nil {
		return err
	}
	return nil
}

func (r *PostgresRepository) InsertClosure(ctx context.Context, c *domain.Closure) error {
	var contact *uuid.UUID // a group attendance names no contact (uuid.Nil -> NULL; the database checks it is a group's, migration 000213)
	if c.ContactID != uuid.Nil {
		contact = &c.ContactID
	}
	_, err := r.q(ctx).Exec(ctx, `
		INSERT INTO conversation_closures (id, tenant_id, conversation_id, contact_id, closed_by_user_id, source, reason, note, summary,
		  summary_truth, local_tickets_closed, tickets_kept, created_at, closed_by_installation_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		c.ID, c.TenantID, c.ConversationID, contact, c.ClosedBy, c.Source, c.Reason, c.Note, c.Summary, c.SummaryTruth,
		c.LocalTicketsClosed, c.TicketsKept, c.CreatedAt, c.ClosedByInstallation)
	return err
}

func (r *PostgresRepository) InsertFollowUps(ctx context.Context, items []domain.FollowUp) error {
	for _, f := range items {
		if _, err := r.q(ctx).Exec(ctx, `
			INSERT INTO follow_up_items (id, tenant_id, contact_id, conversation_id, closure_id, kind, text, owner_user_id, due_at, status, truth,
			  created_by_user_id, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			f.ID, f.TenantID, f.ContactID, f.ConversationID, f.ClosureID, f.Kind, f.Text, f.OwnerUserID, f.DueAt, f.Status, f.Truth,
			f.CreatedBy, f.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}

// sectorScope returns the predicate that keeps a contact's history to the conversations the actor may see when the company's sector scope is on (ADR-0043 S3), with the
// argument it binds appended to args. Empty when the scope does not narrow this actor.
func (r *PostgresRepository) sectorScope(ctx context.Context, args []any, tenantCol, convCol string) (string, []any, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil {
		return "", args, err
	}
	restricted, err := tenancyadapters.SectorScopeRestricts(ctx, r.q(ctx), tc)
	if err != nil || !restricted {
		return "", args, err
	}
	args = append(args, tc.ActorID)
	return ` AND conversation_in_sector_scope(` + tenantCol + `, $` + strconv.Itoa(len(args)) + `, ` + convCol + `)`, args, nil
}

func (r *PostgresRepository) ListClosures(ctx context.Context, contactID uuid.UUID, limit int) ([]domain.Closure, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	args := []any{tenant, contactID, limit}
	scope, args, err := r.sectorScope(ctx, args, "tenant_id", "conversation_id")
	if err != nil {
		return nil, err
	}
	rows, err := r.q(ctx).Query(ctx, `SELECT `+closureColumns+` FROM conversation_closures WHERE tenant_id=$1 AND contact_id=$2`+scope+`
		ORDER BY created_at DESC, id LIMIT $3`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Closure{}
	for rows.Next() {
		c, err := scanClosure(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) ListFollowUps(ctx context.Context, contactID uuid.UUID, status domain.FollowUpStatus, limit int) ([]domain.FollowUp, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	args := []any{tenant, contactID, string(status), limit}
	scope, args, err := r.sectorScope(ctx, args, "tenant_id", "conversation_id")
	if err != nil {
		return nil, err
	}
	// overdue and dated items first, then the undated ones by recency
	return r.followUps(ctx, `tenant_id=$1 AND contact_id=$2 AND status=$3`+scope+` ORDER BY (due_at IS NULL), due_at, created_at DESC, id LIMIT $4`, args...)
}

func (r *PostgresRepository) LockFollowUp(ctx context.Context, id uuid.UUID) (*domain.FollowUp, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	// ADR-0043 S3: a follow-up of a conversation outside the person's reach is as good as missing (404), also here where the id comes from the URL
	args := []any{tenant, id}
	scope, args, err := r.sectorScope(ctx, args, "tenant_id", "conversation_id")
	if err != nil {
		return nil, err
	}
	f, err := scanFollowUp(r.q(ctx).QueryRow(ctx, `SELECT `+followUpColumns+` FROM follow_up_items WHERE tenant_id=$1 AND id=$2`+scope+` FOR UPDATE`, args...))
	if err != nil {
		return nil, notFound(err)
	}
	return f, nil
}

func (r *PostgresRepository) ResolveFollowUp(ctx context.Context, id uuid.UUID, status domain.FollowUpStatus, note string, by uuid.UUID) error {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	tag, err := r.q(ctx).Exec(ctx, `
		UPDATE follow_up_items SET status=$3, resolved_at=now(), resolved_by_user_id=$4, resolution_note=$5
		WHERE tenant_id=$1 AND id=$2 AND status='open'`, tenant, id, string(status), by, note)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return domain.ErrAlreadyHandled
	}
	return nil
}

// Authorizer answers from the role -> permission matrix by active membership (never by role name).
type Authorizer struct{ pool *pgxpool.Pool }

var _ ports.Authorizer = (*Authorizer)(nil)

func NewAuthorizer(pool *pgxpool.Pool) *Authorizer { return &Authorizer{pool: pool} }

func (a *Authorizer) Has(ctx context.Context, userID uuid.UUID, permission string) (bool, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return false, err
	}
	var ok bool
	err = platformdb.QuerierFromContext(ctx, a.pool).QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM memberships m JOIN role_permissions rp ON rp.role_id = m.role_id
		  WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.status='active' AND rp.permission_key=$3)`, tenant, userID, permission).Scan(&ok)
	return ok, err
}

// likeEscape makes user text literal inside an ILIKE pattern (the % and _ a person types are not wildcards).
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func (r *PostgresRepository) SearchContactMessages(ctx context.Context, contactID uuid.UUID, in domain.SearchInput) ([]domain.HistoryHit, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	args := []any{tenant, contactID, "%" + likeEscape(in.Query) + "%", in.ExcludeConversationID, in.ExcludeTopicID, in.Limit}
	scope, args, err := r.sectorScope(ctx, args, "m.tenant_id", "m.conversation_id")
	if err != nil {
		return nil, err
	}
	rows, err := r.q(ctx).Query(ctx, `
		SELECT m.created_at, m.direction, m.body, m.conversation_id
		FROM messages m
		JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id
		WHERE m.tenant_id = $1 AND c.contact_id = $2 AND m.message_type = 'text' AND NOT m.private AND m.body ILIKE $3 ESCAPE '\'
		  AND ($4::uuid IS NULL OR m.conversation_id <> $4)
		  AND ($5::uuid IS NULL OR NOT EXISTS (
		        SELECT 1 FROM message_topic_links l WHERE l.tenant_id = m.tenant_id AND l.message_id = m.id AND l.topic_thread_id = $5))`+scope+`
		ORDER BY m.created_at DESC, m.id
		LIMIT $6`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.HistoryHit{}
	for rows.Next() {
		var h domain.HistoryHit
		var direction, body string
		if err := rows.Scan(&h.At, &direction, &body, &h.ConversationID); err != nil {
			return nil, err
		}
		h.Role = "customer"
		if direction == "outbound" {
			h.Role = "agent"
		}
		h.Snippet = domain.Snippet(body, in.Query)
		out = append(out, h)
	}
	return out, rows.Err()
}
