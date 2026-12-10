#!/usr/bin/env bash
# CP.09 — legal hold x media-backup prune on a REAL PostgreSQL (throwaway container, the production migrations): proves that scripts/backup-omnira-media.sh never prunes a
# backup copy of evidence under a legal hold, whatever the order of events, because the prune takes the SAME per-tenant advisory lock the application's erasure takes and that the
# BEFORE INSERT trigger of retention_legal_holds takes (migration 239). The external disk is a temp directory; the "cloud" is a temp directory behind a real rclone crypt remote;
# nothing touches the network, the operator's config or any real media.
#   scripts/test-backup-media-hold-pg.sh        (needs docker + the postgres:16-alpine image + rclone; ~1-2 minutes)
set -uo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD
WORK=$(mktemp -d)
PG=bkhold-$$-pg
cleanup() { chmod -R u+rwx "$WORK" 2>/dev/null; rm -rf "$WORK"; docker rm -fv "$PG" >/dev/null 2>&1; }
trap cleanup EXIT

pass=0; fail=0
check() { if [ "$2" = "$3" ]; then echo "PASS: $1"; pass=$((pass + 1)); else echo "FAIL: $1 (got '$2', want '$3')"; fail=$((fail + 1)); fi; }
contains() { if printf '%s' "$2" | grep -qF -- "$3"; then echo "PASS: $1"; pass=$((pass + 1)); else echo "FAIL: $1 (missing '$3' in: $2)"; fail=$((fail + 1)); fi; }
exists() { [ -e "$1" ] && echo yes || echo no; }

echo "== throwaway PostgreSQL + production migrations"
docker run -d --name "$PG" --label omnira.test=backup-hold -e POSTGRES_USER=omnira -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=journeys postgres:16-alpine >/dev/null
for _ in $(seq 1 90); do [ "$(docker logs "$PG" 2>&1 | grep -c 'ready to accept connections')" -ge 2 ] && break; sleep 1; done
KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
docker run --rm --network "container:$PG" -v "$ROOT/migrations:/migrations:ro" -v "$ROOT/tools:/tools:ro" -e PGHOST=127.0.0.1 -e PGUSER=omnira -e PGPASSWORD=pw -e PGDATABASE=journeys \
  -e OMNIRA_SESSION_CTX_KEY="$KEY" -e SESSION_CTX_MODE=enforce postgres:16-alpine sh /tools/migrate-sql.sh up 2>&1 | tail -1
P() { docker exec -i "$PG" psql -U omnira -d journeys -X -q -At -v ON_ERROR_STOP=1 "$@"; }
uuid() { cat /proc/sys/kernel/random/uuid; }

# ---- fixtures: tenants K3G (long retention) and OTHER, each with a held-able conversation and a free one
TK=$(uuid); TO=$(uuid)
P -c "INSERT INTO tenants (id, legal_name, status) VALUES ('$TK','K3G','active'), ('$TO','Outra','active')" >/dev/null
conv() { # tenant -> conversation id
  local c ct; c=$(uuid); ct=$(uuid)
  P -c "INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ('$ct','$1','Cliente','+55959911$((RANDOM % 9000 + 1000))')" >/dev/null
  P -c "INSERT INTO conversations (id, tenant_id, contact_id) VALUES ('$c','$1','$ct')" >/dev/null
  echo "$c"
}
media() { # tenant conversation purged(0|1) -> media id
  local m id; id=$(uuid)
  m=$(P -c "INSERT INTO messages (tenant_id, conversation_id, direction, body, status) VALUES ('$1','$2','inbound','com anexo','received') RETURNING id")
  P -c "INSERT INTO message_media(id,tenant_id,message_id,status,kind,mime,size_bytes,sha256,file_purged_at) VALUES('$id','$1','$m','clean','image','image/png',8,'$(printf 'a%.0s' $(seq 1 64))',CASE WHEN $3 = 1 THEN now() END)" >/dev/null
  echo "$id"
}
hold() { P -c "INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason) VALUES ('$1','conversation','$2','$3')" >/dev/null; }
holds() { P -c "SELECT count(*) FROM retention_legal_holds WHERE reason = '$1'"; }

SRC=$WORK/media/clean; EXT=$WORK/usb; STATE=$WORK/state; EXTD=$EXT/Backup/omnira_media
mkdir -p "$SRC" "$EXTD" "$STATE"
mkf() { mkdir -p "$(dirname "$1")"; { printf 'EVIDENCE-%s\n' "$2"; head -c 2000 /dev/urandom; } > "$1"; touch -d "$3" "$1"; }
NOCLOUD=$WORK/none.conf
run() { env MEDIA_SRC="$SRC" STATE_DIR="$STATE" EXTERNAL_MOUNT="$EXT" EXTERNAL_MEDIA_DIR="$EXTD" REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF="${CLOUD_CONF:-$NOCLOUD}" BACKUP_CLOUD_REMOTE=omnira-backup \
  PG_CONTAINER="$PG" PG_OWNER=omnira DB_NAME=journeys MEDIA_BACKUP_PRUNE=on MEDIA_BACKUP_RETENTION_DAYS=90 "$@" "$ROOT/scripts/backup-omnira-media.sh" 2>&1; }
ago() { echo "$1 days ago"; }

# ===== 1. hold created WHILE the copy runs (a real hold inserted by the rsync wrapper after the copy): the list is read under the lock, after it =====
C1=$(conv "$TK"); M1=$(media "$TK" "$C1" 1)               # the source file was purged long ago; only the backup copy exists
mkf "$EXTD/$TK/$M1" one "$(ago 200)"
REAL_RSYNC=$(command -v rsync); mkdir -p "$WORK/fakebin"
cat > "$WORK/fakebin/rsync" <<EOT
#!/bin/bash
"$REAL_RSYNC" "\$@"; rc=\$?
docker exec -i $PG psql -U omnira -d journeys -X -q -c "INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason) VALUES ('$TK','conversation','$C1','hold during copy')" >/dev/null
exit \$rc
EOT
chmod +x "$WORK/fakebin/rsync"
mkf "$SRC/$TK/recent" r "$(ago 1)"
out=$(PATH="$WORK/fakebin:$PATH" run)
check "1. hold created during the copy: the run succeeds" "$(holds 'hold during copy')" "1"
check "1. the backup copy of the held file survives" "$(exists "$EXTD/$TK/$M1")" "yes"
contains "1. the run reports all candidates were under a legal hold" "$out" "all under a legal hold"

# ===== 2. a hold transaction is OPEN (lock taken, not yet committed) when the prune starts: the prune waits for the commit, then reads the list WITH the hold =====
C2=$(conv "$TK"); M2=$(media "$TK" "$C2" 1); mkf "$EXTD/$TK/$M2" two "$(ago 200)"
( P -c "BEGIN; INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason) VALUES ('$TK','conversation','$C2','open tx'); SELECT pg_sleep(6); COMMIT;" >/dev/null ) &
HOLDER=$!
sleep 2
t0=$(date +%s); out=$(run); t1=$(date +%s)
wait "$HOLDER"
check "2. the hold committed" "$(holds 'open tx')" "1"
check "2. the prune WAITED for the open hold transaction (>= 3 s)" "$([ $((t1 - t0)) -ge 3 ] && echo yes || echo no)" "yes"
check "2. the file under the just-committed hold survives" "$(exists "$EXTD/$TK/$M2")" "yes"

# ===== 3. the prune holds the lock and a hold arrives DURING it: the hold waits until the prune is over (the file was out of retention when it was removed) =====
C3=$(conv "$TK"); M3=$(media "$TK" "$C3" 1); mkf "$EXTD/$TK/$M3" three "$(ago 200)"
run BACKUP_TEST_SLEEP_AFTER_LOCK=7 > "$WORK/run3.log" &
RUNNER=$!
for _ in $(seq 1 40); do [ "$(P -c "SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND granted")" -ge 1 ] && break; sleep 0.5; done
( P -c "INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason) VALUES ('$TK','conversation','$C3','during prune')" >/dev/null; date +%s > "$WORK/hold3.done" ) &
HOLDER=$!
sleep 3
check "3. while the prune holds the lock the hold has NOT been created yet" "$(holds 'during prune')" "0"
check "3. and the file is still there (the deletion happens after the pause)" "$(exists "$EXTD/$TK/$M3")" "yes"
wait "$RUNNER"; wait "$HOLDER"
check "3. the hold was created once the prune released the lock" "$(holds 'during prune')" "1"
check "3. the file that was out of retention when it was pruned is gone (a hold created afterwards cannot reach it)" "$(exists "$EXTD/$TK/$M3")" "no"
contains "3. the run reports the hold reference has no copy left" "$(run)" "NO copy in any store"

# ===== 4. a hold created AFTER the source was purged, the backup copy still exists: protected, and recoverable bit for bit =====
C4=$(conv "$TK"); M4=$(media "$TK" "$C4" 1)
mkf "$EXTD/$TK/$M4" four "$(ago 120)"; SUM=$(sha256sum "$EXTD/$TK/$M4" | cut -d' ' -f1)
hold "$TK" "$C4" "after source purge"
out=$(run MEDIA_BACKUP_RETENTION_DAYS=35)                 # the copy is far past a 35-day retention
check "4. hold after the source purge: the backup copy survives" "$(exists "$EXTD/$TK/$M4")" "yes"
mkdir -p "$WORK/restore"; cp "$EXTD/$TK/$M4" "$WORK/restore/$M4"
check "4. the protected file is recovered from the backup bit for bit" "$(sha256sum "$WORK/restore/$M4" | cut -d' ' -f1)" "$SUM"
P -c "UPDATE retention_legal_holds SET released_at = now() WHERE reason = 'after source purge'" >/dev/null
out=$(run MEDIA_BACKUP_RETENTION_DAYS=35)
check "4. once the hold is released the copy ages out like any other" "$(exists "$EXTD/$TK/$M4")" "no"

# ===== 5. failures to ask: nothing is pruned =====
C5=$(conv "$TK"); M5=$(media "$TK" "$C5" 1); mkf "$EXTD/$TK/$M5" five "$(ago 200)"
out=$(run DB_NAME=no_such_database)
contains "5. database unreachable (the list/lock cannot be obtained): the prune is skipped" "$out" "prune SKIPPED"
check "5. nothing deleted blind (database failure)" "$(exists "$EXTD/$TK/$M5")" "yes"
( P -c "BEGIN; INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason) VALUES ('$TK','conversation','$C5','slow hold'); SELECT pg_sleep(8); COMMIT;" >/dev/null ) &
HOLDER=$!; sleep 1
out=$(run BACKUP_LOCK_TIMEOUT_SECONDS=2)
wait "$HOLDER"
contains "5. the lock cannot be taken within the timeout: the prune is skipped" "$out" "could not take the retention lock"
check "5. nothing deleted blind (lock timeout)" "$(exists "$EXTD/$TK/$M5")" "yes"
P -c "UPDATE retention_legal_holds SET released_at = now() WHERE reason = 'slow hold'" >/dev/null
out=$(run MEDIA_BACKUP_RETENTION_DAYS=90 PG_CONTAINER=no-such-container)
contains "5. database container absent: the list is unavailable and nothing is pruned" "$out" "legal hold list UNAVAILABLE"
check "5. nothing deleted blind (no container)" "$(exists "$EXTD/$TK/$M5")" "yes"

# ===== 6. partial failure of the deletion: the rest is pruned, the failure is reported (exit 3), the held file is untouched =====
if [ "$(id -u)" != 0 ]; then
  C6=$(conv "$TO"); M6=$(media "$TO" "$C6" 1); M6b=$(media "$TO" "$C6" 1); C6k=$(conv "$TK"); M6k=$(media "$TK" "$C6k" 1)
  mkf "$EXTD/$TO/$M6" six "$(ago 200)"; mkf "$EXTD/$TO/$M6b" sixb "$(ago 200)"; mkf "$EXTD/$TK/$M6k" sixk "$(ago 200)"
  hold "$TO" "$C6" "tenant OTHER held"
  C6f=$(conv "$TO"); M6f=$(media "$TO" "$C6f" 1); mkf "$EXTD/$TO/$M6f" sixf "$(ago 200)"
  chmod 555 "$EXTD/$TO"                                    # rm in the OTHER tenant's directory fails
  out=$(run); rc=$?
  chmod 755 "$EXTD/$TO"
  check "6. partial failure: exit code 3" "$rc" "3"
  contains "6. the failure is named" "$out" "FAILED to remove"
  check "6. a file in another directory is still pruned" "$(exists "$EXTD/$TK/$M6k")" "no"
  check "6. the held file is untouched" "$(exists "$EXTD/$TO/$M6")" "yes"
  check "6. the file that could not be removed stays (and is reported)" "$(exists "$EXTD/$TO/$M6f")" "yes"
  out=$(run); rc=$?
  check "6. the next run (permissions fixed) finishes the job" "$(exists "$EXTD/$TO/$M6f")" "no"
else
  echo "SKIP: 6. partial deletion failure (running as root: chmod does not stop rm)"
fi

# ===== 7. per-tenant retention: K3G keeps 210 days in the backup, the others stay at the global 90 =====
C7k=$(conv "$TK"); M7k=$(media "$TK" "$C7k" 1); C7o=$(conv "$TO"); M7o=$(media "$TO" "$C7o" 1)
mkf "$EXTD/$TK/$M7k" sevenk "$(ago 150)"; mkf "$EXTD/$TO/$M7o" sevenO "$(ago 150)"
out=$(run MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT="$TK:210")
check "7. K3G file (150 days, retention 210) is kept" "$(exists "$EXTD/$TK/$M7k")" "yes"
check "7. the other tenant's file (150 days, global 90) is pruned" "$(exists "$EXTD/$TO/$M7o")" "no"
out=$(run MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT="$TK:20"); rc=$?
check "7. a per-tenant retention under 35 days aborts the run" "$rc" "1"

# ===== 9. the lock session DIES after the list was read (backend terminated) and a hold is created meanwhile: nothing more is deleted (Codex review) =====
CS=(); for i in 1 2 3 4 5; do c=$(conv "$TK"); m=$(media "$TK" "$c" 1); mkf "$EXTD/$TK/$m" "nine$i" "$(ago 200)"; CS+=("$c:$m"); done
{ run BACKUP_TEST_SLEEP_AFTER_LOCK=6 > "$WORK/run9.log"; echo $? > "$WORK/run9.rc"; } &
RUNNER=$!
for _ in $(seq 1 40); do [ "$(P -c "SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND granted")" -ge 1 ] && break; sleep 0.5; done
P -c "SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype='advisory' AND granted" >/dev/null
hold "$TK" "${CS[2]%%:*}" "lost session"                  # the lock is free now: this hold commits at once
wait "$RUNNER"
left=0; for e in "${CS[@]}"; do [ -e "$EXTD/$TK/${e##*:}" ] && left=$((left + 1)); done
check "9. the hold created after the session died committed" "$(holds 'lost session')" "1"
check "9. none of the 5 candidates was deleted (the held one included)" "$left" "5"
contains "9. the loss of the lock session is reported" "$(cat "$WORK/run9.log")" "lock session"
check "9. the run ends as a partial failure (exit 3)" "$(cat "$WORK/run9.rc")" "3"

# ===== 10. a static hold list is refused outside the test mode =====
printf '' > "$WORK/static-held.txt"
out=$(run HELD_PATHS_FILE="$WORK/static-held.txt"); rc=$?
check "10. HELD_PATHS_FILE without BACKUP_TEST_MODE aborts the run (exit 1)" "$rc" "1"
contains "10. the refusal is explained" "$out" "accepted only for tests"
check "10. nothing was deleted" "$(exists "$EXTD/$TK/${CS[0]##*:}")" "yes"

# ===== 8. the encrypted cloud copy goes through the same lock =====
REAL_RCLONE=$(command -v rclone)
if [ -n "$REAL_RCLONE" ]; then
  CLOUD=$WORK/cloud; mkdir -p "$CLOUD"
  CLOUD_CONF=$WORK/rclone.conf
  cat > "$CLOUD_CONF" <<EOT
[omnira-backup]
type = crypt
remote = $CLOUD
password = $(printf 'pw-one' | "$REAL_RCLONE" obscure -)
password2 = $(printf 'pw-two' | "$REAL_RCLONE" obscure -)
EOT
  chmod 600 "$CLOUD_CONF"
  rm -rf "$EXTD"; mkdir -p "$EXTD"
  C8=$(conv "$TK"); M8h=$(media "$TK" "$C8" 0); C8f=$(conv "$TK"); M8f=$(media "$TK" "$C8f" 0)
  mkf "$SRC/$TK/$M8h" eighth "$(ago 200)"; mkf "$SRC/$TK/$M8f" eightf "$(ago 200)"
  hold "$TK" "$C8" "cloud held"
  out=$(CLOUD_CONF=$CLOUD_CONF run)
  contains "8. the cloud prune ran under the lock" "$out" "media cloud prune done"
  n=$(find "$CLOUD" -type f | wc -l)
  check "8. the cloud keeps the held file and the recent one, and drops the free old one" "$n" "2"
  rm -rf "$SRC/$TK/$M8h"                                   # the source is purged; the cloud copy is now the only one
  out=$(CLOUD_CONF=$CLOUD_CONF run MEDIA_BACKUP_RETENTION_DAYS=35)
  check "8. with the source purged the held file is still in the cloud" "$(find "$CLOUD" -type f | wc -l)" "2"
  mkdir -p "$WORK/restore-cloud"
  RCLONE_CONFIG="$CLOUD_CONF" "$REAL_RCLONE" copy "omnira-backup:omnira_media/$TK/$M8h" "$WORK/restore-cloud" >/dev/null 2>&1
  check "8. the protected file is recovered from the encrypted cloud copy" "$(head -c 40 "$WORK/restore-cloud/$M8h" 2>/dev/null | head -1)" "EVIDENCE-eighth"
else
  echo "SKIP: 8. rclone is not installed"
fi

# ===== 11. the prune is OFF BY DEFAULT even with the database reachable and nothing held (owner decision: no residual accepted) =====
C11=$(conv "$TO"); M11=$(media "$TO" "$C11" 1); mkf "$EXTD/$TO/$M11" eleven "$(ago 400)"
out=$(run MEDIA_BACKUP_PRUNE=off)
check "11. MEDIA_BACKUP_PRUNE=off: the 400-day copy survives with the database up and no hold" "$(exists "$EXTD/$TO/$M11")" "yes"
contains "11. the disabled prune is announced" "$out" "prune DISABLED"
out=$(run)                                                  # the helper turns it on explicitly
check "11. with the explicit opt-in the same copy is pruned (no hold on it)" "$(exists "$EXTD/$TO/$M11")" "no"

echo
echo "passed: $pass  failed: $fail"
[ "$fail" = 0 ]
