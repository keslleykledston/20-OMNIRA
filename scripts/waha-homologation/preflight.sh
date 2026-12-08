#!/usr/bin/env bash
# Read-only PREFLIGHT of the real WAHA homologation (docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md). Run it before step 1 and abort
# the homologation on any FAIL. It never sends a message, never starts/stops/restarts a session, never writes to the database.
#
#   scripts/waha-homologation/preflight.sh
#
# Checks:
#   1. env file safe (600, own user, outside git) and complete; no target is a production host (HOMOLOG_PRODUCTION_HOSTS)
#   2. flags of the running api/worker (OMNIRA_GROUP_CONVERSATIONS_ENABLED, OMNIRA_WORKSPACE_OPS_ENABLED, OMNIRA_WAHA_ENABLED, ...)
#   3. version: the deployed commit equals HOMOLOG_EXPECTED_COMMIT
#   4. WAHA reachable and the session WORKING (GET /api/sessions/{name} only)
#   5. the session's webhook points to the homologation API (HOMOLOG_EXPECTED_WEBHOOK_PREFIX + connection id), not production
#   6. the test group is registered and `enabled` (wa_groups), on the expected connection
#   7. OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST is set in the worker and holds ONLY the test group + the 2 authorized participants
#   8. the Hub agent: live grant with group.read under a contract with group.read in the ceiling and a 'listed' queue scope
#
# Where the service env is read from (never printed; only the checked keys are extracted):
#   HOMOLOG_SERVICE_ENV=docker  HOMOLOG_API_CONTAINER / HOMOLOG_WORKER_CONTAINER  (docker inspect, read-only)
#   HOMOLOG_SERVICE_ENV=file    HOMOLOG_API_ENV_FILE / HOMOLOG_WORKER_ENV_FILE    (KEY=VALUE files, mode 600)
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
load_env

say "== 1. env file and targets"
require_vars HOMOLOG_WAHA_URL HOMOLOG_WAHA_API_KEY HOMOLOG_WAHA_SESSION HOMOLOG_CONNECTION_ID HOMOLOG_TENANT_ID HOMOLOG_GROUP_JID \
  HOMOLOG_PARTICIPANTS HOMOLOG_EXPECTED_WEBHOOK_PREFIX HOMOLOG_EXPECTED_COMMIT HOMOLOG_SERVICE_ENV PGHOST PGDATABASE PGUSER || true
[ "$HOMOLOG_FAILS" -eq 0 ] || die "env file $HOMOLOG_ENV_FILE incomplete ($HOMOLOG_FAILS missing)"
ok "env file $HOMOLOG_ENV_FILE: mode 600, own user, outside git"
for target in "$HOMOLOG_WAHA_URL" "$HOMOLOG_EXPECTED_WEBHOOK_PREFIX"; do
  h=$(host_of "$target")
  if is_production_host "$h"; then bad "target host '$h' is a PRODUCTION host"; else ok "target host '$h' is not a production host"; fi
done
if is_production_host "$(printf '%s' "$PGHOST" | tr 'A-Z' 'a-z')"; then bad "PGHOST is a production host"; else ok "PGHOST is not a production host"; fi

say "== 2. flags of the running services"
svc_env() { # svc_env api|worker KEY -> value ('' when unset). Reads only; prints only the requested key's value to the caller.
  local svc=$1 key=$2 src
  case $HOMOLOG_SERVICE_ENV in
    docker)
      src=$([ "$svc" = api ] && echo "${HOMOLOG_API_CONTAINER:-}" || echo "${HOMOLOG_WORKER_CONTAINER:-}")
      [ -n "$src" ] || return 1
      docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$src" 2>/dev/null | awk -v k="$key" 'index($0, k"=") == 1 {print substr($0, length(k) + 2); exit}'
      ;;
    file)
      src=$([ "$svc" = api ] && echo "${HOMOLOG_API_ENV_FILE:-}" || echo "${HOMOLOG_WORKER_ENV_FILE:-}")
      [ -n "$src" ] && [ -f "$src" ] || return 1
      awk -v k="$key" 'index($0, k"=") == 1 {v = substr($0, length(k) + 2); gsub(/^["'\'']|["'\'']$/, "", v); print v; exit}' "$src"
      ;;
    *) return 1 ;;
  esac
}
expect_flag() { # svc key expected
  local v
  if ! v=$(svc_env "$1" "$2"); then bad "$1: cannot read the service environment (HOMOLOG_SERVICE_ENV=$HOMOLOG_SERVICE_ENV)"; return; fi
  if [ "$v" = "$3" ]; then ok "$1 $2=$3"; else bad "$1 $2='${v:-<unset>}' (expected $3)"; fi
}
expect_flag api OMNIRA_WAHA_ENABLED true
expect_flag api OMNIRA_GROUP_CONVERSATIONS_ENABLED true
expect_flag api OMNIRA_WORKSPACE_OPS_ENABLED true
expect_flag worker OMNIRA_WAHA_ENABLED true
for svc in api worker; do
  envname=$(svc_env "$svc" OMNIRA_ENV || true)
  case $(printf '%s' "$envname" | tr 'A-Z' 'a-z') in
    production|prod) bad "$svc OMNIRA_ENV=$envname: this is a production deployment" ;;
    *) ok "$svc OMNIRA_ENV=${envname:-<unset>} (not production)" ;;
  esac
done
pub=$(svc_env api OMNIRA_PUBLIC_BASE_URL || true)
if [ -n "$pub" ] && ! is_production_host "$(host_of "$pub")"; then ok "api OMNIRA_PUBLIC_BASE_URL host $(host_of "$pub") (not production)"; else bad "api OMNIRA_PUBLIC_BASE_URL unset or production"; fi
wbase=$(svc_env worker OMNIRA_WAHA_BASE_URL || true)
if [ -n "$wbase" ] && ! is_production_host "$(host_of "$wbase")"; then ok "worker OMNIRA_WAHA_BASE_URL host $(host_of "$wbase") (not production)"; else bad "worker OMNIRA_WAHA_BASE_URL unset or production"; fi

say "== 3. version"
deployed=""
case $HOMOLOG_SERVICE_ENV in
  docker) for c in "${HOMOLOG_API_CONTAINER:-}" "${HOMOLOG_WORKER_CONTAINER:-}"; do
            img=$(docker inspect -f '{{.Config.Image}}' "$c" 2>/dev/null || true)
            deployed="$deployed ${img##*:}"
          done ;;
  file)   [ -n "${HOMOLOG_DEPLOYED_TREE:-}" ] && deployed=$(git -C "$HOMOLOG_DEPLOYED_TREE" rev-parse HEAD 2>/dev/null || true)
          if [ -n "$deployed" ] && [ -n "$(git -C "$HOMOLOG_DEPLOYED_TREE" status --porcelain --untracked-files=no 2>/dev/null)" ]; then
            bad "deployed tree has uncommitted changes (the binaries are not exactly $deployed)"
          fi ;;
esac
want=$HOMOLOG_EXPECTED_COMMIT
match=1
for d in $deployed; do case $d in "$want"*|sha-"$want"*|*"${want:0:7}"*) ;; *) match=0 ;; esac; done
if [ -n "${deployed// /}" ] && [ $match -eq 1 ]; then ok "deployed version matches ${want:0:12}"; else bad "deployed version '${deployed:-unknown}' does not match HOMOLOG_EXPECTED_COMMIT ${want:0:12}"; fi

say "== 4. WAHA session"
session=""
if session=$(waha_get "/api/sessions/$HOMOLOG_WAHA_SESSION" 2>/dev/null); then
  ok "WAHA reachable at $(host_of "$HOMOLOG_WAHA_URL")"
  st=$(printf '%s' "$session" | jq -r '.status // ""')
  [ "$st" = "WORKING" ] && ok "session $HOMOLOG_WAHA_SESSION WORKING" || bad "session status '$st' (expected WORKING)"
  me=$(printf '%s' "$session" | jq -r '.me.id // ""')
  if [ -n "${HOMOLOG_TEST_NUMBER:-}" ]; then
    [ "${me%%@*}" = "${HOMOLOG_TEST_NUMBER#+}" ] && ok "session number is the test number $(mask "$HOMOLOG_TEST_NUMBER")" || bad "session number $(mask "${me:-none}") is not the test number"
  fi
else
  bad "WAHA unreachable or key refused at $(host_of "$HOMOLOG_WAHA_URL")"
fi

say "== 5. webhook"
want_hook="${HOMOLOG_EXPECTED_WEBHOOK_PREFIX%/}/$HOMOLOG_CONNECTION_ID"
hooks=$(printf '%s' "$session" | jq -r '.config.webhooks[]?.url // empty' 2>/dev/null || true)
if [ -z "$hooks" ]; then
  bad "the session has no webhook configured"
else
  n=0
  while read -r u; do
    n=$((n + 1))
    if [ "$u" = "$want_hook" ]; then ok "webhook #$n points to the homologation API ($(host_of "$u"))"
    else bad "webhook #$n points to $(host_of "$u") — not the expected homologation webhook"; fi
    is_production_host "$(host_of "$u")" && bad "webhook #$n targets a PRODUCTION host"
  done <<<"$hooks"
fi

say "== 6. test group"
grp=$(sql /dev/stdin <<'SQL' || true
\getenv tenant HOMOLOG_TENANT_ID
\getenv group_jid HOMOLOG_GROUP_JID
\getenv conn HOMOLOG_CONNECTION_ID
SELECT count(*), coalesce(bool_and(enabled)::text, 'n/a'), count(*) FILTER (WHERE channel_connection_id = :'conn'::uuid)
  FROM wa_groups WHERE tenant_id = :'tenant'::uuid AND provider_group_id = :'group_jid';
SQL
)
IFS=$'\t' read -r gcount genabled gconn <<<"${grp:-0	n/a	0}"
[ "${gcount:-0}" = "1" ] && ok "group $(mask "$HOMOLOG_GROUP_JID") registered once" || bad "group $(mask "$HOMOLOG_GROUP_JID") registered ${gcount:-0} times (expected 1; or the DB is unreachable)"
[ "$genabled" = "true" ] && ok "group classified enabled" || bad "group not enabled (enabled=$genabled)"
[ "${gconn:-0}" = "1" ] && ok "group belongs to connection $HOMOLOG_CONNECTION_ID" || bad "group is not on connection $HOMOLOG_CONNECTION_ID"

say "== 7. recipient allowlist"
allow=$(svc_env worker OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST || true)
if [ -z "$allow" ]; then
  bad "worker OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST is NOT set: sends could reach anyone"
else
  norm() { # same normalization as channels/application.recipientKey for phones; ids lowercased
    local s; s=$(printf '%s' "$1" | tr 'A-Z' 'a-z' | tr -d ' ')
    case $s in
      *@g.us|*@lid) printf '%s' "$s" ;;
      *@c.us|*@s.whatsapp.net) printf '+%s' "${s%%@*}" ;;
      *) printf '+%s' "${s#+}" ;;
    esac
  }
  declare -A authorized=()
  authorized[$(norm "$HOMOLOG_GROUP_JID")]=1
  IFS=', ' read -r -a parts <<<"$HOMOLOG_PARTICIPANTS"
  np=0
  for p in "${parts[@]}"; do [ -n "$p" ] && { authorized[$(norm "$p")]=1; np=$((np + 1)); }; done
  for p in ${HOMOLOG_PARTICIPANT_IDS:-}; do authorized[$(norm "${p%,}")]=1; done
  [ $np -eq 2 ] && ok "2 authorized participants declared" || bad "HOMOLOG_PARTICIPANTS has $np entries (expected exactly 2)"
  IFS=',; ' read -r -a entries <<<"$allow"
  has_group=0; extra=0; count=0
  for e in "${entries[@]}"; do
    [ -n "$e" ] || continue
    count=$((count + 1)); k=$(norm "$e")
    [ "$k" = "$(norm "$HOMOLOG_GROUP_JID")" ] && has_group=1
    if [ -z "${authorized[$k]:-}" ]; then extra=$((extra + 1)); bad "allowlist entry $(mask "$e") is not the test group nor an authorized participant"; fi
  done
  [ $has_group -eq 1 ] && ok "allowlist contains the test group" || bad "allowlist does not contain the test group"
  [ $extra -eq 0 ] && ok "allowlist has only test destinations ($count entries)"
fi

say "== 8. Hub agent"
if [ -n "${HOMOLOG_HUB_AGENT_USER_ID:-}" ]; then
  hub=$(sql /dev/stdin <<'SQL' || true
\getenv tenant HOMOLOG_TENANT_ID
\getenv agent HOMOLOG_HUB_AGENT_USER_ID
\getenv group_jid HOMOLOG_GROUP_JID
-- grant live with group.read, under a contract whose ceiling delegates group.read and whose queue scope is 'listed' and covers the queue
-- of the test group's conversation (ADR-0061 G4, migrations 000214/000216)
SELECT count(*) FILTER (WHERE g.status = 'active' AND (g.valid_until IS NULL OR g.valid_until > now()) AND 'group.read' = ANY (g.permissions)),
       count(*) FILTER (WHERE 'group.read' = ANY (k.delegable_permissions)),
       count(*) FILTER (WHERE k.service_scope ->> 'queues' = 'listed'),
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM conversations cv JOIN wa_groups w ON w.tenant_id = cv.tenant_id AND w.id = cv.wa_group_id
                                       WHERE cv.tenant_id = g.tenant_id AND w.provider_group_id = :'group_jid'
                                         AND k.service_scope -> 'queue_ids' ? cv.queue_id::text))
  FROM effective_access_grants g JOIN hub_tenant_service_contracts k ON k.id = g.service_contract_id
 WHERE g.tenant_id = :'tenant'::uuid AND g.user_id = :'agent'::uuid;
SQL
)
  IFS=$'\t' read -r hgrant hceil hlisted hqueue <<<"${hub:-0	0	0	0}"
  [ "${hgrant:-0}" -ge 1 ] 2>/dev/null && ok "Hub agent: live grant with group.read" || bad "Hub agent: no live grant with group.read"
  [ "${hceil:-0}" -ge 1 ] 2>/dev/null && ok "contract ceiling delegates group.read" || bad "contract ceiling does not delegate group.read"
  [ "${hlisted:-0}" -ge 1 ] 2>/dev/null && ok "contract queue scope is 'listed'" || bad "contract queue scope is not 'listed'"
  [ "${hqueue:-0}" -ge 1 ] 2>/dev/null && ok "contract covers the queue of the group's conversation" || warn "contract does not (yet) cover the queue of a group conversation (no conversation yet, or queue missing)"
else
  warn "HOMOLOG_HUB_AGENT_USER_ID not set: step 11/13 cannot be checked"
fi

echo
if [ "$HOMOLOG_FAILS" -eq 0 ]; then say "RESULT preflight PASS — the homologation may start"; exit 0; fi
say "RESULT preflight FAIL ($HOMOLOG_FAILS) — do NOT start the homologation"
exit 1
