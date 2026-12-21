package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	"github.com/omnira/omnira/internal/messages/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// PostgresOutboundStore runs inside the request's tenant session (SET LOCAL +
// RLS); it never opens its own transaction.
type PostgresOutboundStore struct{ pool *pgxpool.Pool }

var _ ports.OutboundStore = (*PostgresOutboundStore)(nil)

func NewPostgresOutboundStore(pool *pgxpool.Pool) *PostgresOutboundStore {
	return &PostgresOutboundStore{pool: pool}
}

func tenantOf(ctx context.Context) (uuid.UUID, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return uuid.Nil, errors.New("messages: tenant context required")
	}
	return tc.TenantID, nil
}

func (s *PostgresOutboundStore) LoadSendContext(ctx context.Context, conversationID uuid.UUID) (*ports.SendContext, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	var (
		out   ports.SendContext
		ready *bool
		phone *string
		group *string
	)
	// A conversation with a contact, or a WhatsApp group's (ADR-0062 G2b, no contact: GroupChatID instead of a phone). An internal (staff)
	// conversation has neither and stays "not found" here, as before.
	err = platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		SELECT c.id, c.assigned_to_user_id, c.channel_connection_id,
		       (cc.status = 'active' AND cc.capabilities ? 'text'), ct.phone_e164, COALESCE(cc.provider,''),
		       (SELECT max(m.created_at) FROM messages m WHERE m.tenant_id = c.tenant_id AND m.conversation_id = c.id AND m.direction = 'inbound'),
		       (c.status = 'closed'), COALESCE(c.control_kind IN ('crm_application','crm_agent_verified'), false),
		       (c.wa_group_id IS NOT NULL), wg.provider_group_id
		FROM conversations c
		LEFT JOIN contacts ct ON ct.tenant_id = c.tenant_id AND ct.id = c.contact_id
		LEFT JOIN wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
		LEFT JOIN channel_connections cc ON cc.tenant_id = c.tenant_id AND cc.id = c.channel_connection_id
		WHERE c.tenant_id = $1 AND c.id = $2 AND (ct.id IS NOT NULL OR c.wa_group_id IS NOT NULL)`, tenantID, conversationID).
		Scan(&out.ConversationID, &out.AssignedTo, &out.ConnectionID, &ready, &phone, &out.Provider, &out.LastInboundAt, &out.Closed, &out.HeldExternally,
			&out.Group, &group)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("messages: load conversation: %w", err)
	}
	out.ConnectionReady = ready != nil && *ready
	if phone != nil && !out.Group {
		out.ToE164 = *phone
	}
	if group != nil && out.Group {
		out.GroupChatID = *group
	}
	return &out, nil
}

// MessageInConversation: is messageID a message of conversationID (under the caller's RLS)? Used to accept a quote (ports.ReplyTargets).
func (s *PostgresOutboundStore) MessageInConversation(ctx context.Context, conversationID, messageID uuid.UUID) (bool, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return false, err
	}
	var ok bool
	err = platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM messages WHERE tenant_id = $1 AND conversation_id = $2 AND id = $3 AND NOT private)`,
		tenantID, conversationID, messageID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("messages: check quoted message: %w", err)
	}
	return ok, nil
}

// GroupMentionDigits: of the given participants, the ones who can be mentioned in this group's conversation, with the digits a mention of
// each is written with (ports.MentionTargets).
func (s *PostgresOutboundStore) GroupMentionDigits(ctx context.Context, conversationID uuid.UUID, participantIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := channeladapters.GroupMentionTargets(ctx, platformdb.QuerierFromContext(ctx, s.pool), tenantID, conversationID)
	if err != nil {
		return nil, fmt.Errorf("messages: load mention targets: %w", err)
	}
	wanted := make(map[uuid.UUID]bool, len(participantIDs))
	for _, id := range participantIDs {
		wanted[id] = true
	}
	out := map[uuid.UUID]string{}
	for _, t := range targets {
		if wanted[t.ID] {
			out[t.ID] = t.Digits()
		}
	}
	return out, nil
}

// LoadTemplate reads a template only if it belongs to that connection: a template id from another line or tenant is nil.
func (s *PostgresOutboundStore) LoadTemplate(ctx context.Context, connectionID, templateID uuid.UUID) (*ports.Template, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	t := &ports.Template{}
	err = platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		SELECT id, name, language, body_text, status, variable_count, sendable
		FROM channel_message_templates WHERE tenant_id = $1 AND connection_id = $2 AND id = $3`, tenantID, connectionID, templateID).
		Scan(&t.ID, &t.Name, &t.Language, &t.Body, &t.Status, &t.VariableCount, &t.Sendable)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("messages: load template: %w", err)
	}
	return t, nil
}

func (s *PostgresOutboundStore) InsertQueuedTemplate(ctx context.Context, sender uuid.UUID, in ports.SendContext, body, key, hash string, requireAssignee bool, tpl ports.TemplateSend) (*ports.QueuedMessage, bool, error) {
	msg, replayed, err := s.InsertQueued(ctx, sender, in, body, key, hash, requireAssignee)
	if err != nil || replayed {
		return msg, replayed, err
	}
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return nil, false, err
	}
	params, err := json.Marshal(tpl.Params)
	if err != nil {
		return nil, false, fmt.Errorf("messages: encode template params: %w", err)
	}
	// Same request transaction as the message and its job: either all three exist or none does.
	if _, err := platformdb.QuerierFromContext(ctx, s.pool).Exec(ctx,
		`INSERT INTO message_template_sends (tenant_id, message_id, template_name, language, params) VALUES ($1,$2,$3,$4,$5)`,
		tenantID, msg.ID, tpl.Name, tpl.Language, params); err != nil {
		return nil, false, fmt.Errorf("messages: record template send: %w", err)
	}
	return msg, false, nil
}

func (s *PostgresOutboundStore) InsertQueued(ctx context.Context, sender uuid.UUID, in ports.SendContext, body, key, hash string, requireAssignee bool) (*ports.QueuedMessage, bool, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return nil, false, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	msg := &ports.QueuedMessage{ID: uuid.New(), ConversationID: in.ConversationID, Body: body, Status: "queued", RequestHash: hash}
	// One statement: the message, its delivery job (reference only — no text,
	// phone or secret enters the queue) and the conversation touch commit together.
	err = q.QueryRow(ctx, `
		WITH target AS (
		  SELECT c.id, c.tenant_id, c.channel_connection_id
		  FROM conversations c
		  JOIN channel_connections cc ON cc.tenant_id = c.tenant_id AND cc.id = c.channel_connection_id
		       AND cc.status = 'active' AND cc.capabilities ? 'text'
		  WHERE c.tenant_id = $2 AND c.id = $3
		    AND c.channel_connection_id IS NOT DISTINCT FROM $4::uuid
		    AND (NOT $11::bool OR c.assigned_to_user_id = $8)
		    AND COALESCE(c.control_kind, '') NOT IN ('crm_application','crm_agent_verified') -- a person never writes into a conversation an application holds (ADR-0048)
		    AND (c.wa_group_id IS NULL OR $12::bool) -- G2b: a group conversation only from the person's composer (ports.SendContext.AllowGroup)
		  FOR SHARE OF c            -- blocks a concurrent assign/unassign (FOR UPDATE) until we commit
		), ins AS (
		  INSERT INTO messages
		    (id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, status,
		     idempotency_key, request_hash, sent_by_user_id, reply_to_message_id, attendance_name, attendance_header)
		  SELECT $1, t.tenant_id, t.id, t.channel_connection_id, 'outbound', 'text', $5, 'queued', $6, $7, $8,
		         (SELECT r.id FROM messages r WHERE r.tenant_id = t.tenant_id AND r.conversation_id = t.id AND r.id = $13::uuid),
		         NULLIF($14::text, ''), CASE WHEN $14::text <> '' THEN NULLIF($15::text, '') END -- E1.3: the copy the delivery assembles the header from
		  FROM target t
		  ON CONFLICT (tenant_id, sent_by_user_id, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
		  RETURNING id, created_at
		), job AS (
		  INSERT INTO outbox_events (id, tenant_id, event_type, aggregate_type, aggregate_id, correlation_id, payload)
		  SELECT $9, $2, 'job.channel.send_text.v1', 'message', id::text, $10, '{}'::jsonb FROM ins
		  RETURNING id
		), touched AS (
		  UPDATE conversations SET updated_at = now()
		  WHERE tenant_id = $2 AND id = $3 AND EXISTS (SELECT 1 FROM ins)
		  RETURNING id
		)
		SELECT id, created_at FROM ins`,
		msg.ID, tenantID, in.ConversationID, in.ConnectionID, body, key, hash, sender, uuid.New(), uuid.New(), requireAssignee,
		in.Group && in.AllowGroup, in.ReplyToMessageID, in.AttendanceName, in.AttendanceHeader).
		Scan(&msg.ID, &msg.CreatedAt)
	if err == nil {
		return msg, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, fmt.Errorf("messages: queue outbound: %w", err)
	}
	existing := &ports.QueuedMessage{}
	err = q.QueryRow(ctx, `
		SELECT id, conversation_id, body, status, created_at, COALESCE(request_hash, '')
		FROM messages WHERE tenant_id = $1 AND sent_by_user_id = $2 AND idempotency_key = $3`,
		tenantID, sender, key).
		Scan(&existing.ID, &existing.ConversationID, &existing.Body, &existing.Status, &existing.CreatedAt, &existing.RequestHash)
	if errors.Is(err, pgx.ErrNoRows) {
		// Neither inserted nor a replay: the conversation's assignee/channel changed after the checks.
		return nil, false, ports.ErrConversationChanged
	}
	if err != nil {
		return nil, false, fmt.Errorf("messages: load idempotent message: %w", err)
	}
	return existing, true, nil
}

// LoadAttendanceIdentity (E1.3) reads, under the caller's RLS, what the attendance header of this person's message is made of. No row in
// attendance_header_settings means the company never turned the header on.
func (s *PostgresOutboundStore) LoadAttendanceIdentity(ctx context.Context, userID uuid.UUID) (ports.AttendanceIdentity, error) {
	var id ports.AttendanceIdentity
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return id, err
	}
	err = platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		SELECT COALESCE(hs.enabled, false), COALESCE(hs.header, ''), COALESCE(an.name, ''), COALESCE(u.display_name, '')
		FROM (SELECT $1::uuid AS tenant_id, $2::uuid AS user_id) k
		LEFT JOIN attendance_header_settings hs ON hs.tenant_id = k.tenant_id
		LEFT JOIN attendance_names an ON an.tenant_id = k.tenant_id AND an.user_id = k.user_id
		LEFT JOIN users u ON u.id = k.user_id`, tenantID, userID).
		Scan(&id.Enabled, &id.Header, &id.Name, &id.FullName)
	if err != nil {
		return id, fmt.Errorf("messages: load attendance identity: %w", err)
	}
	return id, nil
}

// ContactName is the display name of the conversation's contact, read under the tenant's RLS. It is empty for a
// conversation without a contact (internal staff chat) or a contact without a name.
func (s *PostgresOutboundStore) ContactName(ctx context.Context, conversationID uuid.UUID) (string, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return "", err
	}
	var name *string
	err = platformdb.QuerierFromContext(ctx, s.pool).QueryRow(ctx, `
		SELECT ct.display_name
		FROM conversations c
		JOIN contacts ct ON ct.tenant_id = c.tenant_id AND ct.id = c.contact_id
		WHERE c.tenant_id = $1 AND c.id = $2`, tenantID, conversationID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("messages: load contact name: %w", err)
	}
	if name == nil {
		return "", nil
	}
	return *name, nil
}

// NoticeAlreadySent takes a transaction-scoped advisory lock on (tenant, key) and reports whether any operator already
// queued a message with that key in the conversation. The lock is held until the request's transaction ends, so a
// concurrent announcement of the same ticket waits and then sees the committed message instead of adding a second one.
func (s *PostgresOutboundStore) NoticeAlreadySent(ctx context.Context, conversationID uuid.UUID, key string) (bool, error) {
	tenantID, err := tenantOf(ctx)
	if err != nil {
		return false, err
	}
	q := platformdb.QuerierFromContext(ctx, s.pool)
	if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, tenantID.String()+"/"+key); err != nil {
		return false, fmt.Errorf("messages: lock notice: %w", err)
	}
	var sent bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM messages WHERE tenant_id = $1 AND conversation_id = $2 AND direction = 'outbound' AND idempotency_key = $3)`,
		tenantID, conversationID, key).Scan(&sent); err != nil {
		return false, fmt.Errorf("messages: check notice: %w", err)
	}
	return sent, nil
}
