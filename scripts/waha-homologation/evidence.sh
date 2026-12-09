#!/usr/bin/env bash
# Read-only evidence collector for ONE step of docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md.
#
#   scripts/waha-homologation/evidence.sh <step-label> [--since <ISO timestamp>]
#
# Counts only (messages per state, duplicates by provider_message_id, contacts before/after, webhooks, attendances, tasks, the Hub agent's
# audit_events): never message content, never a phone number or a name. The Postgres session is read-only (lib.sh PGOPTIONS). Output goes
# to stdout and to $HOMOLOG_EVIDENCE_DIR/<timestamp>-<step>.tsv (default ~/.local/state/omnira-homolog/evidence, mode 700).
# --since defaults to HOMOLOG_SINCE from the env file, or the last hour.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
STEP=${1:?step label, e.g. 01-inbound-text}
shift
SINCE=""
while [ $# -gt 0 ]; do
  case $1 in --since) SINCE=$2; shift 2 ;; *) die "unknown argument $1" ;; esac
done
load_env
require_vars HOMOLOG_TENANT_ID HOMOLOG_GROUP_JID PGHOST PGDATABASE PGUSER || die "env file incomplete"
SINCE=${SINCE:-${HOMOLOG_SINCE:-$(date -u -d '1 hour ago' +%Y-%m-%dT%H:%M:%SZ)}}
case $STEP in *[!A-Za-z0-9._-]*) die "step label: letters, digits, . _ - only" ;; esac
out="$(evidence_dir)/$(date -u +%Y%m%dT%H%M%SZ)-$STEP.tsv"
{
  printf 'step\t%s\n' "$STEP"
  printf 'collected_at\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf 'since\t%s\n' "$SINCE"
  printf 'group\t%s\n' "$(mask "$HOMOLOG_GROUP_JID")"
  HOMOLOG_SINCE_EFFECTIVE=$SINCE HOMOLOG_HUB_AGENT_USER_ID=${HOMOLOG_HUB_AGENT_USER_ID:-} sql "$HERE/sql/evidence.sql"
} | tee "$out"
chmod 600 "$out"
echo "evidence written: $out" >&2
