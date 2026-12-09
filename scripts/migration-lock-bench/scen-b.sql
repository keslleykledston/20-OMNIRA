-- Scenario B (applied at 000217): groups already attended in OMNIRA (G2 backfill wrote twins into messages) before G3b (000219) runs.
-- :ngc group conversations, each with the :per most recent capture rows of its group copied into messages (same provider id = twin).
\set ON_ERROR_STOP 1
SET session_replication_role = replica;
INSERT INTO conversations(id, tenant_id, channel_connection_id, status, conversation_kind, automation_mode, wa_group_id, provider_chat_id, created_at, updated_at)
  SELECT md5('gc' || g)::uuid, wg.tenant_id, wg.channel_connection_id, 'open', 'group', 'none', wg.id, wg.provider_group_id, now() - interval '30 days', now()
    FROM generate_series(1, :ngc) g JOIN wa_groups wg ON wg.id = md5('g' || g)::uuid;
INSERT INTO messages(id, tenant_id, conversation_id, direction, message_type, body, provider_message_id, status, created_at, updated_at,
                     channel_connection_id, sender_channel_participant_id, in_group_conversation)
  SELECT gen_random_uuid(), x.tenant_id, md5('gc' || x.g)::uuid, CASE WHEN x.from_me THEN 'outbound' ELSE 'inbound' END, 'text', x.body,
         x.provider_message_id, CASE WHEN x.from_me THEN 'sent' ELSE 'received' END, x.sent_at, x.sent_at, x.conn, x.sender_channel_participant_id, true
    FROM (SELECT g, gm.*, wg.channel_connection_id AS conn,
                 row_number() OVER (PARTITION BY gm.group_id ORDER BY gm.sent_at DESC) AS rn
            FROM generate_series(1, :ngc) g JOIN wa_groups wg ON wg.id = md5('g' || g)::uuid
            JOIN wa_group_messages gm ON gm.tenant_id = wg.tenant_id AND gm.group_id = wg.id) x
   WHERE x.rn <= :per;
SET session_replication_role = origin;
ANALYZE messages; ANALYZE conversations;
SELECT 'group conversations', count(*) FROM conversations WHERE wa_group_id IS NOT NULL
UNION ALL SELECT 'twins in messages', count(*) FROM messages WHERE in_group_conversation;
