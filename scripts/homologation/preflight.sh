#!/usr/bin/env bash
# Preflight of the isolated homologation environment (docs/ops/HOMOLOGATION-ENV.md). Fails closed; never prints a secret value.
#
#   scripts/homologation/preflight.sh                  files, effective compose config, flags, allowlist, CRM address, legacy-inbox state
#   scripts/homologation/preflight.sh --static         the same without touching the database or the running containers
#   scripts/homologation/preflight.sh --check-config   also runs `omnira-api/-worker -check-config` (ephemeral containers) as production does
#   scripts/homologation/preflight.sh --real-send      run BEFORE the owner links a WhatsApp number: the recipient allowlist must hold the owner's test numbers
#   scripts/homologation/preflight.sh --for-legacy-off lists what is missing for the legacy Hub inbox to be switched off (docs/product/W5-W6-PARITY.md)
#   scripts/homologation/preflight.sh --for-poller-on  needs an ACTIVE k3g_crm connection to the homologation CRM
#
# Exit 0 = no FAIL. Reuses production-preflight.sh (--static: passwords, host compose file, Keycloak route, media, profiles) and
# scripts/waha-homologation/lib.sh (600/own-user/outside-git rule for secret files, allowlist rules identical to the worker's).
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
set +e
STATIC=0 CHECKCFG=0 REALSEND=0 FORLEGACY=0 FORPOLL=0
for a in "$@"; do
  case $a in
    --static) STATIC=1 ;; --check-config) CHECKCFG=1 ;; --real-send) REALSEND=1 ;;
    --for-legacy-off) FORLEGACY=1 ;; --for-poller-on) FORPOLL=1 ;;
    *) sed -n 2,13p "$0"; exit 2 ;;
  esac
done
finish() {
  echo
  if [ "$HOMOLOG_FAILS" -eq 0 ]; then say "RESULT preflight PASS"; exit 0; fi
  say "RESULT preflight FAIL ($HOMOLOG_FAILS)"; exit 1
}
note() { printf 'NOTE  %s\n' "$*"; }

say "== 1. secret files: mode 600, own user, outside any git tree"
if [ ! -f "$HML_ENV_FILE" ]; then bad "$HML_ENV_FILE not found (scripts/homologation/up.sh creates it on the first run)"; finish; fi
check_file_safe "$HML_ENV_FILE" "stack.env" && ok "stack.env is safe ($HML_ENV_FILE)"
cdir=$(dirname "$(realpath -e -- "$HML_ENV_FILE")")
[ "$(stat -c %a "$cdir")" = 700 ] && ok "config directory is 700" || bad "config directory $cdir must be mode 700"
for f in keycloak-admin.pw tls/ca.key tls/edge/server.key crm-homol.token; do
  [ -e "$cdir/$f" ] || continue
  check_file_safe "$cdir/$f" "$f" && ok "$f is safe"
done
# a file that holds the secrets must not carry production names (the CRM of homologation is the only k3gsolutions.com.br host allowed)
if grep -v '^#' "$HML_ENV_FILE" | grep -i 'k3gsolutions\.com\.br' | grep -viE "(^|[/@=])$HML_CRM_HOMOLOG_HOST([:/]|$)" | grep -q .; then
  bad "stack.env names a production host (k3gsolutions.com.br)"
else ok "stack.env names no production host"; fi

say "== 2. effective compose configuration (production-preflight.sh --static + isolation)"
out=$(cd "$HML_ROOT" && scripts/production-preflight.sh --static --env-file "$HML_ENV_FILE" 2>&1); rc=$?
[ $rc -eq 0 ] && ok "$out" || bad "$out"
cfg=$(hml_dc config --format json 2>&1); rc=$?
if [ $rc -ne 0 ]; then bad "docker compose config failed: $(printf '%s' "$cfg" | head -1 | cut -c1-160)"
else
  res=$(printf '%s' "$cfg" | python3 -I "$HERE/preflight-config-check.py")
  while IFS= read -r l; do case $l in OK\ *) ok "${l#OK }" ;; FAIL\ *) bad "${l#FAIL }" ;; esac; done <<<"$res"
fi
if [ "$CHECKCFG" -eq 1 ]; then
  say "   -check-config of api and worker (ephemeral containers; --db is NOT run: nothing connects)"
  out=$(cd "$HML_ROOT" && scripts/production-preflight.sh --env-file "$HML_ENV_FILE" 2>&1); rc=$?
  [ $rc -eq 0 ] && ok "api and worker accept the configuration" || bad "check-config: $(printf '%s' "$out" | tail -3 | cut -c1-300)"
fi

say "== 3. recipient allowlist (no real send without it)"
allow=$(hml_get OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST)
if [ -z "$allow" ]; then
  bad "OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST is empty: the worker would send to ANY recipient (the closed value is $HML_ALLOWLIST_CLOSED)"
elif [[ $allow == *$'\n'* ]]; then bad "allowlist has a line break"
else
  n=0 real=0 invalid=0
  IFS=',; ' read -r -a entries <<<"$allow"
  for e in "${entries[@]}"; do
    [ -n "$e" ] || continue
    n=$((n + 1))
    if k=$(allowlist_key "$e"); then [ "$k" = "$HML_ALLOWLIST_CLOSED" ] || real=$((real + 1)); else invalid=$((invalid + 1)); bad "allowlist entry #$n is not an E.164 number, @c.us, @lid or @g.us id (the worker would refuse to start)"; fi
  done
  if [ "$invalid" -eq 0 ] && [ "$real" -eq 0 ]; then
    if [ "$REALSEND" -eq 1 ]; then bad "allowlist is still the closed value: the owner has not defined the test numbers (--real-send refuses)"
    else ok "allowlist is the closed value: the worker can reach nobody (no number is linked either)"; fi
  elif [ "$invalid" -eq 0 ]; then
    ok "allowlist holds $real owner entries (masked: $(for e in "${entries[@]}"; do [ -n "$e" ] && [ "$(allowlist_key "$e" 2>/dev/null)" != "$HML_ALLOWLIST_CLOSED" ] && printf '%s ' "$(mask "$e")"; done))"
    [[ $allow == *"$HML_ALLOWLIST_CLOSED"* ]] && warn "the closed placeholder is still in the list; remove it"
  fi
fi

say "== 4. CRM of homologation (never production)"
crm_host_ok() { # label host scheme port
  local label=$1 h=$2 sch=$3 port=$4
  if [ "$h" = "$HML_CRM_PRODUCTION_HOST" ] || is_production_host "$h"; then bad "$label points to the PRODUCTION CRM ($h)"; return 1; fi
  if [ "$h" != "$HML_CRM_HOMOLOG_HOST" ]; then bad "$label host '$h' is not the homologation CRM ($HML_CRM_HOMOLOG_HOST)"; return 1; fi
  if [ "$sch" != https ]; then bad "$label scheme '$sch': the CRM is called only over https"; return 1; fi
  case $port in default|443|8443) ;; *) bad "$label port $port: allowed are 443 and 8443"; return 1 ;; esac
  ok "$label -> $sch://$h:$port (homologation CRM, public https)"
}
declared=$(hml_get HML_CRM_BASE_URL)
if [ -n "$declared" ]; then
  dh=$(host_of "$declared"); dsch=${declared%%://*}; dport=$(printf '%s' "$declared" | sed -E 's#^[a-zA-Z]+://[^/:]+(:([0-9]+))?.*$#\2#'); : "${dport:=default}"
  crm_host_ok "HML_CRM_BASE_URL" "$dh" "$dsch" "$dport"
else note "HML_CRM_BASE_URL not declared in stack.env (optional: the address the owner will type in Integrações)"; fi
if [ -e "$cdir/crm-homol.token" ]; then ok "CRM token file present (mode checked above); its content is never read here"; else note "no crm-homol.token: the owner keeps the CRM homologation token in a 600 file and pastes it into Integrações > CRM K3G (docs/ops/K3G-CRM-HOMOLOGATION.md)"; fi
poll=$(hml_get OMNIRA_TICKET_STATUS_POLL_ENABLED)
case ${poll:-false} in true|false) ;; *) bad "OMNIRA_TICKET_STATUS_POLL_ENABLED='$poll' (true or false)" ;; esac
active=0 conns=0
# the database exists only after the migrate service ran: before that there is nothing to read (not a failure)
DB_READY=0
if [ "$STATIC" -eq 0 ] && [ -n "$(hml_cid postgres)" ] && [ "$(hml_sql -c "select to_regclass('public.channel_connections') is not null and to_regclass('public.effective_access_grants') is not null" 2>/dev/null)" = t ]; then DB_READY=1; fi
if [ "$DB_READY" -eq 1 ]; then
  if ! command -v go >/dev/null; then bad "go is required to read the CRM address of the connections (crmident): fail closed"
  else
    mkdir -p "$cdir/bin"
    if (cd "$HML_ROOT" && CGO_ENABLED=0 go build -o "$cdir/bin/crmident" ./scripts/homologation/crmident) 2>/dev/null; then
      idents=$(printf 'postgres://omnira:%s@127.0.0.1:%s/%s?sslmode=disable\n%s\n' "$(hml_get POSTGRES_PASSWORD)" "$(hml_port HML_PORT_PG 19433)" "$(hml_get OMNIRA_DB_NAME)" "$(hml_get OMNIRA_CREDENTIALS_KEY)" | "$cdir/bin/crmident" 2>&1); rc=$?
      if [ $rc -ne 0 ]; then bad "crmident could not read the connections: $(printf '%s' "$idents" | head -1 | cut -c1-200)"
      else
        while IFS=$'\t' read -r tag cid tid st sch h port; do
          [ "$tag" = conn ] || continue
          conns=$((conns + 1))
          if [ -z "$h" ]; then bad "k3g_crm connection ${cid:0:8} (org ${tid:0:8}): credential $sch"; continue; fi
          crm_host_ok "k3g_crm connection ${cid:0:8} (org ${tid:0:8}, $st)" "$h" "$sch" "$port" && [ "$st" = active ] && active=$((active + 1))
        done <<<"$idents"
        [ "$conns" -eq 0 ] && note "no k3g_crm connection in the homologation database yet (depends on the owner: base_url of the homologation CRM + token in Integrações)"
      fi
    else bad "cannot build crmident (go build failed): fail closed"; fi
  fi
else note "CRM connections not read (--static, the stack is down, or the database is not migrated yet)"; fi
if [ "$FORPOLL" -eq 1 ]; then
  [ "$conns" -gt 0 ] && [ "$active" -gt 0 ] && ok "$active active k3g_crm connection(s) to the homologation CRM: the poller may be switched on (worker only)" || bad "no ACTIVE k3g_crm connection to the homologation CRM: do not switch the poller on"
fi
if [ "${poll:-false}" = true ] && [ "$DB_READY" -eq 1 ] && [ "$active" -eq 0 ]; then bad "OMNIRA_TICKET_STATUS_POLL_ENABLED=true without an active homologation CRM connection"; fi
[ "${poll:-false}" = false ] && ok "ticket status poller is OFF (switch on with scripts/homologation/up.sh poller on)"

say "== 5. legacy Hub inbox (OMNIRA_HUB_LEGACY_INBOX_ENABLED)"
legacy=$(hml_get OMNIRA_HUB_LEGACY_INBOX_ENABLED)
case ${legacy:-true} in true) ok "legacy inbox ON (the current default); off with: scripts/homologation/up.sh legacy-inbox off" ;; false) ok "legacy inbox OFF in homologation (back with: scripts/homologation/up.sh legacy-inbox on)" ;;
  *) bad "OMNIRA_HUB_LEGACY_INBOX_ENABLED='$legacy' (true or false)" ;; esac
if [ "$DB_READY" -eq 1 ]; then
  counts=$("$HERE/grants-inventory.sh" --counts 2>&1); rc=$?
  if [ $rc -ne 0 ]; then
    if [ "$FORLEGACY" -eq 1 ]; then bad "cannot count the grants (fail closed): $(printf '%s' "$counts" | head -1 | cut -c1-160)"; else warn "cannot count the grants: $(printf '%s' "$counts" | head -1 | cut -c1-160)"; fi
  else
    g=$(awk -F'\t' '$1=="grants_vivos_sem_conversation_read"{print $2}' <<<"$counts"); t=$(awk -F'\t' '$1=="teto_sem_conversation_read"{print $2}' <<<"$counts")
    l=$(awk -F'\t' '$1=="contratos_legacy_all_com_concessao_viva"{print $2}' <<<"$counts")
    miss=0
    if [ "${g:-0}" -gt 0 ]; then miss=1; printf 'MISS  %s live grant(s) without conversation.read: only the legacy inbox serves them (ids: scripts/homologation/grants-inventory.sh)\n' "$g"; fi
    if [ "${t:-0}" -gt 0 ]; then miss=1; printf 'MISS  %s of them under a contract whose ceiling has no conversation.read: raise the ceiling (hubctl serving ceiling) or accept\n' "$t"; fi
    if [ "${l:-0}" -gt 0 ]; then miss=1; printf 'MISS  %s legacy_all contract(s) with live grants: review the queue scope (listed/none) with the administrator\n' "$l"; fi
    [ "$miss" -eq 0 ] && ok "parity: no live grant without conversation.read, no legacy_all contract with live grants"
    note "NOT COVERED by tests (docs/product/W5-W6-PARITY.md): transfer/claim race through the delegated path; real browser with the switch off; grant with only conversation.read shows an empty name"
    if [ "$FORLEGACY" -eq 1 ]; then [ "$miss" -eq 0 ] && ok "legacy inbox may be switched off" || bad "legacy inbox parity incomplete (MISS above)"; fi
  fi
elif [ "$FORLEGACY" -eq 1 ]; then bad "the stack is not running or the database is not migrated: the grants cannot be counted (fail closed)"; fi

finish
