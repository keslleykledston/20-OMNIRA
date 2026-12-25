package adapters

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/hub/domain"
	"github.com/omnira/omnira/internal/hub/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

var _ ports.HubRepository = (*PostgresHubRepository)(nil)

type PostgresHubRepository struct {
	pool *pgxpool.Pool
}

func NewPostgresHubRepository(pool *pgxpool.Pool) *PostgresHubRepository {
	return &PostgresHubRepository{pool: pool}
}

// ============ ServiceHub ============

func (r *PostgresHubRepository) GetServiceHubByID(ctx context.Context, hubID uuid.UUID) (*domain.ServiceHub, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	var hub domain.ServiceHub
	err := q.QueryRow(ctx,
		`SELECT id, name, description, status, created_at, updated_at
		 FROM service_hubs WHERE id = $1`,
		hubID,
	).Scan(&hub.ID, &hub.Name, &hub.Description, &hub.Status, &hub.CreatedAt, &hub.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &hub, nil
}

func (r *PostgresHubRepository) CreateServiceHub(ctx context.Context, hub *domain.ServiceHub) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`INSERT INTO service_hubs (id, name, description, status, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		hub.ID, hub.Name, hub.Description, hub.Status, hub.CreatedAt, hub.UpdatedAt,
	)
	return err
}

// ============ HubMembership ============

func (r *PostgresHubRepository) GetHubMembership(ctx context.Context, hubID, userID uuid.UUID) (*domain.HubMembership, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	var m domain.HubMembership
	err := q.QueryRow(ctx,
		`SELECT id, hub_id, user_id, role_id, created_at, updated_at
		 FROM hub_memberships WHERE hub_id = $1 AND user_id = $2`,
		hubID, userID,
	).Scan(&m.ID, &m.HubID, &m.UserID, &m.RoleID, &m.CreatedAt, &m.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

func (r *PostgresHubRepository) ListHubMemberships(ctx context.Context, hubID uuid.UUID) ([]*domain.HubMembership, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	rows, err := q.Query(ctx,
		`SELECT id, hub_id, user_id, role_id, created_at, updated_at
		 FROM hub_memberships WHERE hub_id = $1 ORDER BY created_at DESC`,
		hubID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var memberships []*domain.HubMembership
	for rows.Next() {
		var m domain.HubMembership
		if err := rows.Scan(&m.ID, &m.HubID, &m.UserID, &m.RoleID, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		memberships = append(memberships, &m)
	}
	return memberships, rows.Err()
}

func (r *PostgresHubRepository) CreateHubMembership(ctx context.Context, membership *domain.HubMembership) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`INSERT INTO hub_memberships (id, hub_id, user_id, role_id, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		membership.ID, membership.HubID, membership.UserID, membership.RoleID,
		membership.CreatedAt, membership.UpdatedAt,
	)
	return err
}

// ============ ServiceContract ============

func (r *PostgresHubRepository) GetActiveServiceContract(ctx context.Context, hubID, tenantID uuid.UUID) (*domain.ServiceContract, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	var c domain.ServiceContract
	err := q.QueryRow(ctx,
		`SELECT id, hub_id, tenant_id, status, valid_from, valid_until, service_scope, created_at, updated_at
		 FROM hub_tenant_service_contracts
		 WHERE hub_id = $1 AND tenant_id = $2 AND status = 'active'`,
		hubID, tenantID,
	).Scan(&c.ID, &c.HubID, &c.TenantID, &c.Status, &c.ValidFrom, &c.ValidUntil, &c.ServiceScope, &c.CreatedAt, &c.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *PostgresHubRepository) GetServiceContract(ctx context.Context, contractID uuid.UUID) (*domain.ServiceContract, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	var c domain.ServiceContract
	err := q.QueryRow(ctx,
		`SELECT id, hub_id, tenant_id, status, valid_from, valid_until, service_scope, created_at, updated_at
		 FROM hub_tenant_service_contracts WHERE id = $1`,
		contractID,
	).Scan(&c.ID, &c.HubID, &c.TenantID, &c.Status, &c.ValidFrom, &c.ValidUntil, &c.ServiceScope, &c.CreatedAt, &c.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *PostgresHubRepository) ListServiceContractsByHub(ctx context.Context, hubID uuid.UUID) ([]*domain.ServiceContract, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	rows, err := q.Query(ctx,
		`SELECT id, hub_id, tenant_id, status, valid_from, valid_until, service_scope, created_at, updated_at
		 FROM hub_tenant_service_contracts WHERE hub_id = $1 ORDER BY created_at DESC`,
		hubID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var contracts []*domain.ServiceContract
	for rows.Next() {
		var c domain.ServiceContract
		if err := rows.Scan(&c.ID, &c.HubID, &c.TenantID, &c.Status, &c.ValidFrom, &c.ValidUntil, &c.ServiceScope, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		contracts = append(contracts, &c)
	}
	return contracts, rows.Err()
}

func (r *PostgresHubRepository) ListServiceContractsByTenant(ctx context.Context, tenantID uuid.UUID) ([]*domain.ServiceContract, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	rows, err := q.Query(ctx,
		`SELECT id, hub_id, tenant_id, status, valid_from, valid_until, service_scope, created_at, updated_at
		 FROM hub_tenant_service_contracts WHERE tenant_id = $1 ORDER BY created_at DESC`,
		tenantID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var contracts []*domain.ServiceContract
	for rows.Next() {
		var c domain.ServiceContract
		if err := rows.Scan(&c.ID, &c.HubID, &c.TenantID, &c.Status, &c.ValidFrom, &c.ValidUntil, &c.ServiceScope, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		contracts = append(contracts, &c)
	}
	return contracts, rows.Err()
}

func (r *PostgresHubRepository) CreateServiceContract(ctx context.Context, contract *domain.ServiceContract) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`INSERT INTO hub_tenant_service_contracts (id, hub_id, tenant_id, status, valid_from, valid_until, service_scope, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		contract.ID, contract.HubID, contract.TenantID, contract.Status,
		contract.ValidFrom, contract.ValidUntil, contract.ServiceScope,
		contract.CreatedAt, contract.UpdatedAt,
	)
	return err
}

func (r *PostgresHubRepository) UpdateServiceContractStatus(ctx context.Context, contractID uuid.UUID, status string) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`UPDATE hub_tenant_service_contracts SET status = $1, updated_at = now() WHERE id = $2`,
		status, contractID,
	)
	return err
}

// ============ EffectiveAccessGrant ============

func (r *PostgresHubRepository) GetEffectiveGrant(ctx context.Context, hubID, userID, tenantID uuid.UUID) (*domain.EffectiveAccessGrant, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	var g domain.EffectiveAccessGrant
	err := q.QueryRow(ctx,
		`SELECT id, hub_id, user_id, tenant_id, service_contract_id, work_pool_id, can_reply, status, valid_from, valid_until, grant_version, created_at, updated_at
		 FROM effective_access_grants
		 WHERE hub_id = $1 AND user_id = $2 AND tenant_id = $3 AND status = 'active'`,
		hubID, userID, tenantID,
	).Scan(&g.ID, &g.HubID, &g.UserID, &g.TenantID, &g.ServiceContractID, &g.WorkPoolID, &g.CanReply,
		&g.Status, &g.ValidFrom, &g.ValidUntil, &g.GrantVersion, &g.CreatedAt, &g.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (r *PostgresHubRepository) ListEffectiveGrantsForUser(ctx context.Context, hubID, userID uuid.UUID) ([]*domain.EffectiveAccessGrant, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	rows, err := q.Query(ctx,
		`SELECT id, hub_id, user_id, tenant_id, service_contract_id, work_pool_id, can_reply, status, valid_from, valid_until, grant_version, created_at, updated_at
		 FROM effective_access_grants
		 WHERE hub_id = $1 AND user_id = $2 AND status = 'active'
		 ORDER BY created_at DESC`,
		hubID, userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var grants []*domain.EffectiveAccessGrant
	for rows.Next() {
		var g domain.EffectiveAccessGrant
		if err := rows.Scan(&g.ID, &g.HubID, &g.UserID, &g.TenantID, &g.ServiceContractID, &g.WorkPoolID, &g.CanReply,
			&g.Status, &g.ValidFrom, &g.ValidUntil, &g.GrantVersion, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		grants = append(grants, &g)
	}
	return grants, rows.Err()
}

func (r *PostgresHubRepository) ListEffectiveGrantsForTenant(ctx context.Context, hubID, tenantID uuid.UUID) ([]*domain.EffectiveAccessGrant, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	rows, err := q.Query(ctx,
		`SELECT id, hub_id, user_id, tenant_id, service_contract_id, work_pool_id, can_reply, status, valid_from, valid_until, grant_version, created_at, updated_at
		 FROM effective_access_grants
		 WHERE hub_id = $1 AND tenant_id = $2 AND status = 'active'
		 ORDER BY created_at DESC`,
		hubID, tenantID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var grants []*domain.EffectiveAccessGrant
	for rows.Next() {
		var g domain.EffectiveAccessGrant
		if err := rows.Scan(&g.ID, &g.HubID, &g.UserID, &g.TenantID, &g.ServiceContractID, &g.WorkPoolID, &g.CanReply,
			&g.Status, &g.ValidFrom, &g.ValidUntil, &g.GrantVersion, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		grants = append(grants, &g)
	}
	return grants, rows.Err()
}

func (r *PostgresHubRepository) CreateEffectiveGrant(ctx context.Context, grant *domain.EffectiveAccessGrant) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`INSERT INTO effective_access_grants (id, hub_id, user_id, tenant_id, service_contract_id, work_pool_id, can_reply, status, valid_from, valid_until, grant_version, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		grant.ID, grant.HubID, grant.UserID, grant.TenantID, grant.ServiceContractID, grant.WorkPoolID, grant.CanReply,
		grant.Status, grant.ValidFrom, grant.ValidUntil, grant.GrantVersion, grant.CreatedAt, grant.UpdatedAt,
	)
	return err
}

func (r *PostgresHubRepository) InvalidateGrantsForContract(ctx context.Context, contractID uuid.UUID) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`UPDATE effective_access_grants SET status = 'revoked', updated_at = now()
		 WHERE service_contract_id = $1`,
		contractID,
	)
	return err
}

// ============ HubInboxItem ============

func (r *PostgresHubRepository) GetHubInboxItem(ctx context.Context, hubID, tenantID, conversationID uuid.UUID) (*domain.HubInboxItem, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	var i domain.HubInboxItem
	err := q.QueryRow(ctx,
		`SELECT id, hub_id, tenant_id, conversation_id, queue_id, assigned_user_id, customer_name, channel, status, priority, sla_due_at, last_activity_at, unread_count, metadata_json, version, created_at, updated_at
		 FROM hub_inbox_items
		 WHERE hub_id = $1 AND tenant_id = $2 AND conversation_id = $3`,
		hubID, tenantID, conversationID,
	).Scan(&i.ID, &i.HubID, &i.TenantID, &i.ConversationID, &i.QueueID, &i.AssignedUserID,
		&i.CustomerName, &i.Channel, &i.Status, &i.Priority, &i.SLADueAt, &i.LastActivityAt,
		&i.UnreadCount, &i.MetadataJSON, &i.Version, &i.CreatedAt, &i.UpdatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &i, nil
}

// liveInbox is the Hub inbox as the screen's tabs need it: the projection row with WHO HOLDS the conversation and whether it is FINALIZED read from the conversation itself.
// The projector reconciles every minute, so after "Assumir" or "Finalizar" the projected row would still say "pending" and the person would not find
// the attendance in "Minhas" (or the history) until the next run. The queue is read live too, so that the list and the opening of an item (which authorizes
// by the queue) agree with the queue RLS really applies. The join adds nothing to what the caller may read: the RLS policy of hub_inbox_items already
// requires the parent conversation to be readable under the caller's own session. Every other column stays the projection's.
const liveInbox = `(SELECT i.id, i.hub_id, i.tenant_id, i.conversation_id,
		CASE WHEN c.id IS NULL THEN i.queue_id ELSE c.queue_id END AS queue_id,
		CASE WHEN c.id IS NULL THEN i.assigned_user_id ELSE c.assigned_to_user_id END AS assigned_user_id,
		i.customer_name, i.channel,
		CASE WHEN c.id IS NULL THEN i.status ELSE c.status END AS status,
		i.priority, i.sla_due_at, i.last_activity_at, i.unread_count, i.metadata_json, i.version, i.created_at, i.updated_at,
		c.conversation_kind AS conversation_kind
	FROM hub_inbox_items i LEFT JOIN conversations c ON c.tenant_id = i.tenant_id AND c.id = i.conversation_id)`

// inboxColumns is NULL-safe: the table declares DEFAULTs but not NOT NULL on the descriptive columns.
const inboxColumns = `id, hub_id, tenant_id, conversation_id, queue_id, assigned_user_id,
	COALESCE(customer_name, ''), COALESCE(channel, ''), COALESCE(status, 'open'), COALESCE(priority, 'normal'),
	sla_due_at, last_activity_at, COALESCE(unread_count, 0), metadata_json, version, created_at, updated_at`

func scanInboxItem(row pgx.Row) (*domain.HubInboxItem, error) {
	var i domain.HubInboxItem
	if err := row.Scan(&i.ID, &i.HubID, &i.TenantID, &i.ConversationID, &i.QueueID, &i.AssignedUserID,
		&i.CustomerName, &i.Channel, &i.Status, &i.Priority, &i.SLADueAt, &i.LastActivityAt,
		&i.UnreadCount, &i.MetadataJSON, &i.Version, &i.CreatedAt, &i.UpdatedAt); err != nil {
		return nil, err
	}
	return &i, nil
}

// ErrInvalidCursor is returned for a cursor the server did not issue.
var ErrInvalidCursor = errors.New("invalid cursor")

func encodeInboxCursor(activityAt time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(activityAt.UTC().Format(time.RFC3339Nano) + "|" + id.String()))
}

func decodeInboxCursor(cursor string) (time.Time, uuid.UUID, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrInvalidCursor
	}
	ts, idText, ok := strings.Cut(string(raw), "|")
	if !ok {
		return time.Time{}, uuid.Nil, ErrInvalidCursor
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrInvalidCursor
	}
	id, err := uuid.Parse(idText)
	if err != nil {
		return time.Time{}, uuid.Nil, ErrInvalidCursor
	}
	return t, id, nil
}

// ListHubInboxItems pages the hub's inbox by most recent activity with keyset pagination on (last_activity_at, id).
// It runs inside the caller's database session, so RLS (not this query) decides which tenants' rows exist
// for the caller; the hub_id filter only narrows within that.
func (r *PostgresHubRepository) ListHubInboxItems(ctx context.Context, hubID uuid.UUID, f ports.InboxFilter, limit int, cursor string) ([]*domain.HubInboxItem, string, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	query := `SELECT ` + inboxColumns + ` FROM ` + liveInbox + ` li WHERE hub_id = $1`
	args := []interface{}{hubID}
	// Tenants NARROWS what RLS already shows (a screen filter: "these companies only"). It can never widen it: rows the
	// caller may not read are filtered out before this predicate is ever evaluated.
	if len(f.Tenants) > 0 {
		args = append(args, f.Tenants)
		query += fmt.Sprintf(` AND tenant_id = ANY($%d::uuid[])`, len(args))
	}
	// C2: with the views (all | group) the "not finalized" test spares a group of a company with inbox_group_views AND group_lifecycle_policy ON: a group has no session to
	// finalize, so one an older version left `closed` would otherwise never be listed again. Everything else is as before.
	notClosed := `COALESCE(status, 'open') <> 'closed'`
	if f.View == "all" || f.View == "group" {
		notClosed = `(COALESCE(status, 'open') <> 'closed' OR ` + hubLegacyClosedGroupSQL("li") + `)`
	}
	switch f.Segment {
	case ports.SegmentAll:
	case ports.SegmentOpen:
		query += ` AND ` + notClosed
	case ports.SegmentWaiting:
		query += ` AND ` + notClosed + ` AND assigned_user_id IS NULL`
	case ports.SegmentMine:
		args = append(args, f.Actor)
		query += fmt.Sprintf(` AND `+notClosed+` AND assigned_user_id = $%d`, len(args))
	case ports.SegmentClosed:
		query += ` AND status = 'closed'`
	default:
		return nil, "", ErrInvalidSegment
	}
	// F2 views (same semantics as the tenant inbox): only for the companies whose inbox_group_views switch is ON (inbox_group_views_enabled, migration 000252), the
	// others are listed as before. "all" keeps the individual conversations and the groups inside the window or with a known pendency (unread_count > 0: a customer
	// message with no operator reply since); "group" lists every group; "private" none. The projected last_activity_at is the last valid message (private notes
	// excluded, ADR-0053), like the tenant list.
	switch f.View {
	case "":
	case "all":
		args = append(args, f.GroupCutoff, f.Actor)
		cut, actor := len(args)-1, len(args)
		// F3: the reasons that keep an OLD group in Todos, per company (the same rule as the tenant inbox, groupPendingExceptionSQL): the caller has messages UNREAD (their own
		// read cursor; none yet = from the window cutoff on), or a reply obligation is OPEN; with the company's group_reply_obligations switch OFF the projected "customer wrote
		// last" (unread_count > 0) is also a reason, with it ON that last one is dropped (the answer owed is the obligation a person marked).
		query += fmt.Sprintf(` AND (conversation_kind IS DISTINCT FROM 'group' OR NOT inbox_group_views_enabled(tenant_id) OR COALESCE(last_activity_at, created_at) >= $%[1]d
			OR (NOT group_reply_obligations_enabled(tenant_id) AND COALESCE(unread_count, 0) > 0)
			OR (group_reply_obligations_enabled(tenant_id) AND EXISTS (SELECT 1 FROM group_reply_obligations o WHERE o.tenant_id = li.tenant_id AND o.conversation_id = li.conversation_id AND o.status = 'open'))
			OR group_open_subject_pending(li.tenant_id, li.conversation_id) -- C3 (D7): a subject open or investigating and not classified; false unless group_case_subjects is ON
			OR `+hubUnreadSQL("li", cut, actor)+`)`, cut)
	case "private":
		query += ` AND (conversation_kind IS DISTINCT FROM 'group' OR NOT inbox_group_views_enabled(tenant_id))`
	case "group":
		query += ` AND (conversation_kind = 'group' OR NOT inbox_group_views_enabled(tenant_id))`
	default:
		return nil, "", ErrInvalidView
	}
	// The search is on the customer name only (the projection holds no phone number). The user's text is data: LIKE wildcards are escaped.
	if term := strings.TrimSpace(f.Query); term != "" {
		args = append(args, "%"+escapeLike(term)+"%")
		query += fmt.Sprintf(` AND customer_name ILIKE $%d`, len(args))
	}
	if cursor != "" {
		ts, id, err := decodeInboxCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		args = append(args, ts, id)
		query += fmt.Sprintf(` AND (last_activity_at, id) < ($%d, $%d)`, len(args)-1, len(args))
	}
	query += fmt.Sprintf(` ORDER BY last_activity_at DESC, id DESC LIMIT $%d`, len(args)+1)
	args = append(args, limit+1)

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	var items []*domain.HubInboxItem
	for rows.Next() {
		item, err := scanInboxItem(rows)
		if err != nil {
			return nil, "", err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}

	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		next = encodeInboxCursor(*last.LastActivityAt, last.ID)
	}
	return items, next, nil
}

// hubLegacyClosedGroupSQL: a group (alias = the live inbox row) of a company with inbox_group_views AND group_lifecycle_policy ON (C2; the tenant inbox's openStatusSQL).
func hubLegacyClosedGroupSQL(alias string) string {
	return fmt.Sprintf(`(%[1]s.conversation_kind = 'group' AND group_ops_flag(%[1]s.tenant_id, 'inbox_group_views') AND group_ops_flag(%[1]s.tenant_id, 'group_lifecycle_policy'))`, alias)
}

// hubUnreadSQL: the caller has at least one inbound message (not a private note) of the item's conversation after their own read cursor; with no cursor yet, from the FIXED
// instant the company turned inbox_group_views ON (C1; the window cutoff only when the company has none on record), inclusive. cut and actor are the bind parameter numbers
// of the fallback cutoff and of the caller.
func hubUnreadSQL(alias string, cut, actor int) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM messages um
		LEFT JOIN conversation_read_cursors rc ON rc.tenant_id = %[1]s.tenant_id AND rc.conversation_id = %[1]s.conversation_id AND rc.user_id = $%[3]d
		WHERE um.tenant_id = %[1]s.tenant_id AND um.conversation_id = %[1]s.conversation_id AND um.direction = 'inbound' AND NOT um.private
		  AND (um.created_at, um.id) > (COALESCE(rc.last_read_at, group_ops_flag_since(%[1]s.tenant_id, 'inbox_group_views'), $%[2]d::timestamptz), COALESCE(rc.last_read_message_id, '00000000-0000-0000-0000-000000000000'::uuid)))`, alias, cut, actor)
}

// ErrInvalidView is a `view` the API does not know (a 400).
var ErrInvalidView = errors.New("invalid inbox view")

// ErrInvalidSegment is a segment the API does not know (a 400, never a silent fallback to "everything").
var ErrInvalidSegment = errors.New("invalid inbox segment")

// escapeLike makes a user's text literal inside a LIKE pattern (backslash is the default LIKE escape character).
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// CountHubInboxSegments counts, under the caller's own session (so only rows RLS shows them), the items of each segment. The screen's
// company filter narrows it like it narrows the list; the segment and the search of the page do not.
func (r *PostgresHubRepository) CountHubInboxSegments(ctx context.Context, hubID uuid.UUID, onlyTenants []uuid.UUID, actor uuid.UUID, groupCutoff time.Time) (ports.InboxCounts, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	var c ports.InboxCounts
	err := q.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE COALESCE(status, 'open') <> 'closed'),
		       count(*) FILTER (WHERE COALESCE(status, 'open') <> 'closed' AND assigned_user_id IS NULL),
		       count(*) FILTER (WHERE COALESCE(status, 'open') <> 'closed' AND assigned_user_id = $3),
		       count(*) FILTER (WHERE status = 'closed')
		FROM `+liveInbox+` li
		WHERE hub_id = $1 AND (COALESCE(cardinality($2::uuid[]), 0) = 0 OR tenant_id = ANY($2::uuid[]))`,
		hubID, onlyTenants, actor).Scan(&c.Open, &c.Waiting, &c.Mine, &c.Closed)
	if err != nil {
		return c, err
	}
	err = q.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE unread), count(*) FILTER (WHERE oblig)
		FROM (SELECT `+hubUnreadSQL("li", 4, 3)+` AS unread,
		             (group_reply_obligations_enabled(li.tenant_id)
		              AND EXISTS (SELECT 1 FROM group_reply_obligations o WHERE o.tenant_id = li.tenant_id AND o.conversation_id = li.conversation_id AND o.status = 'open')) AS oblig
		      FROM `+liveInbox+` li
		      WHERE li.hub_id = $1 AND (COALESCE(cardinality($2::uuid[]), 0) = 0 OR li.tenant_id = ANY($2::uuid[]))
		        AND li.conversation_kind = 'group' AND (COALESCE(li.status, 'open') <> 'closed' OR `+hubLegacyClosedGroupSQL("li")+`) AND inbox_group_views_enabled(li.tenant_id)) t`,
		hubID, onlyTenants, actor, groupCutoff).Scan(&c.GroupsUnread, &c.GroupsWithOpenReplyObligation)
	return c, err
}

// GetHubInboxItemByID loads one item by its own id within a hub. The caller never supplies the tenant: it
// is read from this persisted row (and only visible if RLS lets the caller see the row).
func (r *PostgresHubRepository) GetHubInboxItemByID(ctx context.Context, hubID, itemID uuid.UUID) (*domain.HubInboxItem, error) {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	item, err := scanInboxItem(q.QueryRow(ctx, `SELECT `+inboxColumns+` FROM `+liveInbox+` li WHERE hub_id = $1 AND id = $2`, hubID, itemID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return item, err
}

func (r *PostgresHubRepository) UpsertHubInboxItem(ctx context.Context, item *domain.HubInboxItem) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`INSERT INTO hub_inbox_items (id, hub_id, tenant_id, conversation_id, queue_id, assigned_user_id, customer_name, channel, status, priority, sla_due_at, last_activity_at, unread_count, metadata_json, version, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		 ON CONFLICT (hub_id, tenant_id, conversation_id) DO UPDATE SET
		 queue_id=$5, assigned_user_id=$6, customer_name=$7, channel=$8, status=$9, priority=$10,
		 sla_due_at=$11, last_activity_at=$12, unread_count=$13, metadata_json=$14, version=$15, updated_at=$17`,
		item.ID, item.HubID, item.TenantID, item.ConversationID, item.QueueID, item.AssignedUserID,
		item.CustomerName, item.Channel, item.Status, item.Priority, item.SLADueAt, item.LastActivityAt,
		item.UnreadCount, item.MetadataJSON, item.Version, item.CreatedAt, item.UpdatedAt,
	)
	return err
}

func (r *PostgresHubRepository) DeleteHubInboxItem(ctx context.Context, hubID, tenantID, conversationID uuid.UUID) error {
	q := platformdb.QuerierFromContext(ctx, r.pool)
	_, err := q.Exec(ctx,
		`DELETE FROM hub_inbox_items WHERE hub_id = $1 AND tenant_id = $2 AND conversation_id = $3`,
		hubID, tenantID, conversationID,
	)
	return err
}

// ============ WorkPool, Skills, etc. (stub) ============

func (r *PostgresHubRepository) GetWorkPool(ctx context.Context, poolID uuid.UUID) (*domain.WorkPool, error) {
	return nil, errors.New("not yet implemented")
}

func (r *PostgresHubRepository) ListWorkPoolsByHub(ctx context.Context, hubID uuid.UUID) ([]*domain.WorkPool, error) {
	return nil, errors.New("not yet implemented")
}

func (r *PostgresHubRepository) CreateWorkPool(ctx context.Context, pool *domain.WorkPool) error {
	return errors.New("not yet implemented")
}

func (r *PostgresHubRepository) GetSkill(ctx context.Context, skillID uuid.UUID) (*domain.Skill, error) {
	return nil, errors.New("not yet implemented")
}

func (r *PostgresHubRepository) ListSkillsByHub(ctx context.Context, hubID uuid.UUID) ([]*domain.Skill, error) {
	return nil, errors.New("not yet implemented")
}

func (r *PostgresHubRepository) CreateSkill(ctx context.Context, skill *domain.Skill) error {
	return errors.New("not yet implemented")
}

func (r *PostgresHubRepository) GetAgentSkill(ctx context.Context, userID, skillID uuid.UUID) (*domain.AgentSkill, error) {
	return nil, errors.New("not yet implemented")
}

func (r *PostgresHubRepository) ListAgentSkills(ctx context.Context, userID uuid.UUID) ([]*domain.AgentSkill, error) {
	return nil, errors.New("not yet implemented")
}

func (r *PostgresHubRepository) CreateAgentSkill(ctx context.Context, agentSkill *domain.AgentSkill) error {
	return errors.New("not yet implemented")
}
