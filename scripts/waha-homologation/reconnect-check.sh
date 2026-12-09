#!/usr/bin/env bash
# Post-step reconnection / deduplication check for docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md (steps 8, 9, 10 and after any step).
#
#   scripts/waha-homologation/reconnect-check.sh [--since <ISO timestamp>]
#
# Read-only: GET of the WAHA session status (no start/stop/restart), read-only SQL (counts only). Exit 0 = session WORKING, no
# duplicate, nothing stuck in `queued`; 1 = something to look at (printed as FAIL). `uncertain`/`failed` are printed, not failures:
# step 10 produces them on purpose.
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
SINCE=""
while [ $# -gt 0 ]; do
  case $1 in --since) SINCE=$2; shift 2 ;; *) die "unknown argument $1" ;; esac
done
load_env
require_vars HOMOLOG_WAHA_URL HOMOLOG_WAHA_API_KEY HOMOLOG_WAHA_SESSION HOMOLOG_TENANT_ID HOMOLOG_GROUP_JID PGHOST PGDATABASE PGUSER || die "env file incomplete"
SINCE=${SINCE:-${HOMOLOG_SINCE:-$(date -u -d '1 hour ago' +%Y-%m-%dT%H:%M:%SZ)}}

if body=$(waha_get "/api/sessions/$HOMOLOG_WAHA_SESSION" 2>/dev/null); then
  status=$(printf '%s' "$body" | jq -r '.status // ""')
  if [ "$status" = "WORKING" ]; then ok "WAHA session status WORKING"; else bad "WAHA session status '$status' (expected WORKING)"; fi
else
  bad "WAHA session status: unreachable"
fi

out=$(HOMOLOG_SINCE_EFFECTIVE=$SINCE sql "$HERE/sql/reconnect.sql")
printf '%s\n' "$out" | while IFS=$'\t' read -r k v; do printf '      %s\t%s\n' "$k" "$v"; done
val() { printf '%s\n' "$out" | awk -F'\t' -v k="$1" '$1 == k {print $2}'; }
[ "$(val duplicates.provider_message_id)" = "0" ] && ok "no duplicate provider_message_id since $SINCE" || bad "duplicate provider_message_id: $(val duplicates.provider_message_id)"
[ "$(val duplicates.capture_and_conversation)" = "0" ] && ok "no message both in the capture and in the conversation" || bad "message stored twice (capture + conversation): $(val duplicates.capture_and_conversation)"
[ "$(val stuck.queued_over_2min)" = "0" ] && ok "nothing stuck in queued > 2 min" || bad "stuck in queued > 2 min: $(val stuck.queued_over_2min)"
[ "$HOMOLOG_FAILS" -eq 0 ] && { say "RESULT reconnect-check PASS"; exit 0; }
say "RESULT reconnect-check FAIL ($HOMOLOG_FAILS)"
exit 1
