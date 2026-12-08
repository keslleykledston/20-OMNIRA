package adapters

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// GROUPCONV.2 (ADR-0061 stage G2): with OMNIRA_GROUP_CONVERSATIONS_ENABLED on, a message of an ENABLED group is also written into `messages` of
// the group's open conversation, in the intake's own transaction, so the group is worked in the ordinary inbox. wa_group_messages stays the
// group store (AI observer, alerts, archive, Groups tab); `messages` is the attendance copy.
//
// Decisions (docs/adr/0061-groups-in-the-attendance-core.md, "G2"):
//   - Lifecycle: the same as a 1:1 conversation. The message goes to the group's OPEN conversation; when there is none (never opened, or the last
//     one was finalized) a new one is opened. A closed conversation is never reopened.
//   - A new conversation gets automation_mode 'none' (a CHECK keeps it so), no routing job, no flow, no notice, no placeholder ticket. Its queue
//     is the queue of the group's previous conversation, else the line's queue (channel_connections.default_queue_id), else the tenant's
//     default queue: the same fallbacks the 1:1 path uses, without the routing engine.
//   - Media: ONE download, by the 1:1 pipeline (message_media: fetch, antivirus, transcript; what the inbox serves). The group pipeline's pending
//     row for that same message is removed in the same transaction, so WAHA is never asked twice.
//   - From-me messages (sent from the phone of the tenant's own number) are not copied: an outbound row in a group conversation is refused by
//     messages_no_group_outbound until the send slice. They stay in wa_group_messages.
//   - Backfill: when a conversation is created (here or by the attendance endpoint) the last GroupBackfillLimit messages of the group are copied
//     (idempotent: the 1:1 dedup key). Copied media is NOT downloaded again (WAHA keeps a file for minutes; the group pipeline already has it).

// GroupBackfillLimit is how many of the group's latest messages a newly created group conversation receives as context.
const GroupBackfillLimit = 200

// WithConversations turns the mirror into `messages` on (OMNIRA_GROUP_CONVERSATIONS_ENABLED). Off (the default): intake is exactly as before.
func (i *Intake) WithConversations(on bool) *Intake {
	i.conversations = on
	return i
}

// inboxMessageType maps a group message type onto the types `messages` accepts.
func inboxMessageType(t string) string {
	switch t {
	case "text", "image", "video", "audio", "document", "sticker":
		return t
	default: // location, other
		return "text"
	}
}

// openGroupConversation returns the group's open conversation, opening one when none is open. created is true when this call opened it.
// Two concurrent callers converge on the same row (conversations_open_group_uq).
func openGroupConversation(ctx context.Context, q platformdb.Querier, tenant, group uuid.UUID) (id uuid.UUID, created bool, err error) {
	find := func() (uuid.UUID, error) {
		var id uuid.UUID
		err := q.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND wa_group_id = $2 AND status = 'open'`, tenant, group).Scan(&id)
		return id, err
	}
	if id, err = find(); err == nil {
		return id, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, err
	}
	err = q.QueryRow(ctx, `
		INSERT INTO conversations (tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id, status, automation_mode)
		SELECT g.tenant_id, g.id, g.channel_connection_id, 'group', g.name, COALESCE(
		    (SELECT c.queue_id FROM conversations c WHERE c.tenant_id = g.tenant_id AND c.wa_group_id = g.id AND c.queue_id IS NOT NULL
		      ORDER BY c.created_at DESC, c.id DESC LIMIT 1),
		    (SELECT cc.default_queue_id FROM channel_connections cc WHERE cc.tenant_id = g.tenant_id AND cc.id = g.channel_connection_id),
		    (SELECT d.id FROM queues d WHERE d.tenant_id = g.tenant_id AND d.is_default ORDER BY d.id LIMIT 1)),
		  'open', 'none'
		FROM wa_groups g WHERE g.tenant_id = $1 AND g.id = $2
		ON CONFLICT (tenant_id, wa_group_id) WHERE status = 'open' AND wa_group_id IS NOT NULL DO NOTHING
		RETURNING id`, tenant, group).Scan(&id)
	if err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, err
	}
	id, err = find() // somebody else opened it between the two statements
	return id, false, err
}

// mirrorGroupMessage writes one live group message into the conversation. It reports whether a row was written (false: already there, or a
// message with nothing to show). The reply is resolved inside the same conversation, like the 1:1 path.
func mirrorGroupMessage(ctx context.Context, q platformdb.Querier, tenant, connection, conversation uuid.UUID, msg channeldomain.InboundGroupMessage,
	sender *uuid.UUID, mediaRef, mimeType string) (bool, error) {
	var size int64
	if mediaRef != "" && msg.Media != nil {
		size = msg.Media.SizeBytes
	}
	if msg.Text == "" && mediaRef == "" {
		return false, nil
	}
	var id uuid.UUID
	err := q.QueryRow(ctx, `
		INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, message_type, body, media_ref, mime_type, size_bytes,
		  provider_message_id, status, sender_channel_participant_id, reply_to_external_message_id, reply_to_message_id)
		VALUES ($1, $2, $3, 'inbound', $4, $5, $6, $7, $8, $9, 'received', $10, $11,
		  CASE WHEN $11 = '' THEN NULL ELSE COALESCE(
		    (SELECT m.id FROM messages m WHERE m.tenant_id = $1 AND m.channel_connection_id = $3 AND m.provider_message_id = $11 AND m.conversation_id = $2),
		    (SELECT m.id FROM messages m WHERE m.tenant_id = $1 AND m.conversation_id = $2 AND split_part(m.provider_message_id, '_', 3) = $11
		      ORDER BY m.created_at DESC LIMIT 1)) END)
		ON CONFLICT (tenant_id, channel_connection_id, provider_message_id) WHERE provider_message_id <> '' AND channel_connection_id IS NOT NULL DO NOTHING
		RETURNING id`,
		tenant, conversation, connection, inboxMessageType(msg.Type), msg.Text, mediaRef, mimeType, size, msg.ProviderMessageID, sender, msg.ReplyToExternalID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// BackfillGroupConversation copies the group's latest GroupBackfillLimit messages (from-me ones excluded, see above) into the conversation.
// Idempotent: a message already in `messages` (this conversation or an earlier one of the group) is skipped by the 1:1 dedup key, so a second
// call, or a later conversation of the same group, copies only what was never copied. Copied media keeps its type and caption but no
// reference: nothing is downloaded again. Runs in the caller's transaction (RLS: the caller must be able to read the group and write the
// conversation, i.e. a system session or a member with group.read).
func BackfillGroupConversation(ctx context.Context, q platformdb.Querier, tenant, group, conversation uuid.UUID) (int64, error) {
	tag, err := q.Exec(ctx, `
		INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, status,
		  sender_channel_participant_id, reply_to_external_message_id, created_at, updated_at)
		SELECT g.tenant_id, $3, wg.channel_connection_id, 'inbound',
		       CASE WHEN g.message_type IN ('text', 'image', 'video', 'audio', 'document', 'sticker') THEN g.message_type ELSE 'text' END,
		       g.body, g.provider_message_id, 'received', g.sender_channel_participant_id, g.reply_to_external_message_id, g.sent_at, g.sent_at
		FROM (SELECT * FROM wa_group_messages
		       WHERE tenant_id = $1 AND group_id = $2 AND NOT from_me
		       ORDER BY sent_at DESC, id DESC LIMIT $4) g
		JOIN wa_groups wg ON wg.tenant_id = g.tenant_id AND wg.id = g.group_id
		WHERE g.body <> '' OR g.media_ref <> ''
		ORDER BY g.sent_at, g.id
		ON CONFLICT (tenant_id, channel_connection_id, provider_message_id) WHERE provider_message_id <> '' AND channel_connection_id IS NOT NULL DO NOTHING`,
		tenant, group, conversation, GroupBackfillLimit)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		return 0, nil
	}
	// replies among the copied messages, resolved inside the conversation (the same rule as a live message)
	_, err = q.Exec(ctx, `
		UPDATE messages m SET reply_to_message_id = r.id
		FROM messages r
		WHERE m.tenant_id = $1 AND m.conversation_id = $2 AND m.reply_to_message_id IS NULL AND m.reply_to_external_message_id <> ''
		  AND r.tenant_id = m.tenant_id AND r.conversation_id = m.conversation_id AND r.id <> m.id
		  AND (r.provider_message_id = m.reply_to_external_message_id OR split_part(r.provider_message_id, '_', 3) = m.reply_to_external_message_id)`,
		tenant, conversation)
	return tag.RowsAffected(), err
}

// mirrorIntoConversation is the intake's G2 step for one message just stored in wa_group_messages (groupMessageID) of an ENABLED group.
func (i *Intake) mirrorIntoConversation(ctx context.Context, q platformdb.Querier, conn channeldomain.ChannelConnection, groupID, groupMessageID uuid.UUID,
	msg channeldomain.InboundGroupMessage, sender *uuid.UUID, mediaRef, mimeType string) error {
	if msg.FromMe {
		return nil
	}
	conversation, created, err := openGroupConversation(ctx, q, conn.TenantID, groupID)
	if err != nil {
		return err
	}
	wrote, err := mirrorGroupMessage(ctx, q, conn.TenantID, conn.ID, conversation, msg, sender, mediaRef, mimeType)
	if err != nil {
		return err
	}
	if wrote && mediaRef != "" {
		// one download: the 1:1 pipeline (message_media, enqueued by the insert above) fetches it; the group pipeline's row, created by the
		// wa_group_messages insert in this same transaction and therefore not yet visible to any worker, goes away.
		if _, err := q.Exec(ctx, `DELETE FROM wa_group_message_media WHERE tenant_id = $1 AND group_message_id = $2 AND status = 'pending'`,
			conn.TenantID, groupMessageID); err != nil {
			return err
		}
	}
	if created {
		_, err = BackfillGroupConversation(ctx, q, conn.TenantID, groupID, conversation)
	}
	return err
}
