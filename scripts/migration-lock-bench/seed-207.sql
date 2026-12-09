-- Bench seed at the 000207 baseline (production shape: no group conversations exist yet).
-- Usage: psql -v n=1000000 -f seed-207.sql   (n = number of rows in messages)
-- Triggers and FK checks are off during the load (session_replication_role = replica; superuser, throwaway DB only).
\set ON_ERROR_STOP 1
SET session_replication_role = replica;
SET synchronous_commit = off;

\set ntenants 5
SELECT :n / 20  AS nconv \gset
SELECT :n / 40  AS ncont \gset
SELECT :n / 4   AS nwgm \gset
SELECT 300      AS ngroups \gset
SELECT 20000    AS nparts \gset

INSERT INTO users(id, external_subject, email, status) VALUES ('00000000-0000-0000-0000-0000000000aa', 'bench', 'bench@invalid', 'active');
INSERT INTO tenants(id, legal_name, status)
  SELECT ('00000000-0000-0000-0000-0000000000' || lpad(t::text, 2, '0'))::uuid, 'Bench ' || t, 'active' FROM generate_series(1, :ntenants) t;
-- one WAHA connection per tenant
INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id, status)
  SELECT ('00000000-0000-0000-0001-0000000000' || lpad(t::text, 2, '0'))::uuid, ('00000000-0000-0000-0000-0000000000' || lpad(t::text, 2, '0'))::uuid,
         'whatsapp', 'waha', 'unofficial', 'bench' || t, 'active' FROM generate_series(1, :ntenants) t;

CREATE TEMP TABLE tc AS
  SELECT t AS k, ('00000000-0000-0000-0000-0000000000' || lpad(t::text, 2, '0'))::uuid AS tenant_id,
                 ('00000000-0000-0000-0001-0000000000' || lpad(t::text, 2, '0'))::uuid AS conn_id FROM generate_series(1, :ntenants) t;

INSERT INTO contacts(id, tenant_id, display_name, phone_e164)
  SELECT md5('ct' || g)::uuid, tc.tenant_id, 'Contato ' || g, '+55929' || lpad(g::text, 8, '0')
    FROM generate_series(1, :ncont) g JOIN tc ON tc.k = 1 + g % :ntenants;

INSERT INTO conversations(id, tenant_id, contact_id, channel_connection_id, status, created_at, updated_at)
  SELECT md5('cv' || g)::uuid, tc.tenant_id, md5('ct' || (1 + (g % :ncont)))::uuid, tc.conn_id,
         CASE WHEN g % 10 = 0 AND g <= :ncont THEN 'open' ELSE 'closed' END, now() - ((g % 365) || ' days')::interval, now()
    FROM generate_series(1, :nconv) g JOIN tc ON tc.k = 1 + (1 + (g % :ncont)) % :ntenants;

-- messages: 20 per conversation; 60% inbound received, 40% outbound sent/delivered/read (a few queued/failed); ~5% media
INSERT INTO messages(id, tenant_id, conversation_id, direction, message_type, body, provider_message_id, status, created_at, updated_at,
                     channel_connection_id, media_ref, mime_type, size_bytes, sent_by_user_id)
  SELECT md5('m' || g)::uuid, c.tenant_id, c.id,
         CASE WHEN g % 5 < 3 THEN 'inbound' ELSE 'outbound' END,
         CASE WHEN g % 20 = 0 THEN 'image' ELSE 'text' END,
         'mensagem de teste numero ' || g || ' com algum texto de tamanho medio para parecer uma conversa real de atendimento',
         'wamid.' || md5('p' || g),
         CASE WHEN g % 5 < 3 THEN 'received' WHEN g % 97 = 0 THEN 'queued' WHEN g % 89 = 0 THEN 'failed'
              WHEN g % 3 = 0 THEN 'sent' WHEN g % 3 = 1 THEN 'delivered' ELSE 'read' END,
         c.created_at + ((g % 20) || ' minutes')::interval, c.created_at + ((g % 20) || ' minutes')::interval,
         c.channel_connection_id,
         CASE WHEN g % 20 = 0 THEN 'media/' || g ELSE '' END, CASE WHEN g % 20 = 0 THEN 'image/jpeg' ELSE '' END,
         CASE WHEN g % 20 = 0 THEN 120000 ELSE 0 END,
         CASE WHEN g % 5 >= 3 THEN '00000000-0000-0000-0000-0000000000aa'::uuid END
    FROM generate_series(1, :n) g
    JOIN conversations c ON c.id = md5('cv' || (1 + (g - 1) / 20))::uuid;

-- some quotes (reply_to inside the same conversation): 2%
UPDATE messages m SET reply_to_message_id = md5('m' || (g - 1))::uuid
  FROM generate_series(2, :n, 50) g WHERE m.id = md5('m' || g)::uuid AND (g - 1) % 20 <> 0;

INSERT INTO wa_groups(id, tenant_id, channel_connection_id, provider_group_id, name, enabled, enabled_by, enabled_at)
  SELECT md5('g' || g)::uuid, tc.tenant_id, tc.conn_id, '120363' || lpad(g::text, 12, '0') || '@g.us', 'Grupo ' || g,
         g % 3 = 0, CASE WHEN g % 3 = 0 THEN '00000000-0000-0000-0000-0000000000aa'::uuid END, CASE WHEN g % 3 = 0 THEN now() END
    FROM generate_series(1, :ngroups) g JOIN tc ON tc.k = 1 + g % :ntenants;

INSERT INTO channel_participants(id, tenant_id, channel_connection_id, provider, external_participant_id, display_name)
  SELECT md5('cp' || g)::uuid, tc.tenant_id, tc.conn_id, 'waha', '55929' || lpad(g::text, 8, '0') || '@c.us', 'Participante ' || g
    FROM generate_series(1, :nparts) g JOIN tc ON tc.k = 1 + g % :ntenants;

-- group capture: n/4 rows over 300 groups; sender participant of the same tenant
INSERT INTO wa_group_messages(id, tenant_id, group_id, provider_message_id, author_jid, author_name, from_me, message_type, body, sent_at,
                              sender_channel_participant_id)
  SELECT md5('wg' || g)::uuid, wg.tenant_id, wg.id, 'false_120363@g.us_' || md5('wgp' || g), '55929@c.us', 'Autor', g % 10 = 0, 'text',
         'mensagem de grupo ' || g || ' com texto medio', now() - ((g % 180) || ' days')::interval,
         md5('cp' || (5 * (1 + g % (:nparts / 5 - 1)) + ((1 + g % :ngroups) % :ntenants)))::uuid
    FROM generate_series(1, :nwgm) g JOIN wa_groups wg ON wg.id = md5('g' || (1 + g % :ngroups))::uuid;

-- dependents: AI jobs for 30% of messages and 30% of captures; routing decisions + suggestions for 5% of captures
INSERT INTO intelligence_jobs(tenant_id, message_id, pipeline_version, state, attempts)
  SELECT m.tenant_id, m.id, 'v1', 'completed', 1 FROM messages m WHERE (('x' || substr(m.id::text, 1, 8))::bit(32)::int) % 10 < 3;
INSERT INTO intelligence_jobs(tenant_id, group_message_id, pipeline_version, state, attempts)
  SELECT gm.tenant_id, gm.id, 'v1', 'completed', 1 FROM wa_group_messages gm WHERE (('x' || substr(gm.id::text, 1, 8))::bit(32)::int) % 10 < 3;
INSERT INTO routing_decisions(tenant_id, group_message_id, status, decision_source, signals)
  SELECT gm.tenant_id, gm.id, 'unassigned', 'rule', '{}'::jsonb FROM wa_group_messages gm WHERE (('x' || substr(gm.id::text, 1, 8))::bit(32)::int) % 20 = 0;
INSERT INTO wa_group_message_suggestions(tenant_id, group_message_id, category, summary, model_provider, model_name, suggested_action)
  SELECT gm.tenant_id, gm.id, 'info', 'resumo', 'gemini', 'flash', '' FROM wa_group_messages gm WHERE (('x' || substr(gm.id::text, 1, 8))::bit(32)::int) % 20 = 1;

SET session_replication_role = origin;
VACUUM ANALYZE;
SELECT 'messages' t, count(*) FROM messages UNION ALL SELECT 'conversations', count(*) FROM conversations
UNION ALL SELECT 'wa_group_messages', count(*) FROM wa_group_messages UNION ALL SELECT 'intelligence_jobs', count(*) FROM intelligence_jobs
UNION ALL SELECT 'routing_decisions', count(*) FROM routing_decisions UNION ALL SELECT 'suggestions', count(*) FROM wa_group_message_suggestions;
