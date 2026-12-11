#!/usr/bin/env bash
# HML.05 - proof for scripts/backup-media-prereq-check.sh: the media-backup prerequisite of the update process (legal hold, migration 239). Everything runs on temp dirs and stub
# files: no production host, no real crontab, no docker, no network. The OLD script used as the bad fixture is NEVER executed by the checker (a sentinel proves it).
#   scripts/test-backup-media-prereq.sh [--against-old]   (--against-old: run the same cases with the contract marker/self-check stripped from the script under test, to prove the cases FAIL on the old state)
set -uo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD
CHECK=${PREREQ_CHECK_OVERRIDE:-$ROOT/scripts/backup-media-prereq-check.sh}   # override: run the cases against another version of the checker (e.g. the one before HML.05 review fixes)
WORK=$(mktemp -d)
trap 'chmod -R u+rwx "$WORK" 2>/dev/null; rm -rf "$WORK"' EXIT
pass=0; fail=0
check() { if [ "$2" = "$3" ]; then echo "PASS: $1"; pass=$((pass + 1)); else echo "FAIL: $1 (got '$2', want '$3')"; fail=$((fail + 1)); fi; }
contains() { if printf '%s' "$2" | grep -qF -- "$3"; then echo "PASS: $1"; pass=$((pass + 1)); else echo "FAIL: $1 (missing '$3' in: $2)"; fail=$((fail + 1)); fi; }

# ---- fixtures: a "host" with the NEW scripts dir and one with the OLD script --------------------------------------------------------------------------------------------
mkhost() { # <dir> : scripts/ with the new script + its deps
  mkdir -p "$1/scripts/lib" "$1/scripts/sql" "$1/backups/omnira_media"
  cp "$ROOT/scripts/backup-omnira-media.sh" "$1/scripts/"; cp "$ROOT/scripts/lib/backup-cloud.sh" "$1/scripts/lib/"; cp "$ROOT/scripts/sql/held-media-paths.sql" "$1/scripts/sql/"
  chmod +x "$1/scripts/backup-omnira-media.sh"
}
NEW=$WORK/new; mkhost "$NEW"
SENTINEL=$WORK/old-script-was-executed
OLD_BODY=$(git show main:scripts/backup-omnira-media.sh 2>/dev/null)
if [ -z "$OLD_BODY" ] || printf '%s' "$OLD_BODY" | grep -qE '^MEDIA_BACKUP_CONTRACT='; then   # main already carries the new one: synthesize the old behaviour
  OLD_BODY='#!/usr/bin/env bash
# (old) media backup: retention by age, no legal hold
EXTERNAL_MEDIA_DIR=${EXTERNAL_MEDIA_DIR:-/mnt/omnira-backup-external/Backup/omnira_media}
find "$EXTERNAL_MEDIA_DIR" -type f -mtime "+${MEDIA_BACKUP_RETENTION_DAYS:-90}" -print -delete'
fi
OLD=$WORK/old; mkhost "$OLD"
{ printf '%s\n' "$OLD_BODY" | grep -v '^MEDIA_BACKUP_CONTRACT=' ; } > "$OLD/scripts/backup-omnira-media.sh"
sed -i "2i touch '$SENTINEL'" "$OLD/scripts/backup-omnira-media.sh"   # proves whether anything ever EXECUTES the old script
if [ "${1:-}" = "--against-old" ]; then   # the "old state": the script under test loses its marker and self-check
  sed -i '/^MEDIA_BACKUP_CONTRACT=/d' "$NEW/scripts/backup-omnira-media.sh"
fi

EXT=$WORK/usb; mkdir -p "$EXT"; MEDIA=$WORK/media/clean; mkdir -p "$MEDIA/t"; echo x > "$MEDIA/t/f"
mkdir -p "$WORK/bin"
setdf() { printf '#!/bin/sh\necho "Filesystem 1024-blocks Used Available Capacity Mounted on"\necho "stub 100 %s %s %s%% /"\n' "$1" "$((100 - $1))" "$1" > "$WORK/bin/df"; chmod +x "$WORK/bin/df"; }
setdf 40
touch "$NEW/backups/omnira_media/.external-last-ok"

CRON_GOOD=$WORK/crontab.good; echo "35 * * * * cd $NEW && MEDIA_SRC=$MEDIA ./scripts/backup-omnira-media.sh >> backups/omnira_media/backup.log 2>&1" > "$CRON_GOOD"
chk() { # chk <script> <state-dir> <extra args...> ; prints output, returns checker rc via global RC
  local script=$1 state=$2; shift 2
  OUT=$(env -u MEDIA_BACKUP_PRUNE PATH="$WORK/bin:$PATH" MEDIA_PREREQ_REQUIRE_MOUNTPOINT=0 "$CHECK" --script "$script" --repo-root "$NEW" --external-mount "$EXT" --media-src "$MEDIA" --state-dir "$state" "$@" 2>&1); RC=$?
}
NS=$NEW/scripts/backup-omnira-media.sh; NST=$NEW/backups/omnira_media

echo "=== 1. new script + schedule + prune off -> released ==="
chk "$NS" "$NST" --schedule "$CRON_GOOD"
check "1. PASS exit code" "$RC" "0"; contains "1. says PASS" "$OUT" "result=PASS"
contains "1. reports the self-check line" "$OUT" "contract=2"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --release-script "$ROOT/scripts/backup-omnira-media.sh" 2>/dev/null
[ "${1:-}" = "--against-old" ] || { check "1. byte-identical release script: PASS" "$RC" "0"; contains "1. hash line" "$OUT" "byte-identical"; }

echo "=== 2. the OLD script ==="
CRON_OLD=$WORK/crontab.old; echo "35 * * * * cd $OLD && MEDIA_SRC=$MEDIA ./scripts/backup-omnira-media.sh >> backups/omnira_media/backup.log 2>&1" > "$CRON_OLD"
chk "$OLD/scripts/backup-omnira-media.sh" "$NST" --schedule "$CRON_OLD" --repo-root "$OLD"
check "2. old installed script: BLOCK" "$RC" "1"; contains "2. says it is the old one" "$OUT" "OLD media backup"
check "2. the old script was never executed by the checker" "$([ -e "$SENTINEL" ] && echo executed || echo no)" "no"
chk "$NS" "$NST" --schedule "$CRON_OLD"
check "2. new script installed but the schedule still points at the old copy: BLOCK" "$RC" "1"; contains "2. names the other path" "$OUT" "NOT the installed script"
check "2. still not executed" "$([ -e "$SENTINEL" ] && echo executed || echo no)" "no"

echo "=== 3. prune must be off (every place it can be set) ==="
echo "35 * * * * cd $NEW && MEDIA_BACKUP_PRUNE=on MEDIA_SRC=$MEDIA ./scripts/backup-omnira-media.sh" > "$WORK/cron.pruneon"
chk "$NS" "$NST" --schedule "$WORK/cron.pruneon"; check "3. inline MEDIA_BACKUP_PRUNE=on: BLOCK" "$RC" "1"; contains "3. says prune" "$OUT" "prune-off FAIL"
printf 'MEDIA_BACKUP_PRUNE=on\n35 * * * * cd %s && MEDIA_SRC=%s ./scripts/backup-omnira-media.sh\n' "$NEW" "$MEDIA" > "$WORK/cron.pruneon2"
chk "$NS" "$NST" --schedule "$WORK/cron.pruneon2"; check "3. crontab variable line: BLOCK" "$RC" "1"
echo 'MEDIA_BACKUP_PRUNE="on"' > "$WORK/job.env"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --env-file "$WORK/job.env"; check "3. env file (quoted): BLOCK" "$RC" "1"
echo 'MEDIA_BACKUP_PRUNE=off' > "$WORK/job.env"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --env-file "$WORK/job.env"; check "3. explicit off: PASS" "$RC" "0"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --env-file "$WORK/missing.env"; check "3. unreadable env file: BLOCK (cannot verify)" "$RC" "1"
OUT=$(env MEDIA_BACKUP_PRUNE=on PATH="$WORK/bin:$PATH" MEDIA_PREREQ_REQUIRE_MOUNTPOINT=0 "$CHECK" --script "$NS" --repo-root "$NEW" --external-mount "$EXT" --media-src "$MEDIA" --state-dir "$NST" --schedule "$CRON_GOOD" 2>&1); check "3. process env prune=on: BLOCK" "$?" "1"
mkdir -p "$WORK/sd"
cat > "$WORK/sd/media.service" <<EOT
[Service]
WorkingDirectory=$NEW
Environment=MEDIA_SRC=$MEDIA
EnvironmentFile=$WORK/sd/prune.env
ExecStart=/bin/bash -c './scripts/backup-omnira-media.sh'
EOT
echo "MEDIA_BACKUP_PRUNE=on" > "$WORK/sd/prune.env"
printf '[Timer]\nOnCalendar=*:35\n' > "$WORK/sd/media.timer"
chk "$NS" "$NST" --schedule "$WORK/sd/media.service" --schedule "$WORK/sd/media.timer"; check "3. systemd EnvironmentFile prune=on: BLOCK" "$RC" "1"
echo "MEDIA_BACKUP_PRUNE=off" > "$WORK/sd/prune.env"
chk "$NS" "$NST" --schedule "$WORK/sd/media.service" --schedule "$WORK/sd/media.timer"; check "3. systemd unit (WorkingDirectory + relative ExecStart), prune off: PASS" "$RC" "0"

echo "=== 4. schedule missing ==="
chk "$NS" "$NST"; check "4. no schedule file: BLOCK" "$RC" "1"; contains "4. says so" "$OUT" "no schedule file supplied"
echo "# 35 * * * * cd $NEW && MEDIA_SRC=$MEDIA ./scripts/backup-omnira-media.sh" > "$WORK/cron.commented"
chk "$NS" "$NST" --schedule "$WORK/cron.commented"; check "4. only a commented-out line: BLOCK" "$RC" "1"; contains "4. not scheduled" "$OUT" "not scheduled"
echo "0 3 * * * /usr/bin/true" > "$WORK/cron.other"
chk "$NS" "$NST" --schedule "$WORK/cron.other"; check "4. crontab without the backup: BLOCK" "$RC" "1"
chk "$NS" "$NST" --schedule "$WORK/nonexistent"; check "4. unreadable schedule file: BLOCK" "$RC" "1"

cp "$CRON_GOOD" "$WORK/crontab.snapshot"
chk "$NS" "$NST" --schedule "$WORK/crontab.snapshot"; check "4. fresh .snapshot export: PASS" "$RC" "0"
touch -d '3 days ago' "$WORK/crontab.snapshot"
chk "$NS" "$NST" --schedule "$WORK/crontab.snapshot"; check "4. stale .snapshot export: BLOCK" "$RC" "1"; contains "4. says stale" "$OUT" "export the schedule again"

echo "=== 5. an old executable left in the scheduled directory ==="
cp "$OLD/scripts/backup-omnira-media.sh" "$NEW/scripts/backup-omnira-media.sh.old"; chmod -x "$NEW/scripts/backup-omnira-media.sh.old"
chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "5. non-executable leftover: PASS" "$RC" "0"
chmod +x "$NEW/scripts/backup-omnira-media.sh.old"
chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "5. executable old leftover: BLOCK" "$RC" "1"; contains "5. names it" "$OUT" "backup-omnira-media.sh.old"
rm -f "$NEW/scripts/backup-omnira-media.sh.old"
cp "$OLD/scripts/backup-omnira-media.sh" "$NEW/scripts/media-prune.sh"; chmod +x "$NEW/scripts/media-prune.sh"; sed -i 's/^find /echo omnira_media; find /' "$NEW/scripts/media-prune.sh"
chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "5. differently named executable doing the old prune: BLOCK" "$RC" "1"
rm -f "$NEW/scripts/media-prune.sh"
check "5. sentinel still untouched" "$([ -e "$SENTINEL" ] && echo executed || echo no)" "no"

echo "=== 6. release hash, deps ==="
chk "$NS" "$NST" --schedule "$CRON_GOOD" --release-script "$OLD/scripts/backup-omnira-media.sh"; check "6. installed != release script: BLOCK" "$RC" "1"; contains "6. says differs" "$OUT" "differs from the release"
mv "$NEW/scripts/sql/held-media-paths.sql" "$WORK/held.sql.bak"
chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "6. hold query missing next to the script: BLOCK" "$RC" "1"
mv "$WORK/held.sql.bak" "$NEW/scripts/sql/held-media-paths.sql"
chmod -x "$NS"; chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "6. script not executable: BLOCK" "$RC" "1"; chmod +x "$NS"

echo "=== 7. external disk, 85% alert, stale backup ==="
setdf 84; chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "7. disk 84%: PASS" "$RC" "0"
setdf 85; chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "7. disk 85%: BLOCK" "$RC" "1"; contains "7. says 85%" "$OUT" "85%"
setdf 40
chk "$NS" "$NST" --schedule "$CRON_GOOD" --external-mount "$WORK/not-here"; check "7. external disk absent: BLOCK" "$RC" "1"
OUT=$(env -u MEDIA_BACKUP_PRUNE PATH="$WORK/bin:$PATH" "$CHECK" --script "$NS" --repo-root "$NEW" --external-mount "$EXT" --media-src "$MEDIA" --state-dir "$NST" --schedule "$CRON_GOOD" 2>&1); check "7. dir is not a mountpoint: BLOCK" "$?" "1"
touch -d '3 days ago' "$NST/.external-last-ok"; chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "7. stale marker with media to protect: BLOCK" "$RC" "1"
touch "$NST/.cloud-last-ok"; chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "7. fresh cloud marker: PASS" "$RC" "0"
rm -f "$NST/.cloud-last-ok"; touch "$NST/.external-last-ok"
EMPTYD=$WORK/empty-media; mkdir -p "$EMPTYD"; sed "s#MEDIA_SRC=$MEDIA#MEDIA_SRC=$EMPTYD#" "$CRON_GOOD" > "$WORK/cron.empty"
chk "$NS" "$NST" --schedule "$WORK/cron.empty" --media-src "$EMPTYD"; check "7. legitimately empty source, read OK: nothing to protect, PASS" "$RC" "0"; contains "7. says it was read" "$OUT" "was read successfully"

echo "=== 8. rollback mode ==="
chk "$NS" "$NST" --mode rollback --active-holds 3 --schedule "$CRON_GOOD"; check "8. rollback, 3 active holds, hold-aware script scheduled: PASS" "$RC" "0"; contains "8. reports holds" "$OUT" "active rows: 3"
chk "$OLD/scripts/backup-omnira-media.sh" "$NST" --mode rollback --active-holds 3 --schedule "$CRON_OLD" --repo-root "$OLD"; check "8. rollback, active holds, OLD script scheduled: BLOCK" "$RC" "1"
chk "$NS" "$NST" --mode rollback --active-holds 3 --schedule "$CRON_OLD"; check "8. rollback, holds, schedule back on the old copy: BLOCK" "$RC" "1"
chk "$NS" "$NST" --mode rollback --active-holds 0 --schedule "$CRON_GOOD" --rollback-target-script "$OLD/scripts/backup-omnira-media.sh"; check "8. rollback target would reinstall the old script (even with 0 holds): BLOCK" "$RC" "1"; contains "8. says so" "$OUT" "must not reinstall"
chk "$NS" "$NST" --mode rollback --active-holds unknown --schedule "$CRON_GOOD" --rollback-target-script "$NEW/scripts/backup-omnira-media.sh"; check "8. rollback target hold-aware, holds unknown: PASS" "$RC" "0"
echo "35 * * * * cd $NEW && MEDIA_BACKUP_PRUNE=on MEDIA_SRC=$MEDIA ./scripts/backup-omnira-media.sh" > "$WORK/cron.rb"
chk "$NS" "$NST" --mode rollback --active-holds 0 --schedule "$WORK/cron.rb"; check "8. rollback with prune on: BLOCK" "$RC" "1"
check "8. bad mode is a usage error" "$("$CHECK" --mode nope >/dev/null 2>&1; echo $?)" "2"

echo "=== 10. EVERY scheduled command is verified (not only the ones named like a media backup) ==="
mkdir -p "$WORK/legacy"
LEG=$WORK/legacy/nightly.sh
cat > "$LEG" <<EOT
#!/bin/bash
find $EXT/Backup/omnira_media -type f -mtime +90 -delete
EOT
chmod +x "$LEG"
CRON_MIX=$WORK/crontab.mix
{ cat "$CRON_GOOD"; echo "10 2 * * * $LEG"; } > "$CRON_MIX"
chk "$NS" "$NST" --schedule "$CRON_MIX"; check "10. new script + legacy nightly.sh with find -delete on the tree: BLOCK" "$RC" "1"; contains "10. names the legacy script" "$OUT" "nightly.sh references the media backup roots AND deletes"
check "10. (control) the new script alone still passes" "$(chk "$NS" "$NST" --schedule "$CRON_GOOD"; echo $RC)" "0"
# a wrapper with an arbitrary name that calls the OLD script (2 levels: wrapper -> old script)
cp "$OLD/scripts/backup-omnira-media.sh" "$WORK/legacy/media-old-copy.sh"; chmod +x "$WORK/legacy/media-old-copy.sh"
printf '#!/bin/bash\nexec %s "$@"\n' "$WORK/legacy/media-old-copy.sh" > "$WORK/legacy/housekeeping.sh"; chmod +x "$WORK/legacy/housekeeping.sh"
{ cat "$CRON_GOOD"; echo "30 4 * * * cd $WORK/legacy && ./housekeeping.sh"; } > "$WORK/crontab.wrap"
chk "$NS" "$NST" --schedule "$WORK/crontab.wrap"; check "10. wrapper with an arbitrary name that calls the old script: BLOCK" "$RC" "1"; contains "10. shows the chain" "$OUT" "housekeeping.sh -> "
# the scheduled line itself deleting under the roots (no script file)
{ cat "$CRON_GOOD"; echo "0 5 * * * find $EXT/Backup/omnira_media -mtime +30 -delete"; } > "$WORK/crontab.inline"
chk "$NS" "$NST" --schedule "$WORK/crontab.inline"; check "10. inline find -delete on the backup tree: BLOCK" "$RC" "1"
{ cat "$CRON_GOOD"; echo "0 5 * * * /usr/bin/rclone sync /tmp/x omnira-backup:omnira_media"; } > "$WORK/crontab.rclone"
chk "$NS" "$NST" --schedule "$WORK/crontab.rclone"; check "10. inline rclone sync to the backup remote: BLOCK" "$RC" "1"
# a legacy command that does not mention the roots at all but cannot be inspected: binary / unreadable / missing => cannot verify
printf '\x7fELF\x00\x01binary' > "$WORK/legacy/blob"; chmod +x "$WORK/legacy/blob"
{ cat "$CRON_GOOD"; echo "0 6 * * * $WORK/legacy/blob --run"; } > "$WORK/crontab.blob"
chk "$NS" "$NST" --schedule "$WORK/crontab.blob"; check "10. binary command not declared: BLOCK (cannot verify)" "$RC" "1"; contains "10. says cannot verify" "$OUT" "cannot verify"
printf '#!/bin/bash\necho hi\n' > "$WORK/legacy/secret.sh"; chmod 000 "$WORK/legacy/secret.sh"
{ cat "$CRON_GOOD"; echo "0 6 * * * $WORK/legacy/secret.sh"; } > "$WORK/crontab.unread"
if [ "$(id -u)" != 0 ]; then chk "$NS" "$NST" --schedule "$WORK/crontab.unread"; check "10. unreadable command not declared: BLOCK" "$RC" "1"; contains "10. says not readable" "$OUT" "not readable"; fi
{ cat "$CRON_GOOD"; echo "0 6 * * * $WORK/legacy/does-not-exist.sh"; } > "$WORK/crontab.missing"
chk "$NS" "$NST" --schedule "$WORK/crontab.missing"; check "10. command that resolves to no file, not declared: BLOCK" "$RC" "1"; contains "10. says so" "$OUT" "does not resolve to a file"
# declared unrelated: path + sha256, auditable; a changed file no longer matches
chmod 644 "$WORK/legacy/secret.sh"; printf '#!/bin/bash\ndate >> /tmp/x.log\n' > "$WORK/legacy/report.sh"; chmod +x "$WORK/legacy/report.sh"
{ cat "$CRON_GOOD"; echo "0 7 * * * $WORK/legacy/report.sh"; } > "$WORK/crontab.report"
chk "$NS" "$NST" --schedule "$WORK/crontab.report"; check "10. harmless readable script (no roots, no delete): PASS" "$RC" "0"
{ cat "$CRON_GOOD"; echo "0 6 * * * $WORK/legacy/blob --run"; } > "$WORK/crontab.blob"
echo "# blob: vendor binary, reads nothing under the media backup (reviewed 2026-12)" > "$WORK/unrelated.txt"; echo "$WORK/legacy/blob $(sha256sum < "$WORK/legacy/blob" | cut -d' ' -f1)" >> "$WORK/unrelated.txt"
chk "$NS" "$NST" --schedule "$WORK/crontab.blob" --unrelated-cmds "$WORK/unrelated.txt"; check "10. binary command declared unrelated (path + sha256): PASS" "$RC" "0"; contains "10. audit line" "$OUT" "DECLARED unrelated by the operator"
printf 'changed' >> "$WORK/legacy/blob"
chk "$NS" "$NST" --schedule "$WORK/crontab.blob" --unrelated-cmds "$WORK/unrelated.txt"; check "10. declared command whose bytes changed: BLOCK" "$RC" "1"; contains "10. sha changed" "$OUT" "sha256 changed"
echo "$LEG $(sha256sum < "$LEG" | cut -d' ' -f1)" > "$WORK/unrelated2.txt"
chk "$NS" "$NST" --schedule "$CRON_MIX" --unrelated-cmds "$WORK/unrelated2.txt"; check "10. the operator may declare even a readable deleting script (audited by path + sha256): PASS with a loud NOTE" "$RC" "0"; contains "10. the NOTE is printed" "$OUT" "references the backup roots and deletes"
echo "$WORK/legacy/housekeeping.sh $(sha256sum < "$WORK/legacy/housekeeping.sh" | cut -d' ' -f1)" > "$WORK/unrelated4.txt"
chk "$NS" "$NST" --schedule "$WORK/crontab.wrap" --unrelated-cmds "$WORK/unrelated4.txt"; check "10. a declared wrapper is not descended into: PASS" "$RC" "0"
printf '#!/bin/bash\necho edited\n' >> "$LEG"
chk "$NS" "$NST" --schedule "$CRON_MIX" --unrelated-cmds "$WORK/unrelated2.txt"; check "10. the declared script was edited after the declaration: BLOCK" "$RC" "1"
echo "bad line" > "$WORK/unrelated3.txt"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --unrelated-cmds "$WORK/unrelated3.txt"; check "10. malformed declaration (no sha256): BLOCK" "$RC" "1"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --unrelated-cmds "$WORK/missing-decl.txt"; check "10. unreadable declaration file: BLOCK" "$RC" "1"
rm -f "$WORK/unrelated.txt"
# system binaries (/usr/bin, /bin) are unrelated by themselves
{ cat "$CRON_GOOD"; echo "0 8 * * * /usr/bin/flock -n /tmp/x.lock /usr/bin/true"; } > "$WORK/crontab.sys"
chk "$NS" "$NST" --schedule "$WORK/crontab.sys"; check "10. unrelated system binaries: PASS" "$RC" "0"

echo "=== 11. the media source of the JOB: absent / unreadable / divergent / legitimately empty ==="
sed "s#MEDIA_SRC=$MEDIA#MEDIA_SRC=$WORK/no-such-media#" "$CRON_GOOD" > "$WORK/cron.nosrc"
chk "$NS" "$NST" --schedule "$WORK/cron.nosrc" --media-src "$WORK/no-such-media"; check "11. source missing: BLOCK (not 'nothing to protect')" "$RC" "1"; contains "11. says inaccessible" "$OUT" "an inaccessible source is not an empty one"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --media-src "$EMPTYD"; check "11. the host declares another area than the job's: BLOCK" "$RC" "1"; contains "11. says divergent" "$OUT" "but the scheduled job protects"
sed "s#MEDIA_SRC=$MEDIA ##" "$CRON_GOOD" > "$WORK/cron.nosetting"
chk "$NS" "$NST" --schedule "$WORK/cron.nosetting"; check "11. job sets no MEDIA_SRC: the script default (/opt/omnira-media/clean) is the area; absent here: BLOCK" "$RC" "1"
if [ "$(id -u)" != 0 ]; then
  NOPERM=$WORK/noperm; mkdir -p "$NOPERM/sub"; echo x > "$NOPERM/sub/f"; chmod 000 "$NOPERM"
  sed "s#MEDIA_SRC=$MEDIA#MEDIA_SRC=$NOPERM#" "$CRON_GOOD" > "$WORK/cron.noperm"
  chk "$NS" "$NST" --schedule "$WORK/cron.noperm" --media-src "$NOPERM"; check "11. source without permission: BLOCK (not 'nothing to protect')" "$RC" "1"; contains "11. says cannot list" "$OUT" "cannot list the media area"
  chmod 755 "$NOPERM"
fi
printf 'MEDIA_SRC=%s\n' "$WORK/other" > "$WORK/job2.env"
chk "$NS" "$NST" --schedule "$CRON_GOOD" --env-file "$WORK/job2.env"; check "11. job sources disagree on MEDIA_SRC: BLOCK" "$RC" "1"
chk "$NS" "$NST" --schedule "$CRON_GOOD"; check "11. (control) matching, readable, with fresh marker: PASS" "$RC" "0"

echo "=== 9. the real script --self-check is free of side effects ==="
SC=$WORK/sc; mkdir -p "$SC"; before=$(find "$ROOT/backups" 2>/dev/null | wc -l)
out=$(cd "$SC" && env STATE_DIR="$SC/state" MEDIA_SRC="$SC/media" bash "$ROOT/scripts/backup-omnira-media.sh" --self-check 2>&1)
[ "${1:-}" = "--against-old" ] || { contains "9. one stable line" "$out" "omnira-media-backup contract=2 prune_default=off prune_mode=off capabilities=hold,prune-lock,storage-growth,disk-alert-85"; }
check "9. it created no state dir" "$([ -e "$SC/state" ] && echo yes || echo no)" "no"
check "9. it did not touch the repo backups dir" "$(find "$ROOT/backups" 2>/dev/null | wc -l)" "$before"

echo "---- $pass passed, $fail failed"
[ "$fail" = 0 ]
