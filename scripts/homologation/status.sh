#!/usr/bin/env bash
# Proof of the running homologation environment (docs/ops/HOMOLOGATION-ENV.md). Read-only: it only asks; it never changes anything and
# never sends a message. Exit 0 = every check OK.
#
#   scripts/homologation/status.sh
#
# Checks: containers healthy and named omnira-hml-*; migrations (all files applied by the production migrator, ledger = files); api and worker
# health; Keycloak realm, issuer, two-step flow bound and OMNIRA_AUTH_ADMIN_MFA enforce in the api; NATS and JetStream; WAHA reachable with
# NO session and NO channel connection in the database; /internal/* and the Keycloak console not reachable through the edge; security
# headers of the web nginx; TLS chain of the edge.
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
set +e
hml_have_env || { echo "ABORT no $HML_ENV_FILE: scripts/homologation/up.sh creates it"; exit 2; }
cd "$HML_ROOT"
PORT=$(hml_get HML_PORT_EDGE); APP=$(hml_get HML_APP_HOST); AUTH=$(hml_get HML_AUTH_HOST); CA=$HML_CONFIG_DIR/tls/ca.crt
cx() { curl -sS --max-time 20 --cacert "$CA" --resolve "$APP:$PORT:127.0.0.1" --resolve "$AUTH:$PORT:127.0.0.1" "$@"; }
code() { cx -o /dev/null -w '%{http_code}' "$@"; }
exp() { # label want got
  [ "$2" = "$3" ] && ok "$1: $3" || bad "$1: got '$3', want '$2'"
}

say "== 1. containers of the project $HML_PROJECT (names omnira-hml-*)"
rows=$(hml_dc ps -a --format '{{.Name}}|{{.Service}}|{{.State}}|{{.Health}}|{{.ExitCode}}' 2>&1)
for svc in postgres keycloak-postgres nats valkey keycloak edge api worker web waha; do
  r=$(grep "|$svc|" <<<"$rows" | head -1)
  [ -n "$r" ] || { bad "$svc: no container"; continue; }
  IFS='|' read -r name _ st hl _ <<<"$r"
  case $name in omnira-hml-*) ;; *) bad "$svc: container '$name' is not named omnira-hml-*" ;; esac
  if [ "$st" = running ] && { [ "$hl" = healthy ] || [ -z "$hl" ]; }; then ok "$name $st ${hl:-(no healthcheck)}"; else bad "$name state=$st health=$hl"; fi
done
r=$(grep "|migrate|" <<<"$rows" | head -1); IFS='|' read -r name _ st _ ec <<<"$r"
[ "$st" = exited ] && [ "$ec" = 0 ] && ok "$name (production migrator) exited 0" || bad "migrate: state=$st exit=$ec"
host_leak=$(docker ps --format '{{.Names}} {{.Ports}}' | grep '^omnira-hml-' | grep -E '(^|[ ,])(0\.0\.0\.0|\[::\]):[0-9]+->' )
[ -z "$host_leak" ] && ok "no omnira-hml container publishes a port outside 127.0.0.1" || bad "published outside loopback: $host_leak"

say "== 2. migrations (applied by tools/migrate-sql.sh through the migrate service)"
files=$(ls migrations/*.up.sql | wc -l); last=$(ls migrations/*.up.sql | sed 's#migrations/##; s#\.up\.sql##' | sort | tail -1)
rows=$(hml_sql -c "select count(*)||'|'||max(version)||'|'||count(*) filter (where checksum is null) from schema_migrations" 2>&1)
IFS='|' read -r n maxv nocs <<<"$rows"
exp "ledger rows = migration files ($files)" "$files" "$n"
exp "last migration applied" "$last" "$maxv"
exp "ledger rows without checksum (migrator records one for each file)" 0 "$nocs"
app_role=$(hml_sql -c "select rolsuper::text||'/'||rolbypassrls::text from pg_roles where rolname='omnira_app'" 2>&1)
exp "app role omnira_app superuser/bypassrls" "false/false" "$app_role"
rls=$(hml_sql -c "select count(*) from pg_class c where relkind='r' and relnamespace='public'::regnamespace and not relrowsecurity and exists (select 1 from pg_attribute a where a.attrelid=c.oid and a.attname='tenant_id' and not a.attisdropped)" 2>&1)
exp "tenant_id tables without row level security" 0 "$rls"

say "== 3. api and worker"
exp "api /healthz (inside the container)" ok "$(docker exec "$(hml_cid api)" wget -q -O - http://localhost:8080/healthz >/dev/null 2>&1 && echo ok || echo fail)"
exp "worker /healthz (inside the container)" ok "$(docker exec "$(hml_cid worker)" wget -q -O - http://localhost:9090/healthz >/dev/null 2>&1 && echo ok || echo fail)"
exp "api through web nginx and the TLS edge /api/v1/auth/mode" 200 "$(code "https://$APP:$PORT/api/v1/auth/mode")"
exp "api OMNIRA_ENV" staging "$(docker exec "$(hml_cid api)" printenv OMNIRA_ENV)"
mfa=$(docker exec "$(hml_cid api)" wget -q -O - http://localhost:8080/metrics 2>/dev/null | awk '/^omnira_auth_admin_mfa_enforced/{print $2}')
exp "api metric omnira_auth_admin_mfa_enforced" 1 "$mfa"
exp "api OMNIRA_AI_ENABLED" false "$(docker exec "$(hml_cid api)" printenv OMNIRA_AI_ENABLED)"
exp "worker OMNIRA_TICKET_STATUS_POLL_ENABLED" "$(hml_get OMNIRA_TICKET_STATUS_POLL_ENABLED)" "$(docker exec "$(hml_cid worker)" printenv OMNIRA_TICKET_STATUS_POLL_ENABLED)"
exp "api OMNIRA_HUB_LEGACY_INBOX_ENABLED" "$(hml_get OMNIRA_HUB_LEGACY_INBOX_ENABLED)" "$(docker exec "$(hml_cid api)" printenv OMNIRA_HUB_LEGACY_INBOX_ENABLED)"

say "== 4. Keycloak (through the TLS edge, as the browser and the api reach it)"
disc=$(cx "https://$AUTH:$PORT/realms/omnira/.well-known/openid-configuration")
exp "issuer in the discovery document" "$(hml_get OMNIRA_AUTH_ISSUER)" "$(jq -r .issuer <<<"$disc" 2>/dev/null)"
exp "/admin/ console through the edge" 404 "$(code "https://$AUTH:$PORT/admin/")"
exp "realm master through the edge" 404 "$(code "https://$AUTH:$PORT/realms/master/.well-known/openid-configuration")"
if hml_kc_login 2>/dev/null; then
  st=$(env KEYCLOAK_ADMIN_PW_FILE="$HML_CONFIG_DIR/keycloak-admin.pw" KEYCLOAK_CONTAINER="$(hml_cid keycloak)" KEYCLOAK_INTERNAL_URL=http://localhost:8888 \
        KEYCLOAK_BACKUP_DIR="$HML_CONFIG_DIR/keycloak-backups" deploy/keycloak/configure-2fa.sh status 2>&1 | tail -1)
  case $st in *"browserFlow=omnira-browser-mfa"*"flow=ok"*) ok "realm omnira: $st" ;; *) bad "realm omnira two-step flow: $st" ;; esac
  prov=$(hml_kcadm get clients -r omnira -q clientId=omnira-provisioner --fields clientId 2>/dev/null | jq -r '.[0].clientId // empty')
  exp "provisioner client (invites + two-step group sync)" omnira-provisioner "$prov"
  uris=$(hml_kcadm get clients -r omnira -q clientId=omnira-web --fields redirectUris 2>/dev/null | jq -r '.[0].redirectUris | map(select(test("localhost|k3gsolutions"))) | length')
  exp "omnira-web redirect URIs naming localhost or production" 0 "$uris"
  hml_kc_logout
else bad "cannot log in to Keycloak with the admin password file"; fi

say "== 5. NATS"
exp "NATS /healthz" '{"status":"ok"}' "$(curl -sS --max-time 10 "http://127.0.0.1:$(hml_port HML_PORT_NATS_MON 19222)/healthz" | tr -d '\n ')"
js=$(curl -sS --max-time 10 "http://127.0.0.1:$(hml_port HML_PORT_NATS_MON 19222)/jsz" | jq -r '.streams // 0' 2>/dev/null)
[ "${js:-0}" -ge 1 ] 2>/dev/null && ok "JetStream enabled, $js stream(s) created by the services" || bad "JetStream streams: '${js:-?}' (the api/worker create them at start)"

say "== 6. WAHA (real engine, no WhatsApp session, no number)"
exp "WAHA /ping (public)" 200 "$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "http://127.0.0.1:$(hml_port HML_PORT_WAHA 19300)/ping")"
sessions=$(hml_waha_get "/api/sessions?all=true" 2>&1)
exp "WAHA sessions (API key accepted)" 0 "$(jq 'length' <<<"$sessions" 2>/dev/null || echo "unreadable: $(head -c 80 <<<"$sessions")")"
exp "WAHA without the API key is refused" 401 "$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "http://127.0.0.1:$(hml_port HML_PORT_WAHA 19300)/api/sessions")"
exp "WAHA image" "devlikeapro/waha:gows-2026.11.1" "$(docker inspect -f '{{.Config.Image}}' "$(hml_cid waha)")"
exp "WhatsApp channel connections in the database" 0 "$(hml_sql -c "select count(*) from channel_connections where channel = 'whatsapp'" 2>&1)"
exp "recipient allowlist is the closed value or the owner's list" ok "$( [ -n "$(hml_get OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST)" ] && echo ok || echo EMPTY)"

say "== 7. edge and web nginx: /internal not exposed, security headers, TLS"
for p in /internal/health/live /internal/metrics /internal/; do exp "https://$APP$p" 404 "$(code "https://$APP:$PORT$p")"; done
exp "WAHA webhook path is NOT reachable through the public edge (the WAHA engine posts on the compose network; only /webhooks/v1/whatsapp/meta is proxied, and it is disabled in homologation)" 405 "$(cx -o /dev/null -w '%{http_code}' -X POST -d '{}' "https://$APP:$PORT/webhooks/v1/whatsapp/waha/00000000-0000-0000-0000-000000000000")"
exp "api container publishes no host port" "" "$(docker port "$(hml_cid api)" 2>/dev/null)"
h=$(cx -sI "https://$APP:$PORT/")
for want in content-security-policy x-content-type-options x-frame-options referrer-policy permissions-policy; do
  grep -qi "^$want:" <<<"$h" && ok "header $want on /" || bad "missing header $want on /"
done
asset=$(cx "https://$APP:$PORT/" | grep -o '/assets/[^"]*\.js' | head -1)
[ -n "$asset" ] && { cx -sI "https://$APP:$PORT$asset" | grep -qi '^content-security-policy:' && ok "CSP on the asset $asset" || bad "no CSP on $asset"; } || bad "no asset found in the index"
exp "TLS chain of the edge validates with the homologation CA" 200 "$(code "https://$APP:$PORT/")"
exp "plain http to the edge port is not served" ok "$( [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:$PORT/")" != 200 ] && echo ok || echo exposed)"

echo
if [ "$HOMOLOG_FAILS" -eq 0 ]; then say "RESULT status PASS"; exit 0; fi
say "RESULT status FAIL ($HOMOLOG_FAILS)"; exit 1
