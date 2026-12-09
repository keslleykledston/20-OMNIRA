-- Post-step reconnection / deduplication check (scripts/waha-homologation/reconnect-check.sh). Read-only; counts only.
\set QUIET on
\getenv tenant HOMOLOG_TENANT_ID
\getenv group_jid HOMOLOG_GROUP_JID
\getenv since HOMOLOG_SINCE_EFFECTIVE
WITH p AS (SELECT :'tenant'::uuid AS tenant, :'group_jid'::text AS gjid, :'since'::timestamptz AS since),
g AS (SELECT w.id, w.channel_connection_id FROM wa_groups w, p WHERE w.tenant_id = p.tenant AND w.provider_group_id = p.gjid),
m AS (SELECT ms.* FROM messages ms, p WHERE ms.tenant_id = p.tenant AND ms.created_at >= p.since
        AND ms.conversation_id IN (SELECT cv.id FROM conversations cv WHERE cv.tenant_id = p.tenant AND cv.wa_group_id IN (SELECT id FROM g)))
SELECT 'duplicates.provider_message_id', count(*) FROM (
    SELECT ms.provider_message_id FROM messages ms, p WHERE ms.tenant_id = p.tenant AND coalesce(ms.provider_message_id, '') <> '' AND ms.created_at >= p.since
    GROUP BY 1 HAVING count(*) > 1) d
UNION ALL SELECT 'duplicates.capture_and_conversation', count(*) FROM wa_group_messages w, p
    WHERE w.tenant_id = p.tenant AND w.group_id IN (SELECT id FROM g) AND w.created_at >= p.since AND w.message_id IS NULL
      AND EXISTS (SELECT 1 FROM m WHERE m.provider_message_id = w.provider_message_id)
UNION ALL SELECT 'stuck.queued_over_2min', count(*) FROM m WHERE status = 'queued' AND created_at < now() - interval '2 minutes'
UNION ALL SELECT 'outbound.uncertain', count(*) FROM m WHERE direction = 'outbound' AND status = 'uncertain'
UNION ALL SELECT 'outbound.failed', count(*) FROM m WHERE direction = 'outbound' AND status = 'failed'
UNION ALL SELECT 'inbound.since', count(*) FROM m WHERE direction = 'inbound'
UNION ALL SELECT 'webhooks.session_status_since', count(*) FROM channel_webhook_events e, p
    WHERE e.tenant_id = p.tenant AND e.connection_id IN (SELECT channel_connection_id FROM g) AND e.received_at >= p.since AND e.event_type = 'session.status'
UNION ALL SELECT 'connection.status.' || cc.status, count(*) FROM channel_connections cc, p
    WHERE cc.tenant_id = p.tenant AND cc.id IN (SELECT channel_connection_id FROM g) GROUP BY cc.status;
