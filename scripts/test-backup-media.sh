#!/usr/bin/env bash
# Disposable proof for scripts/backup-omnira-media.sh and scripts/backup-media-check.sh. The external disk is a temp
# directory, the "cloud" is a temp directory behind a real rclone crypt remote; nothing touches the network, the
# operator's rclone config or the real media directory.
set -uo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

pass=0
fail=0
check() {
  if [ "$2" = "$3" ]; then echo "PASS: $1"; pass=$((pass + 1)); else echo "FAIL: $1 (got '$2', want '$3')"; fail=$((fail + 1)); fi
}
contains() { # contains <desc> <haystack> <needle>
  if printf '%s' "$2" | grep -qF -- "$3"; then echo "PASS: $1"; pass=$((pass + 1)); else echo "FAIL: $1 (missing '$3' in: $2)"; fail=$((fail + 1)); fi
}

SRC=$WORK/media/clean
QUAR=$WORK/media/quarantine
EXT=$WORK/usb
STATE=$WORK/state
CLOUD=$WORK/cloud
mkdir -p "$SRC/tenantA" "$SRC/tenantB" "$QUAR/tenantA" "$EXT" "$STATE"
SECRET="CUSTOMER-VOICE-$$"
mkfile() { { printf '%s\n' "$SECRET"; head -c 3000 /dev/urandom; } > "$1"; touch -d "$2" "$1"; }
mkfile "$SRC/tenantA/file-new" "1 hour ago"
mkfile "$SRC/tenantB/file-mid" "40 days ago"
echo "QUARANTINED-UNSCANNED" > "$QUAR/tenantA/never-copy"

REAL_RCLONE=$(command -v rclone)
CONF=$WORK/rclone.conf
cat > "$CONF" <<EOT
[omnira-backup]
type = crypt
remote = $CLOUD
password = $(printf 'pw-one' | "$REAL_RCLONE" obscure -)
password2 = $(printf 'pw-two' | "$REAL_RCLONE" obscure -)
EOT
chmod 600 "$CONF"

: > "$WORK/held.txt"   # no legal hold: the list is known and empty (the real script asks the database; the test hands it a file)
run() { # run <extra env...> -- uses the common knobs
  env MEDIA_BACKUP_PRUNE=on BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held.txt" MEDIA_SRC="$SRC" STATE_DIR="$STATE" EXTERNAL_MOUNT="$EXT" EXTERNAL_MEDIA_DIR="$EXT/Backup/omnira_media" \
    REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF="$WORK/none.conf" "$@" "$ROOT/scripts/backup-omnira-media.sh" 2>&1
}

echo "=== 1. guards ==="
out=$(env MEDIA_SRC="$WORK/missing" STATE_DIR="$STATE" "$ROOT/scripts/backup-omnira-media.sh" 2>&1); check "missing source exits 0" "$?" "0"
contains "missing source says SKIPPED" "$out" "media backup SKIPPED"
out=$(run MEDIA_BACKUP_RETENTION_DAYS=10); check "retention under 35 days is refused" "$?" "1"
contains "refusal explains why" "$out" "refusing a retention under 35 days"
out=$(run MEDIA_BACKUP_RETENTION_DAYS=abc); check "non-numeric retention is refused" "$?" "1"
out=$(env MEDIA_SRC="$SRC" STATE_DIR="$STATE" EXTERNAL_MOUNT="$WORK/not-a-mountpoint" BACKUP_CLOUD_CONF="$WORK/none.conf" "$ROOT/scripts/backup-omnira-media.sh" 2>&1)
contains "an unmounted external disk is SKIPPED, not an error" "$out" "media external copy SKIPPED"
check "no external marker without a copy" "$([ -e "$STATE/.external-last-ok" ] && echo yes || echo no)" "no"

echo "=== 2. external copy: incremental, verified, quarantine never copied ==="
out=$(run); check "run exits 0" "$?" "0"
contains "external copy reported OK" "$out" "media external copy OK (checksum-verified)"
check "cleared files are copied" "$(find "$EXT/Backup/omnira_media" -type f | wc -l)" "2"
check "quarantine is NOT copied" "$(find "$EXT" -name never-copy | wc -l)" "0"
check "external marker written" "$([ -e "$STATE/.external-last-ok" ] && echo yes || echo no)" "yes"
before=$(stat -c %Y "$EXT/Backup/omnira_media/tenantA/file-new")
sleep 1
out=$(run); contains "second run is a no-op copy" "$out" "media external copy OK"
check "an existing backup file is not rewritten" "$(stat -c %Y "$EXT/Backup/omnira_media/tenantA/file-new")" "$before"

echo "=== 3. a corrupted copy is detected, not trusted ==="
rm -f "$STATE/.external-last-ok"
printf 'tampered' > "$EXT/Backup/omnira_media/tenantA/file-new"
touch -d "$(stat -c %y "$SRC/tenantA/file-new")" "$EXT/Backup/omnira_media/tenantA/file-new"
out=$(run); contains "corruption is reported as FAILED" "$out" "media external copy FAILED"
check "no marker after a failed verification" "$([ -e "$STATE/.external-last-ok" ] && echo yes || echo no)" "no"
cp "$SRC/tenantA/file-new" "$EXT/Backup/omnira_media/tenantA/file-new"

echo "=== 4. retention only removes old BACKUP files, never the source ==="
mkfile "$EXT/Backup/omnira_media/tenantA/ancient" "120 days ago"
out=$(run MEDIA_BACKUP_RETENTION_DAYS=90); contains "old backup file is pruned" "$out" "pruned external media"
check "the ancient backup file is gone" "$([ -e "$EXT/Backup/omnira_media/tenantA/ancient" ] && echo yes || echo no)" "no"
check "a 40-day-old backup file is kept" "$([ -e "$EXT/Backup/omnira_media/tenantB/file-mid" ] && echo yes || echo no)" "yes"
check "source files are untouched" "$(find "$SRC" -type f | wc -l)" "2"
mkdir -p "$WORK/elsewhere/omnira_media"
mkfile "$WORK/elsewhere/omnira_media/ancient-outside" "300 days ago"
out=$(env MEDIA_BACKUP_PRUNE=on BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held.txt" MEDIA_SRC="$SRC" STATE_DIR="$STATE" EXTERNAL_MOUNT="$EXT" EXTERNAL_MEDIA_DIR="$WORK/elsewhere/omnira_media" REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF="$WORK/none.conf" "$ROOT/scripts/backup-omnira-media.sh" 2>&1)
contains "a backup directory outside the mount is never pruned" "$out" "is not under"
check "the old file outside the mount is still there" "$([ -e "$WORK/elsewhere/omnira_media/ancient-outside" ] && echo yes || echo no)" "yes"

echo "=== 5. encrypted cloud copy ==="
out=$(run); contains "unconfigured cloud is SKIPPED" "$out" "media cloud copy SKIPPED: not configured"
rm -f "$STATE/.cloud-last-ok"
out=$(run BACKUP_CLOUD_CONF="$CONF" BACKUP_CLOUD_REMOTE=omnira-backup); contains "cloud copy OK" "$out" "media cloud copy OK (client-side encrypted, checksum-verified)"
check "cloud marker written" "$([ -e "$STATE/.cloud-last-ok" ] && echo yes || echo no)" "yes"
check "nothing readable in the cloud: no plaintext content" "$(grep -rl "$SECRET" "$CLOUD" 2>/dev/null | wc -l)" "0"
check "nothing readable in the cloud: no plaintext names" "$(find "$CLOUD" -name 'file-new' -o -name 'tenantA' | wc -l)" "0"
check "cloud holds both files" "$(find "$CLOUD" -type f | wc -l)" "2"
check "no secret in the script output" "$(printf '%s' "$out" | grep -c "$SECRET")" "0"

echo "=== 6. freshness checker ==="
chk() { env MEDIA_SRC="$SRC" STATE_DIR="$STATE" BACKUP_CLOUD_CONF="$1" STATE_FILE="$WORK/check.log" CHECK_NOW_EPOCH="$2" "$ROOT/scripts/backup-media-check.sh" 2>&1; }
now=$(date -u +%s)
out=$(chk "$CONF" "$now"); check "fresh cloud marker is OK" "$?" "0"; contains "OK reason" "$out" "OK reason=media_backup_fresh"
out=$(chk "$CONF" $((now + 4 * 3600))); check "4 h old is WARN (exit 0)" "$?" "0"; contains "WARN aging" "$out" "WARN reason=media_cloud_backup_aging"
out=$(chk "$CONF" $((now + 7 * 3600))); check "7 h old is FAIL (exit 1)" "$?" "1"; contains "FAIL stale" "$out" "FAIL reason=media_cloud_backup_stale"
out=$(chk "$CONF" $((now + 30 * 3600))); contains "stale external disk is mentioned" "$out" "external_stale_min="
out=$(chk "$WORK/none.conf" "$now"); check "unconfigured cloud is only a WARN" "$?" "0"; contains "WARN not configured" "$out" "WARN reason=media_cloud_not_configured"
rm -f "$STATE/.cloud-last-ok"
out=$(chk "$CONF" $((now + 8 * 3600))); check "never-succeeded with old unprotected files is FAIL" "$?" "1"
EMPTY=$WORK/empty; mkdir -p "$EMPTY"
out=$(env MEDIA_SRC="$EMPTY" STATE_DIR="$STATE" STATE_FILE="$WORK/check.log" "$ROOT/scripts/backup-media-check.sh" 2>&1); check "no media means nothing to protect (exit 0)" "$?" "0"; contains "OK no media" "$out" "no_media_to_protect"

echo "=== 7. legal hold (CP.09): held evidence survives the prune in BOTH copies; an unknown hold list prunes nothing ==="
SRC7=$WORK/m7/clean; EXT7=$WORK/usb7; ST7=$WORK/state7; CLOUD7=$WORK/cloud7
mkdir -p "$SRC7/tenantA" "$EXT7" "$ST7"
mkfile "$SRC7/tenantA/held-ancient" "200 days ago"
mkfile "$SRC7/tenantA/free-ancient" "200 days ago"
mkfile "$SRC7/tenantA/new" "1 hour ago"
CONF7=$WORK/rclone7.conf
cat > "$CONF7" <<EOT
[omnira-backup]
type = crypt
remote = $CLOUD7
password = $(printf 'pw-one' | "$REAL_RCLONE" obscure -)
password2 = $(printf 'pw-two' | "$REAL_RCLONE" obscure -)
EOT
chmod 600 "$CONF7"
printf 'tenantA/held-ancient\n' > "$WORK/held7.txt"
run7() { env MEDIA_BACKUP_PRUNE=on MEDIA_SRC="$SRC7" STATE_DIR="$ST7" EXTERNAL_MOUNT="$EXT7" EXTERNAL_MEDIA_DIR="$EXT7/Backup/omnira_media" REQUIRE_MOUNTPOINT=0 \
  BACKUP_CLOUD_CONF="$CONF7" BACKUP_CLOUD_REMOTE=omnira-backup MEDIA_BACKUP_RETENTION_DAYS=90 "$@" "$ROOT/scripts/backup-omnira-media.sh" 2>&1; }
# 7a. the list cannot be obtained (no file, no database container): copy and verify run, nothing is pruned in either copy
out=$(run7 PG_CONTAINER=omnira-no-such-container); check "unknown hold list: run exits 0" "$?" "0"
contains "unknown hold list is announced" "$out" "legal hold list UNAVAILABLE"
contains "external prune is skipped without the list" "$out" "media external prune SKIPPED: the legal hold list is unavailable"
contains "cloud prune is skipped without the list" "$out" "media cloud prune SKIPPED: the legal hold list is unavailable"
check "unknown list: all 3 files are in the external copy" "$(find "$EXT7/Backup/omnira_media" -type f | wc -l)" "3"
check "unknown list: all 3 files are in the cloud copy" "$(find "$CLOUD7" -type f | wc -l)" "3"
# 7b. the list is known: the held ancient file stays, the free ancient file is pruned from both
out=$(run7 BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held7.txt"); check "known list: run exits 0" "$?" "0"
contains "the held file count is logged" "$out" "1 file(s) protected from the prune"
check "held ancient file survives in the external copy" "$([ -e "$EXT7/Backup/omnira_media/tenantA/held-ancient" ] && echo yes || echo no)" "yes"
check "free ancient file is pruned from the external copy" "$([ -e "$EXT7/Backup/omnira_media/tenantA/free-ancient" ] && echo yes || echo no)" "no"
check "recent file is kept in the external copy" "$([ -e "$EXT7/Backup/omnira_media/tenantA/new" ] && echo yes || echo no)" "yes"
check "cloud keeps the held ancient file and the new one, drops the free ancient one" "$(find "$CLOUD7" -type f | wc -l)" "2"
check "the source is never touched" "$(find "$SRC7" -type f | wc -l)" "3"
# 7c. the hold is released: the ancient file ages out like any other (the source file is still there, so the next copy would bring it back: --ignore-existing, then pruned again)
: > "$WORK/held7-empty.txt"
out=$(run7 BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held7-empty.txt"); check "released: run exits 0" "$?" "0"
check "released: the ancient file leaves the external copy" "$([ -e "$EXT7/Backup/omnira_media/tenantA/held-ancient" ] && echo yes || echo no)" "no"
# 7d. a hold is created WHILE the copy runs (after the first read of the list): the list is read again right before the prune, so that file survives (Codex review, CP.09).
mkfile "$SRC7/tenantA/late-hold" "200 days ago"
REAL_RSYNC=$(command -v rsync); mkdir -p "$WORK/fakebin"
cat > "$WORK/fakebin/rsync" <<EOT
#!/bin/bash
"$REAL_RSYNC" "\$@"; rc=\$?
printf 'tenantA/late-hold\n' >> "$WORK/held7-late.txt"
exit \$rc
EOT
chmod +x "$WORK/fakebin/rsync"
: > "$WORK/held7-late.txt"
out=$(PATH="$WORK/fakebin:$PATH" run7 BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held7-late.txt"); check "late hold: run exits 0" "$?" "0"
contains "late hold: the first read saw an empty list" "$out" "0 file(s) protected from the prune"
check "late hold: the file whose hold appeared during the copy survives in the external copy" "$([ -e "$EXT7/Backup/omnira_media/tenantA/late-hold" ] && echo yes || echo no)" "yes"


echo

# 8. the prune is OFF BY DEFAULT: an ancient copy survives a run WITHOUT MEDIA_BACKUP_PRUNE=on, copying still works, the growth is recorded
SRC8=$WORK/src8; EXT8=$WORK/ext8; ST8=$WORK/st8; mkdir -p "$SRC8/tenantA" "$EXT8/Backup/omnira_media/tenantA" "$ST8"
printf new > "$SRC8/tenantA/fresh"; printf old > "$EXT8/Backup/omnira_media/tenantA/ancient"; touch -d "400 days ago" "$EXT8/Backup/omnira_media/tenantA/ancient"
: > "$WORK/held8.txt"
out=$(env BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held8.txt" MEDIA_SRC="$SRC8" STATE_DIR="$ST8" EXTERNAL_MOUNT="$EXT8" EXTERNAL_MEDIA_DIR="$EXT8/Backup/omnira_media" REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF="$WORK/none.conf" MEDIA_BACKUP_RETENTION_DAYS=90 "$ROOT/scripts/backup-omnira-media.sh" 2>&1); rc=$?
check "8. default (no MEDIA_BACKUP_PRUNE): exit 0" "$rc" "0"
check "8. default: the 400-day-old copy is NOT removed" "$([ -e "$EXT8/Backup/omnira_media/tenantA/ancient" ] && echo yes || echo no)" "yes"
contains "8. default: the run says the prune is disabled" "$out" "prune DISABLED"
check "8. default: the new file is still copied to the external disk" "$([ -e "$EXT8/Backup/omnira_media/tenantA/fresh" ] && echo yes || echo no)" "yes"
contains "8. default: the storage is reported" "$out" "media backup storage: source 1 file(s); external 2 file(s)"
check "8. default: the growth history has a line" "$(wc -l < "$ST8/storage-growth.tsv")" "1"
out=$(env MEDIA_BACKUP_PRUNE=yes BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held8.txt" MEDIA_SRC="$SRC8" STATE_DIR="$ST8" EXTERNAL_MOUNT="$EXT8" EXTERNAL_MEDIA_DIR="$EXT8/Backup/omnira_media" REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF="$WORK/none.conf" "$ROOT/scripts/backup-omnira-media.sh" 2>&1)
check "8. only the exact value 'on' enables it ('yes' does not)" "$([ -e "$EXT8/Backup/omnira_media/tenantA/ancient" ] && echo yes || echo no)" "yes"
out=$(env MEDIA_BACKUP_PRUNE=on BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held8.txt" MEDIA_SRC="$SRC8" STATE_DIR="$ST8" EXTERNAL_MOUNT="$EXT8" EXTERNAL_MEDIA_DIR="$EXT8/Backup/omnira_media" REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF="$WORK/none.conf" MEDIA_BACKUP_RETENTION_DAYS=90 "$ROOT/scripts/backup-omnira-media.sh" 2>&1)
check "8. with MEDIA_BACKUP_PRUNE=on the copy is pruned (the explicit opt-in works)" "$([ -e "$EXT8/Backup/omnira_media/tenantA/ancient" ] && echo yes || echo no)" "no"


# 9. the 85 % disk alert (prune off => the backup only grows): a stubbed `df` reports the external disk at 84 %, 85 % and 97 %
mkdir -p "$WORK/fakedf"
mk_df() { printf '#!/bin/sh\nprintf "Filesystem 1024-blocks Used Available Capacity Mounted\\n/dev/x 100 %s 10 %s%% %s\\n"\n' "$1" "$1" "$2" > "$WORK/fakedf/df"; chmod +x "$WORK/fakedf/df"; }
SRC9=$WORK/src9; EXT9=$WORK/ext9; ST9=$WORK/st9; mkdir -p "$SRC9/tenantA" "$EXT9/Backup/omnira_media" "$ST9"; printf x > "$SRC9/tenantA/f"; : > "$WORK/held9.txt"
run9() { PATH="$WORK/fakedf:$PATH" env BACKUP_TEST_MODE=1 HELD_PATHS_FILE="$WORK/held9.txt" MEDIA_SRC="$SRC9" STATE_DIR="$ST9" EXTERNAL_MOUNT="$EXT9" EXTERNAL_MEDIA_DIR="$EXT9/Backup/omnira_media" REQUIRE_MOUNTPOINT=0 BACKUP_CLOUD_CONF="$WORK/none.conf" "$ROOT/scripts/backup-omnira-media.sh" 2>&1; }
mk_df 84 "$EXT9"; out=$(run9)
if printf '%s' "$out" | grep -qF "external disk is"; then echo "FAIL: 9. 84% must not warn"; fail=$((fail + 1)); else echo "PASS: 9. 84% does not warn"; pass=$((pass + 1)); fi
mk_df 85 "$EXT9"; out=$(run9); contains "9. 85% warns" "$out" "the external disk is 85% full"
mk_df 97 "$EXT9"; out=$(run9); contains "9. 97% warns and says the prune is off" "$out" "97% full and the prune is off"

echo "passed: $pass  failed: $fail"
[ "$fail" = 0 ]
