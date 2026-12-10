#!/usr/bin/env bash
# HML.05 - verifiable PREREQUISITE of the update process (read-only, no side effects): the media backup that runs on THIS host must be the legal-hold-aware script
# (scripts/backup-omnira-media.sh, contract >= 2) BEFORE the schema that carries retention_legal_holds (migration 239) is applied, and must stay so on rollback.
# Why: the old script ran `find -mtime +N -delete` on the backup copies with no notion of a hold; once a hold exists, a copy of held evidence could be deleted by it.
# Called by omnira-updatectl (start / reconcile / rollback / media-prereq) and omnira-update-agent (before MigrateRunner.Up) through apps/updatectl/mediagate; also runnable by hand.
# NEVER reads the production crontab itself: the schedule is handed in as FILES (a crontab dump, /etc/cron.d/*, systemd .service/.timer units). NEVER executes a script that does not
# carry the contract marker (the old script would run a backup, and its prune, if called with an argument it does not know).
#
# Usage: scripts/backup-media-prereq-check.sh [--mode apply|rollback] [options]      (each option also reads the env var in brackets)
#   --script PATH            the media backup script installed on the execution path       [MEDIA_PREREQ_SCRIPT, default <repo>/scripts/backup-omnira-media.sh]
#   --schedule FILE          crontab dump / cron.d file / systemd unit that schedules it; repeatable  [MEDIA_PREREQ_SCHEDULES, colon-separated]
#   --env-file FILE          extra file that feeds the job's environment (wrapper env, EnvironmentFile); repeatable  [MEDIA_PREREQ_ENV_FILES, colon-separated]
#   --release-script PATH    the script shipped by the release being applied: the installed one must be byte-identical (sha256)       [MEDIA_PREREQ_RELEASE_SCRIPT]
#   --repo-root DIR          base for relative paths in the schedule                        [MEDIA_PREREQ_REPO_ROOT, default <repo>]
#   --external-mount DIR|none the external backup disk (none = cloud-only host)             [MEDIA_PREREQ_EXTERNAL_MOUNT, default /mnt/omnira-backup-external]
#   --media-src DIR          the media area the backup protects (no files = nothing to protect) [MEDIA_PREREQ_MEDIA_SRC, default /opt/omnira-media/clean]
#   --state-dir DIR          where the backup writes .external-last-ok / .cloud-last-ok      [MEDIA_PREREQ_STATE_DIR, default <repo>/backups/omnira_media]
#   --max-age-hours N        a last-ok marker older than this is a stale backup (default 26)   [MEDIA_PREREQ_MAX_AGE_HOURS]
#   --active-holds N|unknown (rollback) active rows of retention_legal_holds, from the read-only SQL of the runbook; reported, never relaxes a rule
#   --rollback-target-script PATH (rollback) the media backup script the rollback target would bring back; it must be the hold-aware one
# A schedule file named *.snapshot (an export such as `crontab -l -u omnira > f.snapshot`, `systemctl cat x.service x.timer > f.snapshot`) must be younger than 24 h (MEDIA_PREREQ_SNAPSHOT_MAX_AGE_HOURS):
# the agent runs unprivileged (ProtectHome=yes) and cannot read a user's crontab itself, so the operator exports it; a stale export proves nothing.
# Test knobs: MEDIA_PREREQ_REQUIRE_MOUNTPOINT=0 (the external dir need not be a mountpoint).
# Output: one "PREREQ <check> OK|FAIL <detail>" line per check, then "MEDIA_BACKUP_PREREQ mode=<m> result=PASS|BLOCK failures=<n>". Exit 0 = PASS, 1 = BLOCK, 2 = usage (also a block).
set -uo pipefail
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO=$(cd "$HERE/.." && pwd)

REQUIRED_CONTRACT=2
REQUIRED_CAPS="hold prune-lock storage-growth disk-alert-85"
DISK_ALERT_PCT=85

MODE=apply
SCRIPT=${MEDIA_PREREQ_SCRIPT:-}
RELEASE_SCRIPT=${MEDIA_PREREQ_RELEASE_SCRIPT:-}
REPO_ROOT=${MEDIA_PREREQ_REPO_ROOT:-$REPO}
EXT_MOUNT=${MEDIA_PREREQ_EXTERNAL_MOUNT:-/mnt/omnira-backup-external}
MEDIA_SRC=${MEDIA_PREREQ_MEDIA_SRC:-/opt/omnira-media/clean}
STATE_DIR=${MEDIA_PREREQ_STATE_DIR:-}
MAX_AGE_H=${MEDIA_PREREQ_MAX_AGE_HOURS:-26}
ACTIVE_HOLDS=unknown
ROLLBACK_TARGET=
SCHEDULES=(); ENVFILES=()
IFS=: read -r -a _s <<< "${MEDIA_PREREQ_SCHEDULES:-}"; for x in "${_s[@]:-}"; do [ -n "$x" ] && SCHEDULES+=("$x"); done
IFS=: read -r -a _e <<< "${MEDIA_PREREQ_ENV_FILES:-}"; for x in "${_e[@]:-}"; do [ -n "$x" ] && ENVFILES+=("$x"); done

usage() { sed -n '2,25p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }
while [ $# -gt 0 ]; do
  case "$1" in
    --mode) MODE=${2:-}; shift 2 ;;
    --script) SCRIPT=${2:-}; shift 2 ;;
    --schedule) SCHEDULES+=("${2:-}"); shift 2 ;;
    --env-file) ENVFILES+=("${2:-}"); shift 2 ;;
    --release-script) RELEASE_SCRIPT=${2:-}; shift 2 ;;
    --repo-root) REPO_ROOT=${2:-}; shift 2 ;;
    --external-mount) EXT_MOUNT=${2:-}; shift 2 ;;
    --media-src) MEDIA_SRC=${2:-}; shift 2 ;;
    --state-dir) STATE_DIR=${2:-}; shift 2 ;;
    --max-age-hours) MAX_AGE_H=${2:-}; shift 2 ;;
    --active-holds) ACTIVE_HOLDS=${2:-}; shift 2 ;;
    --rollback-target-script) ROLLBACK_TARGET=${2:-}; shift 2 ;;
    -h | --help) usage ;;
    *) echo "unknown option: $1" >&2; usage ;;
  esac
done
case "$MODE" in apply | rollback) ;; *) echo "bad --mode '$MODE'" >&2; exit 2 ;; esac
case "$MAX_AGE_H" in '' | *[!0-9]*) echo "bad --max-age-hours" >&2; exit 2 ;; esac
case "$ACTIVE_HOLDS" in unknown | '' | *[!0-9]*) [ "$ACTIVE_HOLDS" = unknown ] || { echo "bad --active-holds (number or 'unknown')" >&2; exit 2; } ;; esac
[ -n "$SCRIPT" ] || SCRIPT=$REPO_ROOT/scripts/backup-omnira-media.sh
[ -n "$STATE_DIR" ] || STATE_DIR=$REPO_ROOT/backups/omnira_media

FAILS=0
ok() { echo "PREREQ $1 OK $2"; }
bad() { echo "PREREQ $1 FAIL $2"; FAILS=$((FAILS + 1)); }
has_marker() { # the contract marker is a code line, never produced by the old script
  [ -f "$1" ] && grep -qE '^MEDIA_BACKUP_CONTRACT=[0-9]+$' "$1" 2>/dev/null
}
marker_version() { sed -n 's/^MEDIA_BACKUP_CONTRACT=\([0-9][0-9]*\)$/\1/p' "$1" 2>/dev/null | head -1; }
rp() { realpath -m -- "$1" 2>/dev/null || echo "$1"; }
strip_q() { local v=$1; v=${v#[\"\']}; v=${v%[\"\']}; printf '%s' "$v"; }

# ---- 1. the installed script: present, executable, hold-aware (static marker first, then its own --self-check) -----------------------------------------------------------
SCRIPT_REAL=$(rp "$SCRIPT")
SELF=""
if [ ! -f "$SCRIPT" ]; then
  bad script-installed "$SCRIPT does not exist"
elif [ ! -x "$SCRIPT" ]; then
  bad script-installed "$SCRIPT is not executable (cron would not run it)"
elif ! has_marker "$SCRIPT"; then
  bad script-version "$SCRIPT has no contract marker: it is the OLD media backup (retention prune without legal-hold awareness)"
else
  ver=$(marker_version "$SCRIPT")
  if [ "${ver:-0}" -lt "$REQUIRED_CONTRACT" ]; then
    bad script-version "$SCRIPT is contract $ver, need >= $REQUIRED_CONTRACT"
  else
    ok script-version "$SCRIPT contract=$ver (>= $REQUIRED_CONTRACT)"
  fi
fi

# effective prune mode: every assignment found in the schedule/env sources, plus the checker's own environment (collected in section 3, evaluated here once known)
declare -a PRUNE_VALUES=() PRUNE_WHERE=()
add_prune_from_file() { # file
  local f=$1 line v
  [ -r "$f" ] || return 0
  while IFS= read -r line; do
    case "$line" in \#* | ';'*) continue ;; esac
    while [[ "$line" =~ MEDIA_BACKUP_PRUNE=([^[:space:];\&\|\)]*) ]]; do
      v=$(strip_q "${BASH_REMATCH[1]}"); PRUNE_VALUES+=("$v"); PRUNE_WHERE+=("$f")
      line=${line#*"${BASH_REMATCH[0]}"}
    done
  done < "$f"
}

# ---- 2. the schedule: the files handed in must schedule exactly the installed script, and nothing else that looks like a media backup -------------------------------------
declare -a REF_DIRS=()
canonical_refs=0; elsewhere=0
if [ "${#SCHEDULES[@]}" -eq 0 ]; then
  bad schedule "no schedule file supplied (--schedule / MEDIA_PREREQ_SCHEDULES): the media backup is not provably scheduled"
else
  for sf in "${SCHEDULES[@]}"; do
    if [ ! -r "$sf" ]; then bad schedule "cannot read schedule file $sf"; continue; fi
    wd=$REPO_ROOT
    case "$sf" in *.snapshot) # an export (crontab -l, systemctl cat) taken by the operator: it describes the host only as of when it was taken
      sage=$(( ($(date +%s) - $(stat -c %Y "$sf")) / 3600 ))
      if [ "$sage" -gt "${MEDIA_PREREQ_SNAPSHOT_MAX_AGE_HOURS:-24}" ]; then bad schedule "snapshot $sf is ${sage}h old (limit ${MEDIA_PREREQ_SNAPSHOT_MAX_AGE_HOURS:-24}h): export the schedule again on the host"; continue; fi ;;
    esac
    case "$sf" in *.timer) add_prune_from_file "$sf"; continue ;; esac
    while IFS= read -r line; do
      case "$line" in '' | \#* | ';'*) continue ;; esac
      t=${line#"${line%%[![:space:]]*}"}
      case "$t" in WorkingDirectory=*) wd=$(strip_q "${t#WorkingDirectory=}"); wd=${wd#-}; continue ;; esac
      case "$t" in
        EnvironmentFile=*) ef=$(strip_q "${t#EnvironmentFile=}"); opt=0; case "$ef" in -*) opt=1; ef=${ef#-} ;; esac
          if [ -r "$ef" ]; then ENVFILES+=("$ef"); elif [ "$opt" = 0 ]; then bad env-file "EnvironmentFile $ef of $sf is unreadable: the effective MEDIA_BACKUP_PRUNE cannot be verified"; fi
          continue ;;
      esac
      # wrapper env sourced by the job line: "source FILE" / ". FILE"
      if [[ "$t" =~ (^|[[:space:];\&\|\(])(source|\.)[[:space:]]+([^[:space:];\&\|\)]+) ]]; then
        sfile=$(strip_q "${BASH_REMATCH[3]}")
        if [ -r "$sfile" ]; then ENVFILES+=("$sfile"); else bad env-file "$sfile sourced by $sf is unreadable: the effective MEDIA_BACKUP_PRUNE cannot be verified"; fi
      fi
      cdir=$wd
      if [[ "$t" =~ (^|[[:space:];\&\|\(])cd[[:space:]]+([^[:space:];\&\|\)]+) ]]; then
        cdir=$(strip_q "${BASH_REMATCH[2]}"); case "$cdir" in /*) ;; *) cdir=$REPO_ROOT/$cdir ;; esac
      fi
      # every path-like token whose basename looks like a media backup script (the monitor/test/checker scripts and logs are not)
      for tok in $(printf '%s\n' "$t" | tr -s " \t'\"();&|<>=" '\n'); do
        b=${tok##*/}
        case "$b" in
          backup-media-check.sh | backup-media-prereq-check.sh | test-* | *.log | *.tsv | *.json | *.md | *.env) continue ;;
          *backup*media* | *media*backup*) ;;
          *) continue ;;
        esac
        case "$tok" in /*) path=$tok ;; *) path=$cdir/$tok ;; esac
        real=$(rp "$path")
        REF_DIRS+=("$(dirname "$real")")
        if [ "$real" = "$SCRIPT_REAL" ]; then
          canonical_refs=$((canonical_refs + 1)); ok schedule "$sf schedules $real"
        else
          elsewhere=$((elsewhere + 1)); bad schedule "$sf schedules $real, which is NOT the installed script $SCRIPT_REAL (old copy / other path)"
        fi
      done
    done < "$sf"
    add_prune_from_file "$sf"
  done
  if [ "$canonical_refs" -eq 0 ] && [ "$elsewhere" -eq 0 ]; then
    bad schedule "no schedule entry references the media backup script (looked in: ${SCHEDULES[*]}): the backup is not scheduled"
  elif [ "$canonical_refs" -eq 0 ]; then
    bad schedule "the installed script $SCRIPT_REAL is not scheduled by any entry"
  fi
fi

# ---- 3. effective MEDIA_BACKUP_PRUNE = off (owner decision): schedule lines, env files, wrapper env and this process ----------------------------------------------------
for ef in "${ENVFILES[@]:-}"; do [ -n "$ef" ] || continue; if [ -r "$ef" ]; then add_prune_from_file "$ef"; else bad env-file "$ef is unreadable: the effective MEDIA_BACKUP_PRUNE cannot be verified"; fi; done
if [ -n "${MEDIA_BACKUP_PRUNE+x}" ]; then PRUNE_VALUES+=("$MEDIA_BACKUP_PRUNE"); PRUNE_WHERE+=("process environment"); fi
EFFECTIVE_PRUNE=""
prune_bad=0
for i in "${!PRUNE_VALUES[@]}"; do
  v=${PRUNE_VALUES[$i]}
  if [ "$v" != off ]; then bad prune-off "MEDIA_BACKUP_PRUNE='$v' set in ${PRUNE_WHERE[$i]}: the retention prune must stay off (owner decision)"; prune_bad=1; fi
  EFFECTIVE_PRUNE=$v
done
[ "$prune_bad" = 0 ] && ok prune-off "MEDIA_BACKUP_PRUNE is $([ -n "$EFFECTIVE_PRUNE" ] && echo "off (explicit)" || echo "unset (script default off)") in every source checked"

# ---- 4. the script's own answer (only when the static marker is there, so the old script is never executed) --------------------------------------------------------------
if [ -x "$SCRIPT" ] && has_marker "$SCRIPT"; then
  envargs=(); [ -n "$EFFECTIVE_PRUNE" ] && envargs+=("MEDIA_BACKUP_PRUNE=$EFFECTIVE_PRUNE")
  SELF=$(timeout 15 env -i PATH="$PATH" "${envargs[@]}" bash "$SCRIPT" --self-check 2>/dev/null | head -1)
  c=$(printf '%s' "$SELF" | sed -n 's/.*contract=\([0-9][0-9]*\).*/\1/p')
  caps=$(printf '%s' "$SELF" | sed -n 's/.*capabilities=\([^ ]*\).*/\1/p')
  if [ "${SELF%% *}" != "omnira-media-backup" ] || [ "${c:-0}" -lt "$REQUIRED_CONTRACT" ]; then
    bad self-check "the script did not answer --self-check with contract >= $REQUIRED_CONTRACT (got: '${SELF:-nothing}')"
  else
    miss=""; for cap in $REQUIRED_CAPS; do case ",$caps," in *",$cap,"*) ;; *) miss="$miss $cap" ;; esac; done
    if [ -n "$miss" ]; then bad self-check "capabilities missing:$miss (got: $caps)"; else ok self-check "$SELF"; fi
    case " $SELF " in *" prune_default=off "*) ;; *) bad self-check "prune_default is not off" ;; esac
    case " $SELF " in *" prune_mode=off "*) ;; *) bad prune-off "the script reports its effective prune_mode as not off: $SELF" ;; esac
  fi
fi
# its runtime dependencies: the hold list query and the cloud library travel with the script
sdir=$(dirname "$SCRIPT_REAL")
for dep in sql/held-media-paths.sql lib/backup-cloud.sh; do
  [ -f "$sdir/$dep" ] && ok script-deps "$sdir/$dep" || bad script-deps "$sdir/$dep is missing next to the script (the hold-aware script cannot run without it)"
done
if [ -n "$RELEASE_SCRIPT" ]; then
  if [ ! -f "$RELEASE_SCRIPT" ] || [ ! -f "$SCRIPT" ]; then bad script-hash "cannot compare with the release script $RELEASE_SCRIPT"
  elif [ "$(sha256sum < "$SCRIPT")" = "$(sha256sum < "$RELEASE_SCRIPT")" ]; then ok script-hash "installed script is byte-identical to the release's ($(sha256sum < "$SCRIPT" | cut -c1-16))"
  else bad script-hash "installed script differs from the release's script $RELEASE_SCRIPT (stale or edited copy)"; fi
fi

# ---- 5. no old media-backup script left executable next to the scheduled / installed one --------------------------------------------------------------------------------
declare -A SEEN=()
OLD_FOUND=0
for d in "$sdir" "${REF_DIRS[@]:-}"; do
  [ -n "$d" ] && [ -d "$d" ] || continue
  [ -z "${SEEN[$d]:-}" ] || continue; SEEN[$d]=1
  while IFS= read -r f; do
    b=${f##*/}
    case "$b" in backup-media-check.sh | backup-media-prereq-check.sh | test-* | setup-*) continue ;; esac
    [ "$(rp "$f")" = "$SCRIPT_REAL" ] && continue
    has_marker "$f" && continue
    # name says media backup, or the content is a media prune (omnira_media + a find -delete) without the contract
    if [[ "$b" == *backup*media* || "$b" == *media*backup* ]] || { grep -q 'omnira_media' "$f" 2>/dev/null && grep -qE -- '-delete|rclone.* delete' "$f" 2>/dev/null; }; then
      OLD_FOUND=1; bad old-script "$f is executable, looks like a media backup and has no hold-aware contract: remove it (or chmod -x and move it out of the scheduled path)"
    fi
  done < <(find "$d" -maxdepth 1 -type f -perm /111 2>/dev/null | sort)
done
[ "$OLD_FOUND" = 0 ] && ok old-script "no other executable media backup script in: ${!SEEN[*]}"

# ---- 6. external disk, 85% alert, and a fresh backup -----------------------------------------------------------------------------------------------------------------
if [ "$EXT_MOUNT" = none ]; then
  ok external-disk "none configured (cloud-only host)"
elif [ ! -d "$EXT_MOUNT" ]; then
  bad external-disk "$EXT_MOUNT does not exist (disk unplugged?)"
elif [ "${MEDIA_PREREQ_REQUIRE_MOUNTPOINT:-1}" = 1 ] && ! mountpoint -q "$EXT_MOUNT" 2>/dev/null; then
  bad external-disk "$EXT_MOUNT is not a mountpoint (the copy would land on the system disk)"
else
  use=$(df -P "$EXT_MOUNT" 2>/dev/null | awk 'NR==2 {gsub("%","",$5); print $5}')
  case "$use" in
    '' | *[!0-9]*) bad external-disk "cannot read the usage of $EXT_MOUNT" ;;
    *) if [ "$use" -ge "$DISK_ALERT_PCT" ]; then bad external-disk "$EXT_MOUNT is ${use}% full (>= ${DISK_ALERT_PCT}%, the backup's own alert threshold): free space first, the prune is off so the backup only grows"
       else ok external-disk "$EXT_MOUNT ${use}% used (< ${DISK_ALERT_PCT}%)"; fi ;;
  esac
fi
if [ -d "$MEDIA_SRC" ] && [ -n "$(find "$MEDIA_SRC" -type f -print -quit 2>/dev/null)" ]; then
  now=$(date +%s); fresh=0; seen=""
  for m in .external-last-ok .cloud-last-ok; do
    if [ -e "$STATE_DIR/$m" ]; then
      age=$(( (now - $(stat -c %Y "$STATE_DIR/$m")) / 3600 )); seen="$seen $m=${age}h"
      [ "$age" -le "$MAX_AGE_H" ] && fresh=1
    fi
  done
  if [ "$fresh" = 1 ]; then ok backup-fresh "last successful media copy:$seen (limit ${MAX_AGE_H}h)"
  else bad backup-fresh "no media backup marker newer than ${MAX_AGE_H}h in $STATE_DIR (found:${seen:- none}): the only copy of the media is stale"; fi
else
  ok backup-fresh "no media files in $MEDIA_SRC: nothing to protect"
fi

# ---- 7. rollback: never bring the old script back ---------------------------------------------------------------------------------------------------------------------
if [ "$MODE" = rollback ]; then
  ok active-holds "retention_legal_holds active rows: $ACTIVE_HOLDS (informational: the rules above hold either way; once retention_legal_holds exists the old script must not run again)"
  if [ -n "$ROLLBACK_TARGET" ]; then
    if has_marker "$ROLLBACK_TARGET" && [ "$(marker_version "$ROLLBACK_TARGET")" -ge "$REQUIRED_CONTRACT" ]; then ok rollback-target "$ROLLBACK_TARGET is hold-aware"
    else bad rollback-target "$ROLLBACK_TARGET (the script the rollback target would bring back) is NOT hold-aware: rolling back must not reinstall it; keep the current scripts/backup-omnira-media.sh"; fi
  fi
fi

if [ "$FAILS" -eq 0 ]; then echo "MEDIA_BACKUP_PREREQ mode=$MODE result=PASS failures=0"; exit 0; fi
echo "MEDIA_BACKUP_PREREQ mode=$MODE result=BLOCK failures=$FAILS"
exit 1
