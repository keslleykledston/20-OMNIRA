package adapters

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// GROUPCONV.2 (ADR-0061 stage G2) and G3b: with OMNIRA_GROUP_CONVERSATIONS_ENABLED on, a message of an ENABLED group is written into `messages`
// of the group's open conversation, in the intake's own transaction, so the group is worked in the ordinary inbox. Since G3b it is written
// there ONLY: wa_group_messages is the capture of what has no conversation (pending group, flag off, history before the attendance, a phone
// message while no attendance is open). Every group reader goes through the view group_message_log (migration 000219), one row per message.
//
// Decisions (docs/adr/0061-groups-in-the-attendance-core.md, "G2" and "G3b"):
//   - Lifecycle: the same as a 1:1 conversation. The message goes to the group's OPEN conversation; when there is none (never opened, or the last
//     one was finalized) a new one is opened. A closed conversation is never reopened.
//   - A new conversation gets automation_mode 'none' (a CHECK keeps it so), no routing job, no flow, no notice, no placeholder ticket. Its queue
//     is the queue of the group's previous conversation, else the line's queue (channel_connections.default_queue_id), else the tenant's
//     default queue: the same fallbacks the 1:1 path uses, without the routing engine.
//   - Media: ONE download, by the 1:1 pipeline (message_media: fetch, antivirus, transcript; what the inbox serves).
//   - From-me messages (G2b, migration 000212): WAHA echoes every message of the tenant's own number, including what OMNIRA itself sent. An
//     echo of an OMNIRA send (same provider id, its reserved id, or the bare id) is dropped: the send path already stored that message once,
//     with its author. Anything else was typed on the phone itself and goes in as an outbound "device" message (no person, no key, status
//     sent), the kind the inbox already shows as sent from the device. Only into an OPEN conversation: a phone message never opens an
//     attendance; without one it is captured.
//   - Backfill: when a conversation is created (here or by the attendance endpoint) the last GroupBackfillLimit captured messages are copied
//     (idempotent: the 1:1 dedup key) and promoted (promote_group_capture). Copied media is NOT downloaded again (WAHA keeps a file for minutes;
//     the group pipeline already has it, on the promoted capture row).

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

// BackfillGroupConversation copies the group's latest GroupBackfillLimit captured messages (from-me ones excluded, see above) into the
// conversation and promotes them (ADR-0061 G3b): from then on the copy is the message, the capture row only keeps its file and the rollback source.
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
		       WHERE tenant_id = $1 AND group_id = $2 AND NOT from_me AND message_id IS NULL
		       ORDER BY sent_at DESC, id DESC LIMIT $4) g
		JOIN wa_groups wg ON wg.tenant_id = g.tenant_id AND wg.id = g.group_id
		WHERE g.body <> '' OR g.media_ref <> ''
		ORDER BY g.sent_at, g.id
		ON CONFLICT (tenant_id, channel_connection_id, provider_message_id) WHERE provider_message_id <> '' AND channel_connection_id IS NOT NULL DO NOTHING`,
		tenant, group, conversation, GroupBackfillLimit)
	if err != nil {
		return 0, err
	}
	// G3b: each copied capture row is promoted (its copy becomes the message, what hung off it moves along); see promote_group_capture, 000219
	if _, err := q.Exec(ctx, `SELECT promote_group_capture($1, $2)`, tenant, group); err != nil {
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

// storeInConversation is the intake's step for a message of an ENABLED group with the flag on (ADR-0061 G3b): it writes the message into the
// group's conversation and NOTHING into wa_group_messages. handled=false sends the message to the capture instead (a phone message while no
// attendance is open, or a message the inbox cannot show); stored=false with handled=true is a redelivery (or the echo of our own send).
func (i *Intake) storeInConversation(ctx context.Context, q platformdb.Querier, conn channeldomain.ChannelConnection, groupID uuid.UUID,
	msg channeldomain.InboundGroupMessage, sender *uuid.UUID, mediaRef, mimeType string) (handled, stored bool, err error) {
	// a redelivery of a message the capture already holds (captured while no attendance was open) stays a single row
	var captured bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wa_group_messages WHERE tenant_id = $1 AND group_id = $2 AND provider_message_id = $3)`,
		conn.TenantID, groupID, msg.ProviderMessageID).Scan(&captured); err != nil {
		return false, false, err
	}
	if captured {
		return true, false, nil
	}
	if msg.FromMe {
		return storeDeviceMessage(ctx, q, conn.TenantID, conn.ID, groupID, msg, sender)
	}
	if msg.Text == "" && mediaRef == "" {
		return false, false, nil // nothing the inbox can show (a location without text, an unknown type): the capture keeps it
	}
	conversation, created, err := openGroupConversation(ctx, q, conn.TenantID, groupID)
	if err != nil {
		return false, false, err
	}
	// the file is fetched once, by the inbox pipeline (message_media, enqueued by this insert): the group pipeline never sees it
	if stored, err = mirrorGroupMessage(ctx, q, conn.TenantID, conn.ID, conversation, msg, sender, mediaRef, mimeType); err != nil {
		return false, false, err
	}
	if created {
		if _, err = BackfillGroupConversation(ctx, q, conn.TenantID, groupID, conversation); err != nil {
			return false, false, err
		}
	}
	return true, stored, nil
}

// storeDeviceMessage handles a from-me message of an enabled group (see the decisions above). The echo of an OMNIRA send is dropped: the send
// path already stored that message, with its author. A message typed on the phone goes into the group's open conversation as an outbound
// "device" message; with no attendance open it is not handled here (the capture keeps it, with its media for the group pipeline).
func storeDeviceMessage(ctx context.Context, q platformdb.Querier, tenant, connection, group uuid.UUID, msg channeldomain.InboundGroupMessage,
	sender *uuid.UUID) (handled, stored bool, err error) {
	if msg.ProviderMessageID == "" {
		return false, false, nil
	}
	var conversation *uuid.UUID
	var open uuid.UUID
	err = q.QueryRow(ctx, `SELECT id FROM conversations WHERE tenant_id = $1 AND wa_group_id = $2 AND status = 'open'`, tenant, group).Scan(&open)
	switch {
	case err == nil:
		conversation = &open
		// the delivery worker takes the same lock while it records the provider id of a send (dropDeviceTwin): the check below then sees it
		if _, err := q.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('omnira.group-echo:' || $1::text, 0))`, open.String()); err != nil {
			return false, false, err
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return false, false, err
	}
	tail := wahaIDTail(msg.ProviderMessageID)
	// The echo of OMNIRA's own send: the stored provider id (after the send), the reserved id (text, committed BEFORE the send), or the bare id
	// of an outbound message of a conversation of this group. A file's echo that beats the send's answer is recorded here as "device" and
	// removed by the delivery worker when the provider names the id (dropDeviceTwin).
	var ours bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM messages WHERE tenant_id = $1 AND channel_connection_id = $2 AND provider_message_id = $3)
		    OR ($4 <> '' AND EXISTS (SELECT 1 FROM messages WHERE tenant_id = $1 AND channel_connection_id = $2 AND reserved_provider_message_id = $4))
		    OR ($4 <> '' AND EXISTS (SELECT 1 FROM conversations c JOIN messages m ON m.tenant_id = c.tenant_id AND m.conversation_id = c.id
		                              WHERE c.tenant_id = $1 AND c.wa_group_id = $5 AND m.direction = 'outbound'
		                                AND split_part(m.provider_message_id, '_', 3) = $4))`,
		tenant, connection, msg.ProviderMessageID, tail, group).Scan(&ours); err != nil {
		return false, false, err
	}
	if ours {
		return true, false, nil
	}
	if conversation == nil || msg.Text == "" && msg.Media == nil {
		return false, false, nil // no attendance open, or nothing to show: the phone message stays in the capture only
	}
	// Its media stays out of the inbox pipeline (it only downloads inbound files): the row keeps the type and the caption.
	tag, err := q.Exec(ctx, `
		INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, status,
		  sender_channel_participant_id, reply_to_external_message_id, reply_to_message_id, created_at, updated_at)
		VALUES ($1, $2, $3, 'outbound', $4, $5, $6, 'sent', $7, $8,
		  CASE WHEN $8 = '' THEN NULL ELSE COALESCE(
		    (SELECT m.id FROM messages m WHERE m.tenant_id = $1 AND m.channel_connection_id = $3 AND m.provider_message_id = $8 AND m.conversation_id = $2),
		    (SELECT m.id FROM messages m WHERE m.tenant_id = $1 AND m.conversation_id = $2 AND split_part(m.provider_message_id, '_', 3) = $8
		      ORDER BY m.created_at DESC LIMIT 1)) END,
		  $9, $9)
		ON CONFLICT (tenant_id, channel_connection_id, provider_message_id) WHERE provider_message_id <> '' AND channel_connection_id IS NOT NULL DO NOTHING`,
		tenant, *conversation, connection, inboxMessageType(msg.Type), msg.Text, msg.ProviderMessageID, sender, msg.ReplyToExternalID, deviceTime(msg.SentAt))
	if err != nil {
		return false, false, err
	}
	return true, tag.RowsAffected() == 1, nil
}

// deviceTime: when the phone sent it (the provider's timestamp), never in the future.
func deviceTime(sent time.Time) time.Time {
	if now := time.Now(); sent.IsZero() || sent.After(now) {
		return now
	}
	return sent
}

// wahaIDTail is the bare id of WAHA's serialized form "<fromMe>_<chatId>_<id>[_<participant>]" ("" for any other shape).
func wahaIDTail(id string) string {
	parts := strings.Split(id, "_")
	if len(parts) >= 3 && (parts[0] == "true" || parts[0] == "false") && parts[2] != "" {
		return parts[2]
	}
	return ""
}
