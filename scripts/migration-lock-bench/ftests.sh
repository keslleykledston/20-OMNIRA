#!/bin/bash
# Failure tests of 000222 (and 000221) on a copy of t217b (scenario B: group conversations with twins already in messages).
# Each test runs the migration exactly like tools/migrate-sql.sh: psql -1 -f <file> -c "INSERT INTO schema_migrations ...".
set -u
C=omnira-miglocks-bench
P() { docker exec -i $C psql -U omnira -X -tA -v ON_ERROR_STOP=1 "$@"; }
up() { # up <db> <version> [extra psql args]
  local db=$1 v=$2; shift 2
  docker exec $C psql -U omnira -d $db -X -q -v ON_ERROR_STOP=1 -1 "$@" -f /mig/$v.up.sql -c "INSERT INTO schema_migrations(version) VALUES ('$v')" 2>&1 | grep -v '^$'
  return ${PIPESTATUS[0]}
}
down() { local db=$1 v=$2
  docker exec $C psql -U omnira -d $db -X -q -v ON_ERROR_STOP=1 -1 -f /mig/$v.down.sql -c "DELETE FROM schema_migrations WHERE version='$v'" 2>&1 | grep -v '^$'
  return ${PIPESTATUS[0]}
}
state() { # fingerprint: ledger, schema bits that 000222 adds, row counts, dependents per side
  P -d $1 -c "SELECT 'ledger=' || max(version) FROM schema_migrations" \
    -c "SELECT 'wgm.message_id col=' || EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='wa_group_messages' AND column_name='message_id')
              || ' view=' || EXISTS (SELECT 1 FROM pg_views WHERE viewname='group_message_log')
              || ' trigger=' || EXISTS (SELECT 1 FROM pg_trigger WHERE tgname='messages_group_persisted_event')
              || ' idx218=' || EXISTS (SELECT 1 FROM pg_class WHERE relname='messages_group_sender_idx')" \
    -c "SELECT 'rows messages=' || (SELECT count(*) FROM messages) || ' wgm=' || (SELECT count(*) FROM wa_group_messages)
              || ' jobs=' || (SELECT count(*) FROM intelligence_jobs) || ' routing=' || (SELECT count(*) FROM routing_decisions)
              || ' sugg=' || (SELECT count(*) FROM wa_group_message_suggestions) || ' quotes=' || (SELECT count(*) FROM messages WHERE reply_to_message_id IS NOT NULL)
              || ' media=' || (SELECT count(*) FROM messages WHERE media_ref <> '')" \
    -c "SELECT 'deps on capture: jobs=' || (SELECT count(*) FROM intelligence_jobs WHERE group_message_id IS NOT NULL)
              || ' routing=' || (SELECT count(*) FROM routing_decisions WHERE group_message_id IS NOT NULL)
              || ' sugg=' || (SELECT count(*) FROM wa_group_message_suggestions WHERE group_message_id IS NOT NULL)
              || ' | on messages: jobs=' || (SELECT count(*) FROM intelligence_jobs WHERE message_id IS NOT NULL)
              || ' routing=' || (SELECT count(*) FROM routing_decisions WHERE message_id IS NOT NULL)"
  P -d $1 -c "SELECT 'promoted=' || count(*) FROM wa_group_messages WHERE message_id IS NOT NULL" 2>/dev/null || echo "promoted=n/a (no column)"
}
fresh() { P -d bench -c "DROP DATABASE IF EXISTS $1" -c "CREATE DATABASE $1 TEMPLATE t217b" >/dev/null; }

echo "######## F0 reference: 218+219 up on scenario B, integrity, then down 219, down 218, up again"
fresh f0
state f0 > /tmp/f0.before; cat /tmp/f0.before
up f0 000221_group_author_for_delegate && echo "218 up ok"
t0=$(date +%s%N); up f0 000222_group_messages_single_store && echo "219 up ok in $(( ($(date +%s%N) - t0) / 1000000 )) ms"
state f0
echo "-- FK/integrity after up (every promoted row points at an existing group message of the same group; no dependent left on a promoted capture)"
P -d f0 -c "SELECT 'promoted pointing at a non-group or other-group message=' || count(*) FROM wa_group_messages gm LEFT JOIN messages m ON m.tenant_id=gm.tenant_id AND m.id=gm.message_id
              LEFT JOIN conversations c ON c.tenant_id=m.tenant_id AND c.id=m.conversation_id
             WHERE gm.message_id IS NOT NULL AND (m.id IS NULL OR NOT m.in_group_conversation OR c.wa_group_id IS DISTINCT FROM gm.group_id)" \
        -c "SELECT 'dependents still on a promoted capture=' || ((SELECT count(*) FROM intelligence_jobs j JOIN wa_group_messages g ON g.tenant_id=j.tenant_id AND g.id=j.group_message_id WHERE g.message_id IS NOT NULL)
              + (SELECT count(*) FROM routing_decisions d JOIN wa_group_messages g ON g.tenant_id=d.tenant_id AND g.id=d.group_message_id WHERE g.message_id IS NOT NULL)
              + (SELECT count(*) FROM wa_group_message_suggestions s JOIN wa_group_messages g ON g.tenant_id=s.tenant_id AND g.id=s.group_message_id WHERE g.message_id IS NOT NULL))" \
        -c "SELECT 'group_message_log rows=' || count(*) || ' (capture not promoted + conversation)' FROM group_message_log" \
        -c "SELECT 'orphan quotes=' || count(*) FROM messages m WHERE reply_to_message_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM messages q WHERE q.tenant_id=m.tenant_id AND q.id=m.reply_to_message_id)"
echo "-- invalid constraints (should be none)"; P -d f0 -c "SELECT conrelid::regclass||'.'||conname FROM pg_constraint WHERE NOT convalidated"
down f0 000222_group_messages_single_store && echo "219 down ok"
down f0 000221_group_author_for_delegate && echo "218 down ok"
state f0 > /tmp/f0.after; cat /tmp/f0.after
diff <(grep -v promoted /tmp/f0.before) <(grep -v promoted /tmp/f0.after) && echo "F0: state after down == state before up (ledger, schema bits, counts, dependents)"
up f0 000221_group_author_for_delegate && up f0 000222_group_messages_single_store && echo "F0: re-up after down ok"; state f0 | grep -E "promoted|deps"

echo "######## F1 session killed in the middle of 000222 (pg_terminate_backend)"
fresh f1; up f1 000221_group_author_for_delegate >/dev/null
( sleep ${KILL_AFTER:-1.0}; P -d f1 -c "SELECT 'killed ' || pg_terminate_backend(pid) || ' at: ' || left(query, 60) FROM pg_stat_activity WHERE datname='f1' AND application_name='psql' AND pid <> pg_backend_pid() AND state <> 'idle'" ) &
up f1 000222_group_messages_single_store; echo "F1 rc=$?"; wait
state f1
up f1 000222_group_messages_single_store && echo "F1: rerun after kill ok"; state f1 | grep -E "ledger|promoted"

echo "######## F2 statement_timeout hits 000222"
fresh f2; up f2 000221_group_author_for_delegate >/dev/null
docker exec -e PGOPTIONS="-c statement_timeout=300ms" $C psql -U omnira -d f2 -X -q -v ON_ERROR_STOP=1 -1 -f /mig/000222_group_messages_single_store.up.sql -c "INSERT INTO schema_migrations(version) VALUES ('000222_group_messages_single_store')" 2>&1 | grep -E "ERROR|canceling" ; echo "F2 rc=${PIPESTATUS[0]}"
state f2 | grep -E "ledger|wgm.message_id"
up f2 000222_group_messages_single_store && echo "F2: rerun ok"

echo "######## F3 lock_timeout: a writer transaction holds messages open; the migration gives up instead of queueing everyone behind it"
fresh f3; up f3 000221_group_author_for_delegate >/dev/null
docker exec $C psql -U omnira -d f3 -X -q -c "BEGIN" -c "INSERT INTO messages(tenant_id, conversation_id, direction, body, channel_connection_id) SELECT tenant_id, id, 'inbound', 'tx aberta', channel_connection_id FROM conversations WHERE status='open' AND wa_group_id IS NULL LIMIT 1" -c "SELECT pg_sleep(20)" -c "COMMIT" >/dev/null 2>&1 &
sleep 2
t0=$(date +%s%N)
docker exec -e PGOPTIONS="-c lock_timeout=3s" $C psql -U omnira -d f3 -X -q -v ON_ERROR_STOP=1 -1 -f /mig/000222_group_messages_single_store.up.sql -c "INSERT INTO schema_migrations(version) VALUES ('000222_group_messages_single_store')" 2>&1 | grep -E "ERROR" ; echo "F3 rc=${PIPESTATUS[0]} after $(( ($(date +%s%N) - t0) / 1000000 )) ms"
state f3 | grep -E "ledger|wgm.message_id"
wait
up f3 000222_group_messages_single_store && echo "F3: rerun once the writer finished ok"
for d in f0 f1 f2 f3; do P -d bench -c "DROP DATABASE $d" >/dev/null; done
