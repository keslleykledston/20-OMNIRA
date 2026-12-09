-- Read-only evidence of one homologation step (scripts/waha-homologation/evidence.sh). The session is read-only (PGOPTIONS in lib.sh).
-- Values come from the environment (\getenv), never from argv: HOMOLOG_TENANT_ID, HOMOLOG_GROUP_JID, HOMOLOG_SINCE_EFFECTIVE,
-- HOMOLOG_HUB_AGENT_USER_ID (may be empty). Output: metric<TAB>value. NEVER message content, a phone number or a name: counts, states,
-- classes only. Run as a role that can read these tables (owner forced read-only, the same rule as docs/ops for inspections).
\set QUIET on
\getenv tenant HOMOLOG_TENANT_ID
\getenv group_jid HOMOLOG_GROUP_JID
\getenv since HOMOLOG_SINCE_EFFECTIVE
\getenv hub_agent HOMOLOG_HUB_AGENT_USER_ID
WITH p AS (SELECT :'tenant'::uuid AS tenant, :'group_jid'::text AS gjid, :'since'::timestamptz AS since, nullif(:'hub_agent', '')::uuid AS hub),
g AS (SELECT w.id, w.channel_connection_id, w.enabled FROM wa_groups w, p WHERE w.tenant_id = p.tenant AND w.provider_group_id = p.gjid),
c AS (SELECT cv.id, cv.status FROM conversations cv, p WHERE cv.tenant_id = p.tenant AND cv.wa_group_id IN (SELECT id FROM g)),
m AS (SELECT ms.* FROM messages ms, p WHERE ms.tenant_id = p.tenant AND ms.conversation_id IN (SELECT id FROM c) AND ms.created_at >= p.since),
rows AS (
  SELECT 10 AS o, 'group.registered' AS k, count(*)::text AS v FROM g
  UNION ALL SELECT 11, 'group.enabled', coalesce(bool_and(enabled)::text, 'n/a') FROM g
  UNION ALL SELECT 12, 'group.conversations.' || status, count(*)::text FROM c GROUP BY status
  UNION ALL SELECT 20, 'contacts.total', count(*)::text FROM contacts ct, p WHERE ct.tenant_id = p.tenant
  UNION ALL SELECT 21, 'contacts.created_since', count(*)::text FROM contacts ct, p WHERE ct.tenant_id = p.tenant AND ct.created_at >= p.since
  UNION ALL SELECT 30, 'messages.' || direction || '.' || status, count(*)::text FROM m GROUP BY direction, status
  UNION ALL SELECT 31, 'messages.outbound.by_person', count(*)::text FROM m WHERE direction = 'outbound' AND sent_by_user_id IS NOT NULL
  UNION ALL SELECT 32, 'messages.outbound.device_echo_or_system', count(*)::text FROM m WHERE direction = 'outbound' AND sent_by_user_id IS NULL
  UNION ALL SELECT 33, 'messages.failure_reason.' || failure_reason, count(*)::text FROM m WHERE coalesce(failure_reason, '') <> '' GROUP BY failure_reason
  UNION ALL SELECT 34, 'messages.type.' || message_type, count(*)::text FROM m GROUP BY message_type
  UNION ALL SELECT 35, 'messages.with_quote', count(*)::text FROM m WHERE reply_to_message_id IS NOT NULL
  -- the same provider message id stored more than once anywhere in the tenant since T0: must be 0
  UNION ALL SELECT 40, 'duplicates.provider_message_id', count(*)::text FROM (
      SELECT ms.provider_message_id FROM messages ms, p WHERE ms.tenant_id = p.tenant AND coalesce(ms.provider_message_id, '') <> '' AND ms.created_at >= p.since
      GROUP BY ms.provider_message_id HAVING count(*) > 1) d
  UNION ALL SELECT 41, 'stuck.queued_over_2min', count(*)::text FROM m WHERE status = 'queued' AND created_at < now() - interval '2 minutes'
  UNION ALL SELECT 50, 'capture.wa_group_messages_since', count(*)::text FROM wa_group_messages w, p
      WHERE w.tenant_id = p.tenant AND w.group_id IN (SELECT id FROM g) AND w.created_at >= p.since
  UNION ALL SELECT 51, 'webhooks.' || e.event_type, count(*)::text FROM channel_webhook_events e, p
      WHERE e.tenant_id = p.tenant AND e.connection_id IN (SELECT channel_connection_id FROM g) AND e.received_at >= p.since GROUP BY e.event_type
  UNION ALL SELECT 60, 'service_sessions.' || s.status, count(*)::text FROM service_sessions s, p
      WHERE s.tenant_id = p.tenant AND s.conversation_id IN (SELECT id FROM c) GROUP BY s.status
  UNION ALL SELECT 61, 'tasks.' || t.status || '.' || t.origin_type, count(*)::text FROM service_tasks t JOIN service_sessions s ON s.tenant_id = t.tenant_id AND s.id = t.session_id, p
      WHERE t.tenant_id = p.tenant AND s.conversation_id IN (SELECT id FROM c) AND t.created_at >= p.since GROUP BY t.status, t.origin_type
  UNION ALL SELECT 70, 'audit.hub_agent.' || a.action || '.' || a.outcome, count(*)::text FROM audit_events a, p
      WHERE a.tenant_id = p.tenant AND p.hub IS NOT NULL AND a.actor_id = p.hub AND a.created_at >= p.since GROUP BY a.action, a.outcome
  UNION ALL SELECT 71, 'audit.all.' || a.action || '.' || a.outcome, count(*)::text FROM audit_events a, p
      WHERE a.tenant_id = p.tenant AND a.created_at >= p.since GROUP BY a.action, a.outcome
)
SELECT k, v FROM rows ORDER BY o, k;
