#!/usr/bin/env bash
# Proves the group migrations of the simplification branch on a throwaway Postgres (never the real database):
#   1. a database at the BASELINE (every migration up to $BASE) with representative data is upgraded through the rest;
#   2. the backfill of 000208 classifies existing groups correctly and no row of the existing data is lost;
#   3. down of each newer migration is refused while it would erase history, and succeeds once it would not;
#   4. after rolling back to the baseline the schema is identical to the baseline and the data is intact;
#   5. a clean install (every migration on an empty database) succeeds.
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
    -e PGHOST=127.0.0.1 -e PGUSER=omnira -e PGPASSWORD=pw -e PGDATABASE=seq postgres:16-alpine sh /tools/migrate-sql.sh "$@"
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
SQL
SCOPES_BEFORE=$(sql -c "SELECT string_agg(service_scope::text, ' | ' ORDER BY tenant_id) FROM hub_tenant_service_contracts")
BEFORE=$(counts); echo "   counts groups/group_messages/conversations/messages/audit = $BEFORE"

echo "== upgrade: $BASE -> $(echo "$NEWER" | tail -1)"
mig "$PWD/migrations" up | tail -1
[ "$(counts)" = "$BEFORE" ] || fail "existing rows changed by the upgrade: $BEFORE -> $(counts)"
got=$(sql -c "SELECT string_agg(name||'='||reading_state, ', ' ORDER BY provider_group_id) FROM wa_groups")
want="Ligado=enabled, Desligado pelo admin=excluded, Desligado (auditoria)=excluded, Nunca decidido=pending"
[ "$got" = "$want" ] || fail "000208 backfill: $got (want $want)"
echo "   backfill OK: $got"
got=$(sql -c "SELECT string_agg(COALESCE(service_scope->>'queues','-'), ',' ORDER BY tenant_id) FROM hub_tenant_service_contracts")
[ "$got" = "legacy_all,listed,none,-" ] || fail "000216 markers: $got (want legacy_all,listed,none,-)"
echo "   000216 markers OK: $got (no list = legacy_all, kept every queue; malformed untouched, still denies)"

echo "== a group conversation with attendance history"
sql <<SQL
INSERT INTO conversations(id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, automation_mode)
  VALUES ('77777777-7777-7777-7777-777777777777','$T','$G_ON','$C','group','Ligado','open','none');
INSERT INTO assignment_events(tenant_id, conversation_id, to_user_id, changed_by, reason)
  VALUES ('$T','77777777-7777-7777-7777-777777777777','$U','$U','claim');
SQL

for v in $(echo "$NEWER" | sort -r); do
  case "$v" in
    000209_*)
      echo "== down $v must refuse while history hangs off a group conversation"
      if mig "$PWD/migrations" down "$v" >"$WORK/refuse.log" 2>&1; then fail "$v down erased group attendance history"; fi
      grep -q "assignment_events" "$WORK/refuse.log" || { cat "$WORK/refuse.log"; fail "$v refused for another reason"; }
      echo "   refused (assignment_events) OK"
      sql -c "DELETE FROM assignment_events WHERE conversation_id='77777777-7777-7777-7777-777777777777'"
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
echo "   back at $BASE: identical schema, data intact ($AFTER)"

echo "== clean install (every migration on an empty database)"
sql -c "DROP SCHEMA public CASCADE; CREATE SCHEMA public;" >/dev/null
mig "$PWD/migrations" up | tail -1
echo "PASS: $BASE -> $(echo "$NEWER" | tail -1) upgrade with data, guarded downs back to the baseline, clean install"
