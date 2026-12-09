#!/usr/bin/env bash
# Proves the group migrations of the simplification branch on a throwaway Postgres (never the real database):
#   1. a database at the BASELINE (every migration up to $BASE) with representative data is upgraded through the rest;
#   2. the backfill of 000208 classifies existing groups correctly and no row of the existing data is lost;
#   3. down of each newer migration is refused while it would erase history, and succeeds once it would not;
#   4. after rolling back to the baseline the schema is identical to the baseline and the data is intact;
#   5. a clean install (every migration on an empty database) succeeds.
#   G3b (000219): group messages already copied into a group conversation (twins) are promoted and what hung off them moves to the copy, rows
#   without a copy stay where they were, every count is the same before and after; the down rebuilds the capture row of a message that lives
#   only in `messages`, moves everything back, and refuses while a row could not move back.
#
# Usage: scripts/test-migration-sequence.sh [baseline]   (default 000207_ai_task_observability, the last migration before the branch)
set -euo pipefail
cd "$(dirname "$0")/.."
BASE=${1:-$(ls migrations/*.up.sql | sed 's#migrations/##; s#\.up\.sql##' | awk '$0 < "000208"' | tail -1)}
NAME=omnira-mig-seq-$$
WORK=$(mktemp -d)
cleanup() { docker rm -fv "$NAME" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
trap cleanup EXIT

mkdir -p "$WORK/base"
for f in migrations/*.sql; do
  v=$(basename "$f" | sed 's#\.\(up\|down\)\.sql##')
  [[ "$v" < "$BASE" || "$v" == "$BASE" ]] && cp "$f" "$WORK/base/"
done
NEWER=$(ls migrations/*.up.sql | sed 's#migrations/##; s#\.up\.sql##' | awk -v b="$BASE" '$0 > b')

docker run -d --name "$NAME" -e POSTGRES_USER=omnira -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=seq postgres:16-alpine >/dev/null
for i in $(seq 1 90); do
  [ "$(docker logs "$NAME" 2>&1 | grep -c 'database system is ready to accept connections')" -ge 2 ] && break
  sleep 1
done
docker exec "$NAME" pg_isready -U omnira -d seq >/dev/null || { echo "FAIL: throwaway postgres did not start"; exit 1; }

mig() { # mig <dir> <args...>
  local dir=$1; shift
  docker run --rm --network "container:$NAME" -v "$dir:/migrations:ro" -v "$PWD/tools:/tools:ro" \
    -e PGHOST=127.0.0.1 -e PGUSER=omnira -e PGPASSWORD=pw -e PGDATABASE=seq -e MIGRATE_TARGET="${TARGET:-}" postgres:16-alpine sh /tools/migrate-sql.sh "$@"
}
sql() { docker exec -i "$NAME" psql -U omnira -d seq -X -q -t -A -v ON_ERROR_STOP=1 "$@"; }
dump() { docker exec "$NAME" pg_dump -U omnira -d seq --schema-only --no-owner --no-privileges | grep -v '^--' | grep -v '^$' | grep -v 'schema_migrations' | grep -v '^.restrict ' | grep -v '^.unrestrict '; }
fail() { echo "FAIL: $*"; exit 1; }
counts() { sql -c "SELECT (SELECT count(*) FROM wa_groups)||'/'||(SELECT count(*) FROM wa_group_messages)||'/'||(SELECT count(*) FROM conversations)||'/'||(SELECT count(*) FROM messages)||'/'||(SELECT count(*) FROM audit_events)"; }

echo "== baseline: up to $BASE"
mig "$WORK/base" up | tail -1
dump > "$WORK/baseline.sql"

echo "== representative data at the baseline"
T=11111111-1111-1111-1111-111111111111; U=22222222-2222-2222-2222-222222222222; C=33333333-3333-3333-3333-333333333333
G_ON=44444444-4444-4444-4444-444444444401; G_OFF_ADMIN=44444444-4444-4444-4444-444444444402
G_OFF_AUDIT=44444444-4444-4444-4444-444444444403; G_NEVER=44444444-4444-4444-4444-444444444404
sql <<SQL
INSERT INTO users(id, external_subject, email, status) VALUES ('$U','seq-admin','seq-admin@invalid','active');
INSERT INTO tenants(id, legal_name, status) VALUES ('$T', 'Seq', 'active');
INSERT INTO channel_connections(id, tenant_id, channel, provider, provider_kind, external_number_id, status) VALUES ('$C','$T','whatsapp','waha','unofficial','seq','active');
INSERT INTO wa_groups(id, tenant_id, channel_connection_id, provider_group_id, name, enabled, enabled_by, enabled_at) VALUES
  ('$G_ON',        '$T','$C','120363000000000001@g.us','Ligado',            true,  '$U', now()),
  ('$G_OFF_ADMIN', '$T','$C','120363000000000002@g.us','Desligado pelo admin', false, '$U', now()),
  ('$G_OFF_AUDIT', '$T','$C','120363000000000003@g.us','Desligado (auditoria)', false, NULL, NULL),
  ('$G_NEVER',     '$T','$C','120363000000000004@g.us','Nunca decidido',     false, NULL, NULL);
INSERT INTO audit_events(tenant_id, actor_id, action, resource_type, resource_id, outcome)
  VALUES ('$T','$U','group.disabled','wa_group','$G_OFF_AUDIT','success');
INSERT INTO wa_group_messages(tenant_id, group_id, provider_message_id, author_name, body, sent_at)
  SELECT '$T','$G_ON','m'||g, 'Autor', 'mensagem '||g, now() - (g||' minutes')::interval FROM generate_series(1,50) g;
INSERT INTO contacts(id, tenant_id, display_name, phone_e164) VALUES ('55555555-5555-5555-5555-555555555555','$T','Cliente','+5592999990000');
INSERT INTO conversations(id, tenant_id, contact_id, channel_connection_id, status) VALUES ('66666666-6666-6666-6666-666666666666','$T','55555555-5555-5555-5555-555555555555','$C','open');
INSERT INTO messages(tenant_id, conversation_id, direction, message_type, body, provider_message_id)
  SELECT '$T','66666666-6666-6666-6666-666666666666','inbound','text','oi '||g,'pm'||g FROM generate_series(1,20) g;
-- Hub contracts in every shape of the old encoding (000216 must keep each one's access and mark it)
INSERT INTO queues(id, tenant_id, name) VALUES ('88888888-8888-8888-8888-888888888801','$T','Seq q1');
INSERT INTO service_hubs(id, name) VALUES ('99999999-9999-9999-9999-999999999999','Seq hub');
INSERT INTO tenants(id, legal_name, status) VALUES
  ('11111111-1111-1111-1111-111111111112','Seq2','active'), ('11111111-1111-1111-1111-111111111113','Seq3','active'), ('11111111-1111-1111-1111-111111111114','Seq4','active');
INSERT INTO hub_tenant_service_contracts(hub_id, tenant_id, service_scope) VALUES
  ('99999999-9999-9999-9999-999999999999','$T','{}'),
  ('99999999-9999-9999-9999-999999999999','11111111-1111-1111-1111-111111111112','{"queue_ids":["88888888-8888-8888-8888-888888888801"]}'),
  ('99999999-9999-9999-9999-999999999999','11111111-1111-1111-1111-111111111113','{"queue_ids":[]}'),
  ('99999999-9999-9999-9999-999999999999','11111111-1111-1111-1111-111111111114','{"queue_ids":"x"}');
-- Access-panel grants without keys (000226 must give them exactly the legacy capability, inside the ceiling, and the down must give '{}' back)
UPDATE hub_tenant_service_contracts SET delegable_permissions = '{conversation.read,conversation.claim,conversation.reply,conversation.transfer,media.read,contact.read}' WHERE tenant_id = '$T';
INSERT INTO hub_memberships(hub_id, user_id, role_id) SELECT '99999999-9999-9999-9999-999999999999', '$U', id FROM roles WHERE key = 'hub_agent' AND tenant_id IS NULL;
INSERT INTO effective_access_grants(hub_id, user_id, tenant_id, service_contract_id, can_reply)
  SELECT hub_id, '$U', tenant_id, id, tenant_id = '$T' FROM hub_tenant_service_contracts WHERE tenant_id IN ('$T', '11111111-1111-1111-1111-111111111112');
SQL
SCOPES_BEFORE=$(sql -c "SELECT string_agg(service_scope::text, ' | ' ORDER BY tenant_id) FROM hub_tenant_service_contracts")
grants() { sql -c "SELECT string_agg(tenant_id||':'||can_reply||':'||permissions::text, ' | ' ORDER BY tenant_id) FROM effective_access_grants"; }
GRANTS_BEFORE=$(grants)
BEFORE=$(counts); echo "   counts groups/group_messages/conversations/messages/audit = $BEFORE"

echo "== upgrade: $BASE -> 000218 (the G2 shape: group messages written twice)"
TARGET=000218 mig "$PWD/migrations" up | tail -1
[ "$(counts)" = "$BEFORE" ] || fail "existing rows changed by the upgrade: $BEFORE -> $(counts)"
got=$(sql -c "SELECT string_agg(name||'='||reading_state, ', ' ORDER BY provider_group_id) FROM wa_groups")
want="Ligado=enabled, Desligado pelo admin=excluded, Desligado (auditoria)=excluded, Nunca decidido=pending"
[ "$got" = "$want" ] || fail "000208 backfill: $got (want $want)"
echo "   backfill OK: $got"
got=$(sql -c "SELECT string_agg(COALESCE(service_scope->>'queues','-'), ',' ORDER BY tenant_id) FROM hub_tenant_service_contracts")
[ "$got" = "legacy_all,listed,none,-" ] || fail "000216 markers: $got (want legacy_all,listed,none,-)"
echo "   000216 markers OK: $got (no list = legacy_all, kept every queue; malformed untouched, still denies)"

echo "== a group conversation with attendance history, 10 of the 50 group messages copied into it (G2 twins), AI rows on twins and non-twins"
CONV=77777777-7777-7777-7777-777777777777; TOPIC=88888888-8888-8888-8888-888888888888
sql <<SQL
INSERT INTO conversations(id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, automation_mode)
  VALUES ('$CONV','$T','$G_ON','$C','group','Ligado','open','none');
INSERT INTO assignment_events(tenant_id, conversation_id, to_user_id, changed_by, reason)
  VALUES ('$T','$CONV','$U','$U','claim');
INSERT INTO messages(tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, created_at)
  SELECT tenant_id, '$CONV', '$C', 'inbound', 'text', body, provider_message_id, sent_at FROM wa_group_messages
   WHERE group_id = '$G_ON' AND provider_message_id IN ('m1','m2','m3','m4','m5','m6','m7','m8','m9','m10');
INSERT INTO topic_threads(id, tenant_id, title, source) VALUES ('$TOPIC','$T','Assunto','ai');
-- on twins (m1..m3) and on non-twins (m20, m21): suggestion, topic link, routing decision, ambiguity, intelligence job
INSERT INTO wa_group_message_suggestions(tenant_id, group_message_id, category, summary, confidence)
  SELECT tenant_id, id, 'request', 's '||provider_message_id, 0.9 FROM wa_group_messages WHERE group_id='$G_ON' AND provider_message_id IN ('m1','m2','m20');
INSERT INTO group_message_topic_links(tenant_id, group_message_id, topic_thread_id, relation, decision_source)
  SELECT tenant_id, id, '$TOPIC', 'primary', 'ai' FROM wa_group_messages WHERE group_id='$G_ON' AND provider_message_id IN ('m1','m3','m21');
INSERT INTO routing_decisions(tenant_id, group_message_id, status, selected_topic_thread_id, decision_source)
  SELECT tenant_id, id, 'assigned', '$TOPIC', 'ai' FROM wa_group_messages WHERE group_id='$G_ON' AND provider_message_id IN ('m1','m20');
INSERT INTO ambiguity_cases(tenant_id, group_message_id)
  SELECT tenant_id, id FROM wa_group_messages WHERE group_id='$G_ON' AND provider_message_id IN ('m2','m21');
INSERT INTO intelligence_jobs(tenant_id, group_message_id, pipeline_version)
  SELECT tenant_id, id, 'seq' FROM wa_group_messages WHERE group_id='$G_ON' AND provider_message_id IN ('m1','m2','m3','m20');
-- media and a quoted message on twins (m4 image, m5 quotes m3) and on non-twins (m24 image, m25 quotes m24)
UPDATE wa_group_messages SET message_type='image', media_ref='waha://'||provider_message_id, mime_type='image/jpeg'
 WHERE group_id='$G_ON' AND provider_message_id IN ('m4','m24');
UPDATE wa_group_messages r SET reply_to_external_message_id=q.provider_message_id, reply_to_group_message_id=q.id
  FROM wa_group_messages q WHERE r.group_id='$G_ON' AND q.group_id='$G_ON'
   AND ((r.provider_message_id='m5' AND q.provider_message_id='m3') OR (r.provider_message_id='m25' AND q.provider_message_id='m24'));
SQL
capture_fields() { sql -c "SELECT string_agg(r.id||':'||r.provider_message_id||':'||r.message_type||':'||r.media_ref||':'||r.mime_type||':'||r.reply_to_external_message_id||':'||COALESCE(r.reply_to_group_message_id::text,'-'), ',' ORDER BY r.provider_message_id) FROM wa_group_messages r WHERE r.group_id='$G_ON' AND r.provider_message_id ~ '^m[0-9]+$'"; }
CAPTURE_BEFORE=$(capture_fields)
deps() { sql -c "SELECT (SELECT count(*) FROM wa_group_message_suggestions)||'/'||(SELECT count(*) FROM group_message_topic_links)||'/'||(SELECT count(*) FROM routing_decisions)||'/'||(SELECT count(*) FROM ambiguity_cases)||'/'||(SELECT count(*) FROM intelligence_jobs)"; }
BEFORE_G3B="$(counts) deps=$(deps)"; echo "   before 000219: $BEFORE_G3B"
[ "$(deps)" = "3/3/2/2/4" ] || fail "setup of the AI rows: $(deps)"

echo "== upgrade: 000218 -> $(echo "$NEWER" | tail -1) (G3b: promotion of the twins)"
mig "$PWD/migrations" up | tail -1
AFTER_G3B="$(counts) deps=$(deps)"
[ "$AFTER_G3B" = "$BEFORE_G3B" ] || fail "000219 changed row counts: $BEFORE_G3B -> $AFTER_G3B"
[ "$(sql -c "SELECT count(*) FROM wa_group_messages gm JOIN messages m ON m.id = gm.message_id WHERE gm.provider_message_id = m.provider_message_id")" = 10 ] \
  || fail "the 10 twins must be promoted to their own copy"
[ "$(sql -c "SELECT count(*) FROM wa_group_messages WHERE message_id IS NULL")" = 40 ] || fail "rows without a copy must stay unpromoted"
moved=$(sql -c "SELECT (SELECT count(*) FROM wa_group_message_suggestions WHERE message_id IS NOT NULL)||'/'||(SELECT count(*) FROM group_message_topic_links WHERE message_id IS NOT NULL)||'/'||(SELECT count(*) FROM routing_decisions WHERE message_id IS NOT NULL)||'/'||(SELECT count(*) FROM ambiguity_cases WHERE message_id IS NOT NULL)||'/'||(SELECT count(*) FROM intelligence_jobs WHERE message_id IS NOT NULL)")
[ "$moved" = "2/2/1/1/3" ] || fail "AI rows of twins moved to the copy: $moved (want 2/2/1/1/3)"
kept=$(sql -c "SELECT count(*) FROM wa_group_message_suggestions s JOIN wa_group_messages g ON g.id=s.group_message_id WHERE g.message_id IS NULL AND g.provider_message_id='m20'")
[ "$kept" = 1 ] || fail "an AI row of a message without a copy must stay on the capture"
[ "$(sql -c "SELECT count(*) FROM group_message_log WHERE group_id='$G_ON'")" = 50 ] || fail "one row per message in group_message_log"
[ "$(sql -c "SELECT count(*) FROM group_message_log WHERE group_id='$G_ON' AND source='conversation'")" = 10 ] || fail "the 10 copies are the messages"
echo "   promotion OK: counts $AFTER_G3B, 10 twins promoted, AI rows moved $moved, 40 rows without a copy untouched, 50 rows in the log"
got=$(sql -c "SELECT string_agg(tenant_id||':'||permissions::text||':'||serving_review_pending||':'||serving_review_withheld::text, ' | ' ORDER BY tenant_id) FROM effective_access_grants")
want="$T:{conversation.claim,conversation.read,conversation.reply,conversation.transfer}:true:{contact.read,media.read} | 11111111-1111-1111-1111-111111111112:{}:true:{contact.read,conversation.read,media.read}"
[ "$got" = "$want" ] || fail "000226 backfill: $got (want $want)"
echo "   000226 backfill OK: reply grant got the legacy keys inside the ceiling; read grant on an empty ceiling got nothing; both marked for review"

echo "== after G3b: a message that lives only in the conversation, with an AI row"
sql <<SQL
INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id)
  VALUES ('99999999-9999-9999-9999-999999999991','$T','$CONV','$C','inbound','text','só na conversa','live-1');
INSERT INTO wa_group_message_suggestions(tenant_id, message_id, category, summary, confidence)
  VALUES ('$T','99999999-9999-9999-9999-999999999991','info','s live',0.9);
SQL
[ "$(sql -c "SELECT count(*) FROM wa_group_messages WHERE provider_message_id='live-1'")" = 0 ] || fail "setup: live-1 must have no capture row"
sql <<SQL
-- an image with its inbox file, an image whose file was never fetched, a reply to a promoted message, a reply to a new one
INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, media_ref, mime_type)
  VALUES ('99999999-9999-9999-9999-9999999999a1','$T','$CONV','$C','inbound','image','foto','media-1','waha://media-1','image/png'),
         ('99999999-9999-9999-9999-9999999999a2','$T','$CONV','$C','inbound','document','pdf','media-2','waha://media-2','application/pdf');
DELETE FROM message_media WHERE message_id='99999999-9999-9999-9999-9999999999a2';
UPDATE message_media SET status='clean', kind='image', mime='image/png' WHERE message_id='99999999-9999-9999-9999-9999999999a1';
INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, reply_to_external_message_id, reply_to_message_id)
  SELECT '99999999-9999-9999-9999-9999999999a3','$T','$CONV','$C','inbound','text','sobre o m1','reply-1','m1', m.id FROM messages m WHERE m.provider_message_id='m1' AND m.conversation_id='$CONV';
INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, reply_to_external_message_id, reply_to_message_id)
  VALUES ('99999999-9999-9999-9999-9999999999a4','$T','$CONV','$C','inbound','text','sobre a foto','reply-2','media-1','99999999-9999-9999-9999-9999999999a1');
SQL

for v in $(echo "$NEWER" | sort -r); do
  case "$v" in
    000230_*)
      # Codex review MEDIUM: with real data the path is a forward fix; the down refuses while a ticket belongs to a demand or a CRM status change
      # was recorded, and runs once neither exists.
      echo "== down $v must refuse while a CRM status change was recorded"
      sql <<SQL
INSERT INTO tickets(id, tenant_id, conversation_id, status, subject, topic_scoped, provider, external_ticket_id)
  VALUES ('23023023-0000-4000-8000-000000000001','$T','$CONV','open','seq',true,'k3g','seq-1');
INSERT INTO ticket_external_status_events(tenant_id, ticket_id, conversation_id, provider, external_ticket_id, from_status, to_status, source)
  VALUES ('$T','23023023-0000-4000-8000-000000000001','$CONV','k3g','seq-1','1','5','poll');
SQL
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse230a.log" 2>&1; then fail "$v down dropped recorded CRM status changes"; fi
      grep -q "000230 down: CRM status changes were recorded" "$WORK/refuse230a.log" || { cat "$WORK/refuse230a.log"; fail "$v refused for another reason (events)"; }
      echo "   refused OK"
      echo "== down $v must refuse while a ticket belongs to a demand"
      sql <<SQL
DELETE FROM ticket_external_status_events WHERE ticket_id='23023023-0000-4000-8000-000000000001';
INSERT INTO service_cases(id, tenant_id, case_number, case_sequence, title) VALUES ('23023023-0000-4000-8000-0000000000c1','$T','OC-230',230,'seq');
INSERT INTO tickets(id, tenant_id, conversation_id, status, subject, topic_scoped, service_case_id)
  VALUES ('23023023-0000-4000-8000-000000000002','$T','$CONV','open','seq',true,'23023023-0000-4000-8000-0000000000c1');
SQL
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse230b.log" 2>&1; then fail "$v down dropped the demand of a ticket"; fi
      grep -q "000230 down: tickets belong to demands" "$WORK/refuse230b.log" || { cat "$WORK/refuse230b.log"; fail "$v refused for another reason (demand)"; }
      echo "   refused OK"
      sql -c "DELETE FROM tickets WHERE id IN ('23023023-0000-4000-8000-000000000001','23023023-0000-4000-8000-000000000002');
              DELETE FROM service_cases WHERE id='23023023-0000-4000-8000-0000000000c1'"
      echo "== down $v"
      mig "$PWD/migrations" down "$v" | tail -1
      continue
      ;;
    000219_*)
      echo "== down $v must refuse while a group message of an attendance cannot be rebuilt whole in the capture"
      for bad in "''|'sem id'" "repeat('x', 301)|'id longo'" "'long-body'|repeat('b', 20001)"; do
        pm=${bad%%|*}; body=${bad#*|}
        sql -c "INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id)
                  VALUES ('99999999-9999-9999-9999-999999999992','$T','$CONV','$C','inbound','text',$body,$pm)"
        if mig "$PWD/migrations" down "$v" >"$WORK/refuse219.log" 2>&1; then fail "$v down lost a group message it could not rebuild ($pm)"; fi
        grep -q "000219 down: 1 group messages in attendances cannot be rebuilt" "$WORK/refuse219.log" || { cat "$WORK/refuse219.log"; fail "$v refused for another reason ($pm)"; }
        sql -c "DELETE FROM messages WHERE id='99999999-9999-9999-9999-999999999992'"
      done
      sql -c "INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, media_ref)
                VALUES ('99999999-9999-9999-9999-999999999992','$T','$CONV','$C','outbound','image','ref longa','long-ref',repeat('r', 2001))"
      sql -c "UPDATE messages SET status='sent' WHERE id='99999999-9999-9999-9999-999999999992'"
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse219.log" 2>&1; then fail "$v down lost a media reference it could not rebuild"; fi
      grep -q "000219 down: 1 group messages in attendances cannot be rebuilt" "$WORK/refuse219.log" || { cat "$WORK/refuse219.log"; fail "$v refused for another reason (media ref)"; }
      sql -c "DELETE FROM messages WHERE id='99999999-9999-9999-9999-999999999992'"
      sql -c "INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, media_ref, mime_type)
                VALUES ('99999999-9999-9999-9999-999999999992','$T','$CONV','$C','outbound','image','tipo longo','long-mime','waha://x',repeat('m', 101))"
      sql -c "UPDATE messages SET status='sent' WHERE id='99999999-9999-9999-9999-999999999992'"
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse219.log" 2>&1; then fail "$v down lost a media type it could not rebuild"; fi
      grep -q "000219 down: 1 group messages in attendances cannot be rebuilt" "$WORK/refuse219.log" || { cat "$WORK/refuse219.log"; fail "$v refused for another reason (mime)"; }
      sql -c "DELETE FROM messages WHERE id='99999999-9999-9999-9999-999999999992'"
      echo "   refused OK (no provider id, provider id over 300, body over 20000, media reference over 2000, media type over 100)"
      echo "== down $v must refuse a quote of another group's message (never re-point it by provider id to a message of this group)"
      G_X=44444444-4444-4444-4444-444444444499; CONV_X=77777777-7777-7777-7777-777777777799
      sql <<SQL
INSERT INTO wa_groups(id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ('$G_X','$T','$C','120363000000000099@g.us','Outro', true);
INSERT INTO conversations(id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, automation_mode)
  VALUES ('$CONV_X','$T','$G_X','$C','group','Outro','open','none');
INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id)
  VALUES ('99999999-9999-9999-9999-9999999999b1','$T','$CONV_X','$C','inbound','text','no outro grupo','other-1');
INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, reply_to_external_message_id, reply_to_message_id)
  VALUES ('99999999-9999-9999-9999-9999999999b2','$T','$CONV','$C','inbound','text','cita o outro grupo','cross-1','m1','99999999-9999-9999-9999-9999999999b1');
SQL
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse219c.log" 2>&1; then fail "$v down re-pointed a quote of another group"; fi
      grep -q "000219 down: 1 rebuilt group messages quote a message that has no capture row in their group" "$WORK/refuse219c.log" || { cat "$WORK/refuse219c.log"; fail "$v refused for another reason (cross-group quote)"; }
      sql -c "DELETE FROM messages WHERE id IN ('99999999-9999-9999-9999-9999999999b2','99999999-9999-9999-9999-9999999999b1');
              DELETE FROM conversations WHERE id='$CONV_X'; DELETE FROM wa_groups WHERE id='$G_X'"
      echo "   refused OK"
      echo "== down $v must refuse while an AI row could not move back (a message hidden by 'Apagar histórico' with a job on it)"
      sql -c "INSERT INTO messages(id, tenant_id, conversation_id, channel_connection_id, direction, message_type, body, provider_message_id, created_at)
                VALUES ('99999999-9999-9999-9999-999999999993','$T','$CONV','$C','inbound','text','apagada do arquivo','hid-1', now() - interval '100 minutes');
              UPDATE wa_groups SET history_cleared_at = now() - interval '90 minutes' WHERE id='$G_ON';
              INSERT INTO intelligence_jobs(tenant_id, message_id, pipeline_version) VALUES ('$T','99999999-9999-9999-9999-999999999993','seq-hid');"
      [ "$(sql -c "SELECT count(*) FROM group_message_log WHERE provider_message_id='hid-1'")" = 0 ] || fail "the archive mark must hide hid-1 from the group log"
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse219b.log" 2>&1; then fail "$v down dropped an AI row it could not move back"; fi
      grep -q "000219 down: 1 group AI rows" "$WORK/refuse219b.log" || { cat "$WORK/refuse219b.log"; fail "$v refused for another reason (AI row)"; }
      echo "   refused OK"
      sql -c "DELETE FROM intelligence_jobs WHERE pipeline_version='seq-hid'"
      echo "== down $v"
      mig "$PWD/migrations" down "$v" | tail -1
      [ "$(sql -c "SELECT count(*) FROM wa_group_messages WHERE provider_message_id='live-1' AND group_id='$G_ON'")" = 1 ] || fail "000219 down: live-1 capture row not rebuilt"
      back=$(sql -c "SELECT count(*) FROM wa_group_message_suggestions s JOIN wa_group_messages g ON g.id=s.group_message_id WHERE g.provider_message_id IN ('live-1','m1','m2','m20')")
      [ "$back" = 4 ] || fail "000219 down: AI rows back on the capture: $back (want 4)"
      [ "$(deps)" = "4/3/2/2/4" ] || fail "000219 down: AI rows after the rollback: $(deps) (want 4/3/2/2/4)"
      [ "$(capture_fields)" = "$CAPTURE_BEFORE" ] || fail "000219 down: the original capture rows changed (media/reply fields)"
      got=$(sql -c "SELECT string_agg(r.provider_message_id||':'||r.message_type||':'||r.media_ref||':'||r.mime_type||':'||r.reply_to_external_message_id||':'||COALESCE(q.provider_message_id,'-')||':'||(SELECT count(*) FROM wa_group_message_media x WHERE x.group_message_id=r.id), ',' ORDER BY r.provider_message_id)
                    FROM wa_group_messages r LEFT JOIN wa_group_messages q ON q.id=r.reply_to_group_message_id WHERE r.provider_message_id IN ('media-1','media-2','reply-1','reply-2')")
      want="media-1:image:waha://media-1:image/png::-:0,media-2:document:waha://media-2:application/pdf::-:1,reply-1:text:::m1:m1:0,reply-2:text:::media-1:media-1:0"
      [ "$got" = "$want" ] || fail "000219 down: rebuilt media/reply fields: $got (want $want)"
      echo "   rebuilt field by field: media reference and type, quoted message (promoted and new), group file row only where the copy has none; original capture rows unchanged"
      [ "$(sql -c "SELECT count(*) FROM wa_group_messages WHERE provider_message_id='hid-1'")" = 0 ] || fail "000219 down: a message deleted from the archive came back"
      [ "$(sql -c "SELECT count(*) FROM messages WHERE provider_message_id='hid-1'")" = 1 ] || fail "000219 down: the attendance lost hid-1"
      echo "   live-1 rebuilt in the capture, hid-1 stays out of the archive and in its attendance, every AI row back on the capture ($(deps))"
      # leave the data as the baseline had it (live-1 and hid-1 are test data written after the baseline)
      sql -c "DELETE FROM wa_group_messages WHERE provider_message_id IN ('live-1','media-1','media-2','reply-1','reply-2');
              DELETE FROM messages WHERE id IN ('99999999-9999-9999-9999-999999999991','99999999-9999-9999-9999-999999999993','99999999-9999-9999-9999-9999999999a1','99999999-9999-9999-9999-9999999999a2','99999999-9999-9999-9999-9999999999a3','99999999-9999-9999-9999-9999999999a4')"
      continue
      ;;
    000209_*)
      echo "== down $v must refuse while history hangs off a group conversation"
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse.log" 2>&1; then fail "$v down erased group attendance history"; fi
      grep -q "assignment_events" "$WORK/refuse.log" || { cat "$WORK/refuse.log"; fail "$v refused for another reason"; }
      echo "   refused (assignment_events) OK"
      sql -c "DELETE FROM assignment_events WHERE conversation_id='77777777-7777-7777-7777-777777777777'"
      ;;
    000225_*)
      echo "== down $v must refuse while a quick reply exists"
      sql -c "INSERT INTO quick_replies(tenant_id, shortcut, title, body) VALUES ('$T','seq-qr','t','b')"
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse.log" 2>&1; then fail "$v down dropped a quick reply"; fi
      grep -q "quick replies exist" "$WORK/refuse.log" || { cat "$WORK/refuse.log"; fail "$v refused for another reason"; }
      echo "   refused (quick replies exist) OK"
      sql -c "DELETE FROM quick_replies WHERE shortcut='seq-qr'"
      ;;
    000222_*)
      echo "== down $v must refuse while a first-administrator invitation is pending"
      sql -c "INSERT INTO membership_invitations(tenant_id, email, role_id, token_hash, created_by, expires_at, first_admin)
              SELECT '$T','first-admin@invalid', id, 'seq-first-admin', '$U', now() + interval '1 day', true FROM roles WHERE key='tenant_admin' AND tenant_id IS NULL"
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse.log" 2>&1; then fail "$v down dropped a pending first-administrator invitation's marker"; fi
      grep -q "pending first-administrator invitation" "$WORK/refuse.log" || { cat "$WORK/refuse.log"; fail "$v refused for another reason"; }
      echo "   refused (pending first-administrator invitation) OK"
      sql -c "DELETE FROM membership_invitations WHERE token_hash='seq-first-admin'"
      ;;
  esac
  echo "== down $v"
  mig "$PWD/migrations" down "$v" | tail -1
done

dump > "$WORK/after.sql"
if ! diff -q "$WORK/baseline.sql" "$WORK/after.sql" >/dev/null; then
  diff "$WORK/baseline.sql" "$WORK/after.sql" | head -30
  fail "schema after rolling back to $BASE differs from the baseline"
fi
AFTER=$(counts)
[ "$AFTER" = "$BEFORE" ] || fail "data after rolling back differs: $BEFORE -> $AFTER"
SCOPES_AFTER=$(sql -c "SELECT string_agg(service_scope::text, ' | ' ORDER BY tenant_id) FROM hub_tenant_service_contracts")
[ "$SCOPES_AFTER" = "$SCOPES_BEFORE" ] || fail "contract scopes after rolling back: $SCOPES_BEFORE -> $SCOPES_AFTER"
[ "$(grants)" = "$GRANTS_BEFORE" ] || fail "grants after rolling back: $GRANTS_BEFORE -> $(grants)"
echo "   back at $BASE: identical schema, data intact ($AFTER)"

echo "== clean install (every migration on an empty database)"
sql -c "DROP SCHEMA public CASCADE; CREATE SCHEMA public;" >/dev/null
mig "$PWD/migrations" up | tail -1
echo "PASS: $BASE -> $(echo "$NEWER" | tail -1) upgrade with data, guarded downs back to the baseline, clean install"
