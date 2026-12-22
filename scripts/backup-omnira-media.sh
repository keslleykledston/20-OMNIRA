#!/usr/bin/env bash
# Backs up the inbound media files that passed the antivirus (ADR-0016): only <media>/clean, never quarantine.
# WAHA deletes its own copy within minutes, so after capture this directory is the ONLY copy of each file; the
# database dump holds only state and hashes. Files never change once cleared, so every copy is incremental
# (--ignore-existing) and verified by checksum.
#
# Destinations (each optional, each independent, none may fail the other):
#   1. external disk  $EXTERNAL_MOUNT/Backup/omnira_media   (rsync; skipped when the disk is not mounted)
#   2. Google Drive   $BACKUP_CLOUD_REMOTE:omnira_media     (rclone crypt, client-side encrypted; same config and
#                                                            library as the database dumps)
# Retention on both: MEDIA_BACKUP_RETENTION_DAYS (default 90 = the 60-day file retention plus 30 days of margin).
# Audio is kept 120 to 180 days (migration 250): before turning the prune on, set it to 210 or more, or the copy of an audio goes before the original.
# Per-tenant retention: MEDIA_BACKUP_RETENTION_DAYS is GLOBAL (every tenant shares this one backup). A tenant that keeps its media longer (K3G: 180 days => 210 here) must not drag the
# others along (their 60-day promise would become 210 days in the backup), so MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT="<tenant-uuid>:210,<tenant-uuid>:150" overrides the age for those tenants only.
# PRUNE IS OFF BY DEFAULT (CP.09, owner decision): MEDIA_BACKUP_PRUNE=on is required for any removal from a backup copy. The serialization below closes the creation-vs-prune race except for one
# residual that no session lock can close against an external disk/cloud: between the server's answer (the lock session is still alive) and the unlink/rclone call of the ONE file in progress
# (milliseconds), a backend death plus a hold commit in that very instant would lose that copy. The owner does NOT accept a risk of losing a protected evidence, so until a durable prune state in the
# database exists the prune stays disabled: copies and verification keep running, nothing is ever removed from the backup, and the growth is recorded in $STATE_DIR/storage-growth.tsv.
# LEGAL HOLD (CP.09): a file under an active legal hold (tenant-wide or on its conversation: retention_media_held) is NEVER pruned from either copy, however old, whether or not the source
# file still exists (a hold created AFTER the source was purged still protects the backup copy: the message_media row outlives the file). The prune is SERIALIZED with hold creation by the very
# lock the application's erasure uses (pg_advisory_lock 'omnira.retention.<tenant>', taken by the BEFORE INSERT trigger of retention_legal_holds): the script takes it for every tenant it is about to
# prune, reads the list of held files WHILE holding it, deletes, and only then releases it. A hold either commits before (listed, protected) or waits until the prune is over (the file was
# legitimately out of retention when it was removed). If the lock or the list cannot be obtained, nothing is pruned (a backup copy is never deleted blind); copying and verifying still run.
# The list comes from the database (PG_CONTAINER, PG_OWNER, DB_NAME; scripts/sql/held-media-paths.sql); HELD_PATHS_FILE (a static list, no lock) is refused unless BACKUP_TEST_MODE=1. A hold reference that has no
# copy in any store (source purged, backups aged out or never made) is reported: the hold cannot preserve evidence that no longer exists anywhere.
# Markers in $STATE_DIR (.external-last-ok / .cloud-last-ok) feed scripts/backup-media-check.sh.
#
# Usage (cron, hourly at :35):
#   cd /path/to/OMNIRA && ./scripts/backup-omnira-media.sh >> backups/omnira_media/backup.log 2>&1
# BACKUP_LOCK_TIMEOUT_SECONDS (default 60): how long to wait for a hold being created before giving up (nothing is pruned then).
# Test knobs: BACKUP_TEST_MODE=1 (required for HELD_PATHS_FILE) MEDIA_SRC STATE_DIR EXTERNAL_MOUNT REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF BACKUP_TEST_SLEEP_AFTER_LOCK=<seconds> (pause while the lock is held, to race a hold against the prune).
# CONTRACT MARKER (HML.05): the update process (scripts/backup-media-prereq-check.sh, called by omnira-updatectl/omnira-update-agent before the schema that carries retention_legal_holds
# - migration 239 - is applied, and again on rollback) decides whether the INSTALLED copy of this script is the hold-aware one. The old script (find -mtime +N -delete, no notion of a hold)
# has neither this line nor --self-check, so it can never pass. Raise MEDIA_BACKUP_CONTRACT only together with the checker's required contract.
#   scripts/backup-omnira-media.sh --self-check   prints ONE stable line and exits 0, before any side effect (no mkdir, no lock, no read of the media, no database, no network)
MEDIA_BACKUP_CONTRACT=2
DISK_ALERT_PCT=85
case "${1:-}" in
  --version | --self-check)
    echo "omnira-media-backup contract=$MEDIA_BACKUP_CONTRACT prune_default=off prune_mode=${MEDIA_BACKUP_PRUNE:-off} capabilities=hold,prune-lock,storage-growth,disk-alert-$DISK_ALERT_PCT disk_alert_pct=$DISK_ALERT_PCT"
    exit 0 ;;
esac
set -uo pipefail
cd "$(dirname "$0")/.."

MEDIA_SRC=${MEDIA_SRC:-/opt/omnira-media/clean}
STATE_DIR=${STATE_DIR:-backups/omnira_media}
EXTERNAL_MOUNT=${EXTERNAL_MOUNT:-/mnt/omnira-backup-external}
EXTERNAL_MEDIA_DIR=${EXTERNAL_MEDIA_DIR:-$EXTERNAL_MOUNT/Backup/omnira_media}
REQUIRE_MOUNTPOINT=${REQUIRE_MOUNTPOINT:-1}
RETENTION_DAYS=${MEDIA_BACKUP_RETENTION_DAYS:-90}
VERIFY_RECENT_DAYS=${MEDIA_BACKUP_VERIFY_DAYS:-3}
export BACKUP_CLOUD_PATH=${BACKUP_CLOUD_PATH_MEDIA:-omnira_media}
PG_CONTAINER=${PG_CONTAINER:-omnira-postgres}
PG_OWNER=${PG_OWNER:-omnira}
DB_NAME=${DB_NAME:-omnira_dev}
HELD_PATHS_FILE=${HELD_PATHS_FILE:-}
TEST_MODE=${BACKUP_TEST_MODE:-0}
NLOCKS=0
RETENTION_BY_TENANT=${MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT:-}
PRUNE_MODE=${MEDIA_BACKUP_PRUNE:-off}   # DEFAULT OFF (CP.09): see the header; only the exact value 'on' enables the retention prune
SLEEP_AFTER_LOCK=${BACKUP_TEST_SLEEP_AFTER_LOCK:-0}
LOCK_TIMEOUT_SECONDS=${BACKUP_LOCK_TIMEOUT_SECONDS:-60}
PRUNE_FAILED=0

log() { echo "$(date +%Y-%m-%dT%H:%M:%S%z) $*"; }

mkdir -p "$STATE_DIR" 2>/dev/null || true
exec 9>"$STATE_DIR/.lock"
flock -n 9 || { log "== media backup SKIPPED: another run is in progress"; exit 0; }

case "$RETENTION_DAYS" in '' | *[!0-9]*) log "== media backup ABORTED: retention '$RETENTION_DAYS' is not a number" >&2; exit 1 ;; esac
if [ "$RETENTION_DAYS" -lt 35 ]; then
  log "== media backup ABORTED: refusing a retention under 35 days (files are kept 60 days)" >&2
  exit 1
fi

if [ -n "$HELD_PATHS_FILE" ] && [ "$TEST_MODE" != 1 ]; then
  log "== media backup ABORTED: HELD_PATHS_FILE is a static list WITHOUT the retention lock and is accepted only for tests (BACKUP_TEST_MODE=1); production reads the database" >&2
  exit 1
fi
for kv in $(echo "$RETENTION_BY_TENANT" | tr ',' ' '); do
  case "$kv" in
    [0-9a-fA-F]*-*:[0-9]*) d=${kv##*:}; case "$d" in ''|*[!0-9]*) d=0 ;; esac
      if [ "$d" -lt 35 ]; then log "== media backup ABORTED: per-tenant retention '$kv' is under 35 days" >&2; exit 1; fi ;;
    *) log "== media backup ABORTED: bad MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT entry '$kv' (want <tenant-uuid>:<days>)" >&2; exit 1 ;;
  esac
done

if [ ! -d "$MEDIA_SRC" ]; then
  log "== media backup SKIPPED: $MEDIA_SRC does not exist (media pipeline not enabled here)"
  exit 0
fi
count=$(find "$MEDIA_SRC" -type f | wc -l)
log "== media backup start: $count file(s) in $MEDIA_SRC"

# --- legal hold list: what must survive the prune ---------------------------------------------------------------
# Paths relative to the media area (<tenant>/<media id>), as the file store names them. HELD_KNOWN=0 means "could not be asked": nothing is pruned then.
HELD_LIST="$STATE_DIR/.held-paths"
HELD_KNOWN=0
# load_held: (re)reads the hold list into $HELD_LIST; returns 0 when it could be asked. It runs again RIGHT BEFORE each prune (a hold created while the copy/upload ran
# must protect its file: the window shrinks from the whole run - minutes to hours of rsync/upload - to the milliseconds between this read and the removal).
load_held() {
  if [ -n "$HELD_PATHS_FILE" ]; then
    [ -r "$HELD_PATHS_FILE" ] && cp "$HELD_PATHS_FILE" "$HELD_LIST.tmp" 2>/dev/null && mv "$HELD_LIST.tmp" "$HELD_LIST" && return 0
  elif docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
    if docker exec -i "$PG_CONTAINER" psql -U "$PG_OWNER" -d "$DB_NAME" -v ON_ERROR_STOP=1 -tA < "$(dirname "$0")/sql/held-media-paths.sql" > "$HELD_LIST.tmp" 2>/dev/null; then
      mv "$HELD_LIST.tmp" "$HELD_LIST"; return 0
    fi
  fi
  rm -f "$HELD_LIST.tmp"
  return 1
}
if load_held; then HELD_KNOWN=1; fi
if [ "$HELD_KNOWN" = 1 ]; then
  log "== legal hold list: $(grep -c . "$HELD_LIST" || true) file(s) protected from the prune"
else
  log "== legal hold list UNAVAILABLE (set HELD_PATHS_FILE or make $PG_CONTAINER reachable): backup copies will NOT be pruned this run" >&2
fi

# --- 1. external disk ------------------------------------------------------------------------------------------
external_ok=0
mounted=0
if [ "$REQUIRE_MOUNTPOINT" = 1 ]; then mountpoint -q "$EXTERNAL_MOUNT" 2>/dev/null && mounted=1; else [ -d "$EXTERNAL_MOUNT" ] && mounted=1; fi
if [ "$mounted" = 1 ]; then
  RSYNC_OPTS=(-rt --no-perms --no-owner --no-group --ignore-existing)
  if mkdir -p "$EXTERNAL_MEDIA_DIR" 2>/dev/null && rsync "${RSYNC_OPTS[@]}" "$MEDIA_SRC"/ "$EXTERNAL_MEDIA_DIR"/ >/dev/null 2>&1; then
    # Verify by content every file written in the last VERIFY_RECENT_DAYS: a diff here means a bad copy.
    diffs=$(find "$MEDIA_SRC" -type f -mtime "-$VERIFY_RECENT_DAYS" -printf '%P\0' |
      rsync -rnci --no-perms --no-owner --no-group --from0 --files-from=- "$MEDIA_SRC"/ "$EXTERNAL_MEDIA_DIR"/ 2>/dev/null | grep -c '^>f')
    if [ "$diffs" = 0 ]; then
      external_ok=1
      touch "$STATE_DIR/.external-last-ok"
      log "== media external copy OK (checksum-verified): $EXTERNAL_MEDIA_DIR"
    else
      log "== media external copy FAILED: $diffs recent file(s) differ after the copy (disk full? disconnected mid-copy?)" >&2
    fi
  else
    log "== media external copy FAILED: could not write to $EXTERNAL_MEDIA_DIR" >&2
  fi
else
  log "== media external copy SKIPPED: $EXTERNAL_MOUNT is not mounted"
fi

# (retention of the external copy runs in section 3, after both copies, under the retention lock)

# --- 2. encrypted cloud copy -----------------------------------------------------------------------------------
# shellcheck source=lib/backup-cloud.sh
. scripts/lib/backup-cloud.sh
dest="${BACKUP_CLOUD_REMOTE}:${BACKUP_CLOUD_PATH}"
cloud_ok=0
if ! command -v rclone >/dev/null 2>&1; then
  log "== media cloud copy SKIPPED: rclone is not installed"
elif [ ! -f "$BACKUP_CLOUD_CONF" ] || ! RCLONE_CONFIG="$BACKUP_CLOUD_CONF" rclone listremotes 2>/dev/null | grep -qx "${BACKUP_CLOUD_REMOTE}:"; then
  log "== media cloud copy SKIPPED: not configured (see scripts/setup-backup-cloud.sh)"
else
  if ! _cloud_rc copy "$MEDIA_SRC" "$dest" --ignore-existing >/dev/null 2>&1; then
    log "== media cloud copy FAILED: upload did not complete" >&2
  elif ! _cloud_rc cryptcheck "$MEDIA_SRC" "$dest" --one-way --max-age "${VERIFY_RECENT_DAYS}d" >/dev/null 2>&1; then
    log "== media cloud copy FAILED: checksum verification of the recent files did not pass" >&2
  else
    cloud_ok=1
    touch "$STATE_DIR/.cloud-last-ok"
    log "== media cloud copy OK (client-side encrypted, checksum-verified): $dest"
  fi
fi
# --- 3. retention prune, serialized with legal-hold creation ---------------------------------------------------
UUID_RE='^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
# stdin: "<epoch> <path>" (mode epoch) or "<YYYY-MM-DD HH:MM:SS>;<path>" (mode rclone). stdout: the paths older than their tenant's retention. A path that is not <tenant>/<file> is never a candidate.
read -r -d '' RETENTION_PY <<'PY'
import sys, time, calendar
mode, default, by = sys.argv[1], int(sys.argv[2]), sys.argv[3]
ov = {}
for kv in by.replace(',', ' ').split():
    t, _, d = kv.rpartition(':')
    ov[t.lower()] = int(d)
now = time.time()
for line in sys.stdin:
    line = line.rstrip('\n')
    if mode == 'epoch':
        ts, _, path = line.partition(' ')
        mtime = float(ts)
    else:
        ts, _, path = line.partition(';')
        try:
            mtime = calendar.timegm(time.strptime(ts.strip()[:19], '%Y-%m-%d %H:%M:%S'))
        except ValueError:
            continue
    parts = path.split('/')
    if len(parts) != 2 or not parts[0] or not parts[1] or parts[0].startswith('.') or parts[1].startswith('.'):
        continue
    days = ov.get(parts[0].lower(), default)
    if now - mtime > days * 86400:
        print(path)
PY
retention_filter() { python3 -c "$RETENTION_PY" "$1" "$RETENTION_DAYS" "$RETENTION_BY_TENANT"; }
list_external() { find "$EXTERNAL_MEDIA_DIR" -type f -printf '%T@ %P\n' | retention_filter epoch; }
list_cloud() { _cloud_rc lsf "$dest" -R --files-only --format tp --separator ';' | retention_filter rclone; }
del_external() { # $1 = file with the paths to remove; the lock is verified with the server BEFORE EACH removal; returns 1 when any path is still there afterwards
  local rel lost=0
  while IFS= read -r rel; do
    if ! lock_verify; then log "== media external prune ABORTED: the retention lock session was lost; nothing more is deleted" >&2; lost=1; break; fi
    rm -f -- "${EXTERNAL_MEDIA_DIR:?}/${rel:?}" 2>/dev/null
    if [ -e "${EXTERNAL_MEDIA_DIR:?}/${rel:?}" ]; then log "== media external prune FAILED to remove $rel (it stays; the rest of the run continues)" >&2; else echo "== pruned external media: $rel"; fi
  done < "$1"
  find "$EXTERNAL_MEDIA_DIR" -mindepth 1 -type d -empty -delete 2>/dev/null
  [ "$lost" = 0 ] || return 1
  while IFS= read -r rel; do [ -e "${EXTERNAL_MEDIA_DIR:?}/${rel:?}" ] && return 1; done < "$1"
  return 0
}
del_cloud() { # ONE file per rclone call, the lock verified with the server right before each (Codex: a batch would outlive the check). RESIDUAL LIMIT (documented, not eliminated): between the server answer and the unlink/rclone call, milliseconds, a backend death plus a hold commit would still lose that single file
  local chunk rc=0 dir; dir=$(mktemp -d "$STATE_DIR/.chunks.XXXXXX") || return 1
  split -l 1 -a 6 "$1" "$dir/c."
  for chunk in "$dir"/c.*; do
    [ -e "$chunk" ] || continue
    if ! lock_verify; then log "== media cloud prune ABORTED: the retention lock session was lost; nothing more is deleted" >&2; rc=1; break; fi
    _cloud_rc delete "$dest" --files-from "$chunk" >/dev/null 2>&1 || rc=1
  done
  rm -rf "$dir"
  return $rc
}

# The retention lock: ONE database session that takes pg_advisory_lock('omnira.retention.<tenant>') for each tenant (sorted: two runs cannot deadlock; the hold trigger takes one at a time) and
# keeps it until lock_close. Hold creation (BEFORE INSERT trigger of retention_legal_holds) takes the same lock, so it either committed before the list was read or waits for the prune.
LKP=""   # pid of the lock session (NOT LK_PID: bash owns that name for the coprocess and unsets it when the session dies)
lk_read() { # reads the session's output up to the sentinel; the lines go to $LK_OUT
  LK_OUT=""; local line
  while IFS= read -r -t 120 line <&"${LK[0]}"; do
    [ "$line" = "__LK_END__" ] && return 0
    LK_OUT+="$line"$'\n'
  done
  return 1
}
lk_send() { printf '%s\n' "$1" >&"${LK[1]}" 2>/dev/null && printf "SELECT '__LK_END__';\n" >&"${LK[1]}" 2>/dev/null && lk_read; }
lock_close() {
  [ -n "$LKP" ] || return 0
  local w=${LK[1]:-} r=${LK[0]:-}
  [ -n "$w" ] && eval "exec ${w}>&-" 2>/dev/null
  [ -n "$r" ] && eval "exec ${r}<&-" 2>/dev/null
  wait "$LKP" 2>/dev/null; LKP=""
}
lock_open() { # $@ = tenant uuids
  local t
  coproc LK { exec docker exec -i "$PG_CONTAINER" psql -U "$PG_OWNER" -d "$DB_NAME" -X -q -tA -v ON_ERROR_STOP=1 2>/dev/null; }
  LKP=${LK_PID:-}
  [ -n "$LKP" ] || return 1
  case "$LOCK_TIMEOUT_SECONDS" in ''|*[!0-9]*) LOCK_TIMEOUT_SECONDS=60 ;; esac
  lk_send "SET lock_timeout = '${LOCK_TIMEOUT_SECONDS}s';" || return 1
  for t in "$@"; do lk_send "SELECT pg_advisory_lock(hashtextextended('omnira.retention.$t', 0));" || return 1; done
  return 0
}
lock_verify() { # the SERVER still reports this session holding every tenant lock (a dead client, a restarted server or a killed backend all fail it)
  [ -n "$HELD_PATHS_FILE" ] && return 0
  [ -n "$LKP" ] || return 1
  lk_send "SELECT 'LOCKS=' || count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid() AND granted;" || return 1
  [ "$(printf '%s' "$LK_OUT" | grep -o 'LOCKS=[0-9]*' | head -1)" = "LOCKS=$NLOCKS" ]
}
lock_load_held() { # the list, read WHILE the locks are held
  LK_OUT=""
  printf '%s\n' "$(cat "$(dirname "$0")/sql/held-media-paths.sql")" >&"${LK[1]}" 2>/dev/null && printf "SELECT '__LK_END__';\n" >&"${LK[1]}" 2>/dev/null && lk_read || return 1
  printf '%s' "$LK_OUT" | grep -v '^$' > "$HELD_LIST.tmp"; mv "$HELD_LIST.tmp" "$HELD_LIST"
  kill -0 "$LKP" 2>/dev/null
}

prune_store() { # $1 name  $2 list function  $3 delete function
  local name=$1 cand="$STATE_DIR/.prune-$1.cand" safe="$STATE_DIR/.prune-$1.safe"
  if ! "$2" > "$cand" 2>/dev/null; then log "== media $name prune SKIPPED: could not list the copy" >&2; return 0; fi
  [ -s "$cand" ] || { log "== media $name prune: nothing past its retention"; return 0; }
  if [ -n "$HELD_PATHS_FILE" ]; then
    load_held || { log "== media $name prune SKIPPED: the legal hold list could not be refreshed before the prune" >&2; return 0; }
  else
    local tenants t
    tenants=$(cut -d/ -f1 "$cand" | sort -u); NLOCKS=$(printf '%s\n' "$tenants" | grep -c .)
    for t in $tenants; do
      if ! [[ "$t" =~ $UUID_RE ]]; then log "== media $name prune SKIPPED: '$t' is not a tenant id (never delete what cannot be tied to the hold list)" >&2; return 0; fi
    done
    # shellcheck disable=SC2086
    if ! lock_open $tenants || ! lock_load_held; then
      lock_close
      log "== media $name prune SKIPPED: could not take the retention lock / read the hold list (nothing is deleted blind)" >&2
      return 0
    fi
  fi
  if [ "$SLEEP_AFTER_LOCK" -gt 0 ] 2>/dev/null; then sleep "$SLEEP_AFTER_LOCK"; fi
  grep -vxFf "$HELD_LIST" "$cand" > "$safe" || true
  local total kept; total=$(grep -c . "$cand" || true); kept=$(( total - $(grep -c . "$safe" || true) ))
  if [ -z "$HELD_PATHS_FILE" ] && ! kill -0 "$LKP" 2>/dev/null; then
    log "== media $name prune SKIPPED: the lock session ended before the deletion (nothing is deleted)" >&2; lock_close; return 0
  fi
  if [ -s "$safe" ]; then
    if "$3" "$safe"; then log "== media $name prune done: $(grep -c . "$safe") removed, $kept kept under a legal hold"
    else log "== media $name prune PARTIAL: some files could not be removed (see above); $kept kept under a legal hold" >&2; PRUNE_FAILED=1; fi
  else log "== media $name prune: $kept past retention but all under a legal hold: nothing removed"; fi
  lock_close
}

if [ "$PRUNE_MODE" != on ]; then
  log "== media prune DISABLED (MEDIA_BACKUP_PRUNE is not 'on'): nothing is removed from any backup copy and the retention is NOT being applied; the storage growth is recorded below"
elif [ "$HELD_KNOWN" != 1 ]; then
  if [ "$external_ok" = 1 ]; then log "== media external prune SKIPPED: the legal hold list is unavailable" >&2; fi
  if [ "$cloud_ok" = 1 ]; then log "== media cloud prune SKIPPED: the legal hold list is unavailable" >&2; fi
else
  if [ "$external_ok" = 1 ]; then
    case "$EXTERNAL_MEDIA_DIR" in
      "$EXTERNAL_MOUNT"/*omnira_media*) prune_store external list_external del_external ;;
      *) log "== media external prune SKIPPED: $EXTERNAL_MEDIA_DIR is not under $EXTERNAL_MOUNT" >&2 ;;
    esac
  fi
  if [ "$cloud_ok" = 1 ]; then prune_store cloud list_cloud del_cloud; fi
fi

# --- 4. holds that cannot preserve anything -----------------------------------------------------------------------
if [ "$HELD_KNOWN" = 1 ] && [ -s "$HELD_LIST" ]; then
  PRESENT="$STATE_DIR/.held-present"; : > "$PRESENT"
  [ -d "$MEDIA_SRC" ] && (cd "$MEDIA_SRC" && find . -type f -printf '%P\n') >> "$PRESENT"
  [ "$mounted" = 1 ] && [ -d "$EXTERNAL_MEDIA_DIR" ] && (cd "$EXTERNAL_MEDIA_DIR" && find . -type f -printf '%P\n') >> "$PRESENT"
  [ "$cloud_ok" = 1 ] && _cloud_rc lsf "$dest" -R --files-only 2>/dev/null >> "$PRESENT"
  gone=$(grep -vxFf "$PRESENT" "$HELD_LIST" | grep -c . || true)
  if [ "$gone" -gt 0 ]; then log "== legal hold: $gone referenced file(s) have NO copy in any store (source purged and backups aged out or never made): a hold cannot preserve evidence that no longer exists" >&2; fi
  rm -f "$PRESENT"
fi
rm -f "$STATE_DIR"/.prune-external.cand "$STATE_DIR"/.prune-external.safe "$STATE_DIR"/.prune-cloud.cand "$STATE_DIR"/.prune-cloud.safe
# --- 5. storage growth (the prune is off by default, so the backup only grows: watch it) -----------------------------------
ext_n=0; ext_b=0; cl_n=""; cl_b=""
if [ "$mounted" = 1 ] && [ -d "$EXTERNAL_MEDIA_DIR" ]; then
  read -r ext_n ext_b < <(find "$EXTERNAL_MEDIA_DIR" -type f -printf '%s\n' 2>/dev/null | awk '{n++; b+=$1} END {print n+0, b+0}')
fi
if [ "$cloud_ok" = 1 ]; then
  cs=$(_cloud_rc size "$dest" --json 2>/dev/null | tr -d ' \n'); cl_n=$(printf '%s' "$cs" | sed -n 's/.*"count":\([0-9]*\).*/\1/p'); cl_b=$(printf '%s' "$cs" | sed -n 's/.*"bytes":\([0-9]*\).*/\1/p')
fi
mkdir -p "$STATE_DIR"; printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$(date -Is)" "${count:-0}" "$ext_n" "$ext_b" "${cl_n:-NA}" "${cl_b:-NA}" >> "$STATE_DIR/storage-growth.tsv"
log "== media backup storage: source ${count:-0} file(s); external ${ext_n} file(s) ${ext_b} bytes; cloud ${cl_n:-NA} file(s) ${cl_b:-NA} bytes (history: $STATE_DIR/storage-growth.tsv)"
if [ "$mounted" = 1 ] && [ -d "$EXTERNAL_MOUNT" ]; then
  use=$(df -P "$EXTERNAL_MOUNT" 2>/dev/null | awk 'NR==2 {gsub("%","",$5); print $5}')
  case "$use" in ''|*[!0-9]*) ;; *) if [ "$use" -ge "$DISK_ALERT_PCT" ]; then log "== media backup WARNING: the external disk is ${use}% full and the prune is $PRUNE_MODE" >&2; fi ;; esac
fi
log "== media backup end"
[ "$PRUNE_FAILED" = 0 ] || exit 3
exit 0
