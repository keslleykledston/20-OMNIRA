#!/usr/bin/env bash
# The 22 operational journeys of docs/product/PRODUCT-RECOVERY.md §8, executed END TO END on one isolated, throwaway stack:
#
#   PostgreSQL (production migrator, application role omnira_app, RLS + signed session context in enforce)   REAL, throwaway container
#   NATS JetStream                                                                                              REAL, throwaway container
#   Keycloak (the production realm file + this run's people, created by this script)                           REAL, throwaway container
#   omnira-api and omnira-worker built from the tree under test, OIDC sign-in                                   REAL processes
#   the web app (vite build of the tree under test, served by vite preview, /api proxied to the api)            REAL bundle
#   Chromium driven by Playwright                                                                               REAL browser
#   WhatsApp (WAHA), the K3G CRM/service desk, clamd and (with --copilot) Gemini                                SIMULATED (web/e2e-journeys/fake-providers.mjs)
#
# The WAHA simulator receives the session creation from OMNIRA (webhook URL + HMAC key) and later sends inbound events signed with that key,
# exactly like WAHA; it records every send. Nothing here reaches WhatsApp, a real CRM, the deployed stack or any omnira-* container.
# Every container is named jrn-<run>-*, labelled com.omnira.integration-test=true, and removed WITH its volumes at the end (also on failure).
#
# Usage: scripts/e2e-journeys.sh [--ref <commit>] [--keep] [--no-scripts] [--copilot] [-g <playwright grep>] [-- <more playwright args>]
#   --copilot       the CP.05 Copilot journeys (web/e2e-copilot) INSTEAD of the 22 operational ones: Copilot + delegated Copilot + media flags ON, platform AI = the SIMULATED
#                   Gemini (OMNIRA_AI_GEMINI_BASE_URL, honoured only with OMNIRA_ENV=test), a platform token budget, Hub grant with the `copiloto` preset; a second phase
#                   restarts the api with every Copilot flag OFF (rollback by flags). No real Gemini, CRM or WhatsApp is ever contacted.
#   --real-gemini   with --copilot: the platform AI is the REAL Gemini instead of the simulator (WhatsApp, CRM and clamd stay simulated; every conversation is synthetic).
#                   The key comes ONLY from a file (never the chat, never argv): E2E_GEMINI_KEY_FILE=<path, mode 600>, plus E2E_GEMINI_MODEL (a model id the owner chose; none is
#                   fixed in the code), E2E_GEMINI_PRICE_IN / E2E_GEMINI_PRICE_OUT (USD per 1M tokens, AT OR ABOVE the published price of the day: the guard over-reserves) and
#                   E2E_GEMINI_CAP_TOKENS (hard stop of the platform budget; default 200000) and optionally E2E_GEMINI_CAP_USD (hard stop in US$; the guard reserves above the published price). Run only the real spec: `-g REAL`. Costs real money, within that cap.
#   --ref <commit>  run against that commit: `git archive` of it into the work dir; only the harness (web/e2e-journeys, the Playwright config)
#                   is taken from this checkout. Default: the working tree of this checkout.
#   --keep          leave the stack running and print how to re-run Playwright against it (stop it with: docker rm -fv $(docker ps -aq -f name=jrn-<run>))
#   --no-scripts    skip J21/J22 (migration sequence/roundtrip and the compose clean room): they start their own throwaway stacks and take minutes
# Output: the Playwright list, then one line per journey (PASS/FAIL + classification) and the file $E2E_OUT/journeys-summary.txt.
set -euo pipefail
umask 077   # the run's output (api/worker logs, screenshots, state) can hold simulator credentials and test data: owner-only, also in the /tmp copy
HERE="$(cd "$(dirname "$0")/.." && pwd)"
REF=""; KEEP=0; SCRIPTS=1; COPILOT=0; NOROLL=0; REAL_GEMINI=0; PWARGS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --ref) REF="$2"; shift 2 ;;
    --keep) KEEP=1; shift ;;
    --no-scripts) SCRIPTS=0; shift ;;
    --copilot) COPILOT=1; SCRIPTS=0; shift ;;
    --real-gemini) COPILOT=1; SCRIPTS=0; NOROLL=1; REAL_GEMINI=1; shift ;;   # CP.08: the REAL Gemini (synthetic data only); see the block below
    --no-rollback) NOROLL=1; shift ;;   # with --copilot: skip phase 2 (the api restarted with the flags OFF), e.g. to iterate on a --keep stack with the flags ON
    -g) PWARGS+=(-g "$2"); shift 2 ;;
    --) shift; PWARGS+=("$@"); break ;;
    *) PWARGS+=("$1"); shift ;;
  esac
done

RUN=jrn-$$
WORK=$(mktemp -d); chmod 700 "$WORK"
OUT="${E2E_OUT:-$WORK/out}"; mkdir -p "$OUT"; chmod 700 "$OUT"
LBL=(--label com.omnira.integration-test=true --label "com.omnira.integration-test.run=$RUN")
free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
# the CRM network policy only accepts ports 443/8443 (production policy, not relaxable), so the simulated CRM must own <loopback address>:8443. A second stack at the same time
# (e.g. the real-Gemini one next to a kept synthetic stack) takes another loopback address: E2E_CRM_HOST=127.0.0.2 (the whole 127.0.0.0/8 is released for the tenants below)
CRMHOST="${E2E_CRM_HOST:-127.0.0.1}"
case "$CRMHOST" in 127.*.*.*) ;; *) echo "E2E_CRM_HOST must be a 127.x.y.z loopback address"; exit 1 ;; esac
if (exec 3<>/dev/tcp/$CRMHOST/8443) 2>/dev/null; then echo "$CRMHOST:8443 is in use: the simulated CRM needs it (CRM network policy: ports 443/8443 only; another stack? use E2E_CRM_HOST=127.0.0.2)"; exit 1; fi
APIPORT=$(free_port); WEBPORT=$(free_port); KCPORT=$(free_port); WAHAPORT=$(free_port); CRMPORT=8443; AVPORT=$(free_port); CTLPORT=$(free_port); GEMPORT=$(free_port)
PIDS=()
cleanup() {
  local rc=$?
  if [ "$KEEP" = 1 ]; then echo "--keep: stack $RUN left running (rc=$rc). env: $WORK/env.sh. stop: docker rm -fv \$(docker ps -aq -f name=$RUN-); docker network rm $RUN-net; kill ${PIDS[*]} \$(pgrep -f '$WORK/(bin|dist)'); rm -rf $WORK"; return; fi
  for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
  for p in $(pgrep -f -- "vite preview --outDir $WORK/dist|$WORK/bin/" || true); do kill "$p" 2>/dev/null || true; done   # npx starts vite as a grandchild
  docker ps -aq --filter "name=$RUN-" | xargs -r docker rm -fv >/dev/null 2>&1 || true
  docker network rm "$RUN-net" >/dev/null 2>&1 || true
  shred -u "$WORK"/realm.json 2>/dev/null || true
  [ -n "${E2E_OUT:-}" ] || { cp -r "$OUT" "/tmp/$RUN-out" && chmod -R go-rwx "/tmp/$RUN-out"; } 2>/dev/null || true
  rm -rf "$WORK" 2>/dev/null || true
  exit "$rc"
}
trap cleanup EXIT INT TERM

echo "== host load (the timings below are under this load): $(cut -d' ' -f1-3 /proc/loadavg), $(nproc) cpus"
# ---------- source under test ----------
SRC="$HERE"
if [ -n "$REF" ]; then
  COMMIT=$(git -C "$HERE" rev-parse --verify "$REF^{commit}")
  mkdir -p "$WORK/src"; git -C "$HERE" archive "$COMMIT" | tar -x -C "$WORK/src"
  rm -rf "$WORK/src/web/e2e-journeys" "$WORK/src/web/e2e-copilot"; cp -r "$HERE/web/e2e-journeys" "$HERE/web/e2e-copilot" "$WORK/src/web/"; cp "$HERE/web/playwright.journeys.config.ts" "$HERE/web/playwright.copilot.config.ts" "$WORK/src/web/"
  SRC="$WORK/src"
else
  COMMIT="$(git -C "$HERE" rev-parse HEAD)$(git -C "$HERE" diff --quiet HEAD -- . ':!docs' 2>/dev/null || echo '+dirty')"
fi
NM="${E2E_NODE_MODULES:-$HERE/web/node_modules}"
[ -d "$NM" ] || { echo "web/node_modules missing (npm ci in web/, or E2E_NODE_MODULES=<dir>)"; exit 1; }
[ -e "$SRC/web/node_modules" ] || ln -s "$(readlink -f "$NM")" "$SRC/web/node_modules"
echo "== tree under test: $COMMIT ($SRC)"

# ---------- people (Keycloak ids are the OIDC subjects) ----------
rnd() { head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c "$1"; }
uuid() { cat /proc/sys/kernel/random/uuid; }
CLIENT_SECRET=$(rnd 32); KC_ADMIN_PW=$(rnd 20)
PEOPLE=(adminA:ana.admin@e2e.test:Ana:Admin agent1:bruno.agente@e2e.test:Bruno:Agente agent2:carla.agente@e2e.test:Carla:Agente
        adminB:davi.adminb@e2e.test:Davi:AdminB hubagent:hugo.hub@e2e.test:Hugo:Hub outsider:otto.fora@e2e.test:Otto:Fora
        operator:paula.operadora@e2e.test:Paula:Operadora)
declare -A UID_OF PW_OF MAIL_OF NAME_OF
KC_PEOPLE=()
for p in "${PEOPLE[@]}"; do
  IFS=: read -r key mail first last <<<"$p"
  UID_OF[$key]=$(uuid); PW_OF[$key]="Aa1$(rnd 14)"; MAIL_OF[$key]=$mail; NAME_OF[$key]="$first $last"
  KC_PEOPLE+=("${UID_OF[$key]}:${PW_OF[$key]}:$mail:$first:$last")
done
ISSUER="http://127.0.0.1:$KCPORT/realms/omnira"
python3 - "$WORK/realm.json" "$WEBPORT" "$CLIENT_SECRET" "$SRC/deploy/keycloak/omnira-realm.json" "${KC_PEOPLE[@]}" <<'PY'
import json, sys
out, web, secret, realm, *people = sys.argv[1:]
d = json.load(open(realm))
c = next(c for c in d['clients'] if c['clientId'] == 'omnira-web')
c['secret'] = secret
c['redirectUris'] += [f'http://127.0.0.1:{web}/api/v1/auth/oidc/callback']
c['webOrigins'] += [f'http://127.0.0.1:{web}']
c.setdefault('attributes', {})['post.logout.redirect.uris'] = f'http://127.0.0.1:{web}/login'
d['users'] = []
for p in people:
    uid, pw, email, first, last = p.split(':')
    d['users'].append({'id': uid, 'username': email, 'email': email, 'emailVerified': True, 'enabled': True, 'firstName': first, 'lastName': last,
                       'credentials': [{'type': 'password', 'value': pw, 'temporary': False}]})
json.dump(d, open(out, 'w'))
PY
chmod 600 "$WORK/realm.json"

# ---------- infrastructure ----------
export OMNIRA_SESSION_CTX_KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')
PG=$RUN-pg; NATS=$RUN-nats; KC=$RUN-kc; VK=$RUN-valkey
echo "== throwaway PostgreSQL, NATS, Valkey, Keycloak"
# Keycloak keeps its own data in a separate database of the same throwaway PostgreSQL (its own network), NOT the dev-mode H2 file: under heavy host
# load H2 corrupts its file when a connection acquisition times out (seen 2026-12-08: MVStoreException -> every login "invalid_user_credentials").
# E2E_DOCKER_SUBNET=<cidr>: an explicit subnet for the stack network, for a host whose Docker default address pools are exhausted ("all predefined address pools have been fully subnetted")
docker network create "${LBL[@]}" ${E2E_DOCKER_SUBNET:+--subnet "$E2E_DOCKER_SUBNET"} "$RUN-net" >/dev/null
docker run -d --name "$PG" --network "$RUN-net" "${LBL[@]}" -e POSTGRES_USER=omnira -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=journeys -p 127.0.0.1::5432 postgres:16-alpine >/dev/null
docker run -d --name "$NATS" "${LBL[@]}" -p 127.0.0.1::4222 nats:2.10-alpine -js >/dev/null
# presence (Valkey) is throwaway too: without it the processes used the host's own Valkey (OMNIRA_VALKEY_URL default redis://localhost:6379) and wrote the synthetic users' presence there (HML.01)
docker run -d --name "$VK" "${LBL[@]}" -p 127.0.0.1::6379 valkey/valkey:8-alpine >/dev/null
for i in $(seq 1 120); do [ "$(docker logs "$PG" 2>&1 | grep -c 'database system is ready to accept connections')" -ge 2 ] && break; sleep 1; done
docker exec "$PG" psql -U omnira -d journeys -qc "CREATE DATABASE keycloak" >/dev/null
docker run -d --name "$KC" --network "$RUN-net" "${LBL[@]}" -p "127.0.0.1:$KCPORT:$KCPORT" \
  -e KEYCLOAK_ADMIN=admin -e KEYCLOAK_ADMIN_PASSWORD="$KC_ADMIN_PW" -e KC_HTTP_PORT="$KCPORT" -e KC_HOSTNAME="http://127.0.0.1:$KCPORT" -e KC_HOSTNAME_STRICT=true -e KC_HTTP_ENABLED=true \
  -e KC_DB=postgres -e KC_DB_URL="jdbc:postgresql://$PG:5432/keycloak" -e KC_DB_USERNAME=omnira -e KC_DB_PASSWORD=pw \
  -v "$WORK/realm.json:/opt/keycloak/data/import/omnira-realm.json:ro" quay.io/keycloak/keycloak:25.0 start-dev --import-realm >/dev/null
PGPORT=$(docker port "$PG" 5432/tcp | head -1 | cut -d: -f2); NATSPORT=$(docker port "$NATS" 4222/tcp | head -1 | cut -d: -f2); VKPORT=$(docker port "$VK" 6379/tcp | head -1 | cut -d: -f2)
psql_o() { docker exec -i "$PG" psql -U omnira -d journeys -X -q -At -v ON_ERROR_STOP=1 "$@"; }

echo "== migrations (production migrator, SESSION_CTX_MODE=enforce)"
T0=$(date +%s)
docker run --rm --network "container:$PG" -v "$SRC/migrations:/migrations:ro" -v "$SRC/tools:/tools:ro" \
  -e PGHOST=127.0.0.1 -e PGUSER=omnira -e PGPASSWORD=pw -e PGDATABASE=journeys -e OMNIRA_SESSION_CTX_KEY="$OMNIRA_SESSION_CTX_KEY" -e SESSION_CTX_MODE=enforce \
  postgres:16-alpine sh /tools/migrate-sql.sh up | tail -1
echo "   last migration: $(psql_o -c "SELECT max(version) FROM schema_migrations") ($(( $(date +%s) - T0 ))s)"

echo "== build api, worker, hubctl (Go) and the web bundle"
mkdir -p "$WORK/bin"
build_go() {
  if command -v go >/dev/null; then (cd "$SRC" && GOFLAGS=-buildvcs=false go build -o "$WORK/bin/$1" "./apps/$2"); else
    docker run --rm -u "$(id -u):$(id -g)" -v omnira-gomod:/go -v "$SRC:/src" -v "$WORK/bin:/out" -w /src -e GOFLAGS=-buildvcs=false -e GOCACHE=/go/cache golang:1.25 go build -o "/out/$1" "./apps/$2"; fi
}
T0=$(date +%s)
build_go api api/cmd/omnira-api; build_go worker worker/cmd/omnira-worker; build_go hubctl hubctl/cmd/omnira-hubctl
(cd "$SRC/web" && npx vite build --outDir "$WORK/dist" >"$WORK/web-build.log" 2>&1) || { tail -20 "$WORK/web-build.log"; echo "web build failed"; exit 1; }
echo "   built in $(( $(date +%s) - T0 ))s"
APPDB="postgres://omnira_app:omnira_app@127.0.0.1:$PGPORT/journeys?sslmode=disable"
ctl() { OMNIRA_DATABASE_URL="$APPDB" "$WORK/bin/hubctl" --operator e2e-journeys "$@"; }

echo "== seed: tenants A and B, seven people (memberships, agent profiles, default queue), a Hub (reply grant on A for Hugo, who is also an agent of B; Paula operates the platform)"
TA=$(uuid); TB=$(uuid)
psql_o <<SQL
INSERT INTO tenants (id, legal_name, trade_name, status) VALUES ('$TA','ISP Roraima Ltda','ISP Roraima','active'), ('$TB','NorteNet Telecom','NorteNet','active');
INSERT INTO queues (id, tenant_id, name, mode, is_default) VALUES (gen_random_uuid(), '$TA', 'Geral', 'manual', true), (gen_random_uuid(), '$TB', 'Geral', 'manual', true);
SQL
for key in adminA agent1 agent2 adminB hubagent operator; do
  psql_o <<SQL
INSERT INTO users (id, external_subject, email, display_name) VALUES ('${UID_OF[$key]}', 'legacy-$key', '${MAIL_OF[$key]}', '${NAME_OF[$key]}');
INSERT INTO user_identities (user_id, issuer, subject, email, display_name, email_verified) VALUES ('${UID_OF[$key]}', '$ISSUER', '${UID_OF[$key]}', '${MAIL_OF[$key]}', '${NAME_OF[$key]}', true);
SQL
done
member() { psql_o -c "INSERT INTO memberships (tenant_id, user_id, role_id, status) SELECT '$1', '${UID_OF[$2]}', id, 'active' FROM roles WHERE tenant_id IS NULL AND key = '$3'"; }
member "$TA" adminA tenant_admin; member "$TA" agent1 tenant_agent; member "$TA" agent2 tenant_agent; member "$TB" adminB tenant_admin; member "$TB" hubagent tenant_agent
psql_o <<SQL
INSERT INTO agent_profiles (tenant_id, membership_id, status) SELECT tenant_id, id, 'active' FROM memberships WHERE tenant_id = '$TA' AND user_id IN ('${UID_OF[agent1]}', '${UID_OF[agent2]}', '${UID_OF[adminA]}');
INSERT INTO queue_members (tenant_id, queue_id, user_id, available, capacity)
  SELECT q.tenant_id, q.id, u.id, true, 5 FROM queues q CROSS JOIN (VALUES ('${UID_OF[agent1]}'::uuid), ('${UID_OF[agent2]}'::uuid), ('${UID_OF[adminA]}'::uuid)) AS u(id) WHERE q.tenant_id = '$TA';
SQL
HUB=$(ctl hub create --name "Hub E2E" | awk '{print $NF}')
ctl member add --hub "$HUB" --email "${MAIL_OF[hubagent]}" >/dev/null
ctl member add --hub "$HUB" --email "${MAIL_OF[operator]}" --role hub_admin >/dev/null
ctl platform-operator add --email "${MAIL_OF[operator]}" >/dev/null
# every queue of A, an explicit choice (000219); a tree without --queues (before 000219) covered every queue by default
ctl contract create --hub "$HUB" --tenant "$TA" --queues all >/dev/null 2>&1 || ctl contract create --hub "$HUB" --tenant "$TA" >/dev/null
ctl grant add --hub "$HUB" --tenant "$TA" --email "${MAIL_OF[hubagent]}" --reply >/dev/null
# ADR-0040: the delegated serving (the person works INSIDE company A through the Hub: the operation in the Workspace, X-Omnira-Acting-As)
SERVE_PRESET=atendimento; [ "$COPILOT" = 1 ] && SERVE_PRESET=copiloto   # --copilot: the Hub agent also holds copilot.use (the preset adds it, ticket.* included)
ctl serving ceiling --hub "$HUB" --tenant "$TA" --preset "$SERVE_PRESET" >/dev/null
ctl serving grant --hub "$HUB" --tenant "$TA" --email "${MAIL_OF[hubagent]}" --preset "$SERVE_PRESET" >/dev/null
ctl reconcile >/dev/null

echo "== simulated providers (WAHA, CRM, clamd)"
WAHA_KEY=$(rnd 24); CRM_TOKEN=$(rnd 24)
FAKE_GEMINI_PORT=$([ "$COPILOT" = 1 ] && echo "$GEMPORT" || echo 0) FAKE_WAHA_PORT=$WAHAPORT FAKE_CRM_PORT=$CRMPORT FAKE_CRM_HOST=$CRMHOST FAKE_AV_PORT=$AVPORT FAKE_CTL_PORT=$CTLPORT FAKE_WAHA_KEY=$WAHA_KEY FAKE_CRM_TOKEN=$CRM_TOKEN \
  FAKE_SESSIONS_FILE="$WORK/fake-sessions.json" node "$SRC/web/e2e-journeys/fake-providers.mjs" >"$OUT/fake-providers.log" 2>&1 &
PIDS+=($!)
for i in $(seq 1 40); do curl -sf --max-time 2 "http://127.0.0.1:$CTLPORT/health" >/dev/null 2>&1 && break; sleep 0.25; done

echo "== wait for Keycloak"
for i in $(seq 1 180); do curl -sf --max-time 2 "$ISSUER/.well-known/openid-configuration" >/dev/null 2>&1 && break; sleep 1; done
curl -sf --max-time 2 "$ISSUER/.well-known/openid-configuration" >/dev/null || { echo "Keycloak did not come up"; docker logs "$KC" 2>&1 | tail -20; exit 1; }

echo "== omnira-api + omnira-worker (OIDC, WAHA -> simulator, media dir, groups as conversations, service context, Hub, AI OFF)"
MEDIA="$WORK/media"; mkdir -p "$MEDIA"; chmod 700 "$MEDIA"
CRED_KEY="$(head -c32 /dev/urandom | base64)"
COMMON=(OMNIRA_DATABASE_URL="$APPDB" OMNIRA_ENV=test OMNIRA_NATS_URL="nats://127.0.0.1:$NATSPORT" OMNIRA_VALKEY_URL="redis://127.0.0.1:$VKPORT/0" OMNIRA_CREDENTIALS_KEY="$CRED_KEY"
  OMNIRA_SESSION_CTX_KEY="$OMNIRA_SESSION_CTX_KEY"
  OMNIRA_WAHA_ENABLED=true OMNIRA_WAHA_BASE_URL="http://127.0.0.1:$WAHAPORT" OMNIRA_WAHA_API_KEY="$WAHA_KEY"
  OMNIRA_PUBLIC_BASE_URL="http://127.0.0.1:$APIPORT" OMNIRA_WEB_BASE_URL="http://127.0.0.1:$WEBPORT"
  OMNIRA_MEDIA_DIR="$MEDIA" OMNIRA_CLAMAV_ADDR="127.0.0.1:$AVPORT"
  OMNIRA_GROUP_CONVERSATIONS_ENABLED=true OMNIRA_SERVICE_CONTEXT_ENABLED=true OMNIRA_WORKSPACE_OPS_ENABLED=true
  OMNIRA_HUB_API_ENABLED=true OMNIRA_HUB_ADMIN_API_ENABLED=true OMNIRA_HUB_ACCESS_API_ENABLED=true OMNIRA_HUB_SERVE_ENABLED=true
  OMNIRA_AI_ENABLED=false
  # the simulated CRM listens on plain http at loopback: the CRM network policy refuses that unless released (test env only; production refuses OMNIRA_CRM_ALLOW_HTTP)
  OMNIRA_CRM_ALLOW_HTTP=true OMNIRA_CRM_PRIVATE_ALLOW="$TA=127.0.0.0/8,$TB=127.0.0.0/8")
COPILOT_ON=()
if [ "$COPILOT" = 1 ]; then
  # CP.05: platform AI = the simulated Gemini (the base URL override is honoured only with OMNIRA_ENV=test); every Copilot flag ON for the first phase
  if [ "$REAL_GEMINI" = 1 ]; then
    : "${E2E_GEMINI_KEY_FILE:?--real-gemini needs E2E_GEMINI_KEY_FILE (a file, mode 600; never paste the key in the chat)}" "${E2E_GEMINI_MODEL:?E2E_GEMINI_MODEL}" "${E2E_GEMINI_PRICE_IN:?E2E_GEMINI_PRICE_IN}" "${E2E_GEMINI_PRICE_OUT:?E2E_GEMINI_PRICE_OUT}"
    [ -f "$E2E_GEMINI_KEY_FILE" ] && [ "$(stat -c %a "$E2E_GEMINI_KEY_FILE")" = 600 ] || { echo "E2E_GEMINI_KEY_FILE must be a regular file with mode 600"; exit 1; }
    case "$E2E_GEMINI_MODEL$E2E_GEMINI_PRICE_IN$E2E_GEMINI_PRICE_OUT$E2E_GEMINI_CAP_TOKENS" in *[\'\"\;\ ]*) echo "bad characters in the Gemini settings"; exit 1 ;; esac
    # the key is exported into the environment of the api/worker (never put on a command line: `ps` shows argv) and is not written anywhere by this script
    OMNIRA_AI_API_KEY="$(tr -d '\r\n' < "$E2E_GEMINI_KEY_FILE")"; export OMNIRA_AI_API_KEY
    COMMON+=(OMNIRA_AI_ENABLED=true OMNIRA_AI_PROVIDER=gemini OMNIRA_AI_MODEL="$E2E_GEMINI_MODEL")
    GEM_MODEL="$E2E_GEMINI_MODEL"; GEM_IN="$E2E_GEMINI_PRICE_IN"; GEM_OUT="$E2E_GEMINI_PRICE_OUT"; GEM_CAP="${E2E_GEMINI_CAP_TOKENS:-200000}"
  else
    COMMON+=(OMNIRA_AI_ENABLED=true OMNIRA_AI_PROVIDER=gemini OMNIRA_AI_API_KEY=fake-e2e-gemini-key OMNIRA_AI_MODEL=gemini-fake OMNIRA_AI_GEMINI_BASE_URL="http://127.0.0.1:$GEMPORT")
    GEM_MODEL=gemini-fake; GEM_IN=0.10; GEM_OUT=0.40; GEM_CAP=5000000
  fi
  COPILOT_ON=(OMNIRA_COPILOT_WORKSPACE_ENABLED=true OMNIRA_COPILOT_DELEGATED_ENABLED=true OMNIRA_COPILOT_MEDIA_ENABLED=true)
  # CP.09: the Hub's inbox projection (hub_inbox_items) is what the delegated claim/reply routes resolve a conversation through; the product's Hub deployment runs the worker's projector
  # (scripts/hub-health-check.sh expects it), so the harness does too. Without it the Hub agent's "Assumir" from the unified list answers 404 (this was mistaken for "assign is not delegable" in CP.08).
  COMMON+=(OMNIRA_HUB_PROJECTOR_ENABLED=true OMNIRA_HUB_PROJECTOR_INTERVAL_SECONDS=3)
  # the guard refuses a model it has no price for ("OMNIRA does not invent prices"): a synthetic price for the simulated model, platform token limit 5M/month
  psql_o -c "INSERT INTO ai_model_prices (provider, model, input_usd_per_mtok, output_usd_per_mtok) VALUES ('gemini', '$GEM_MODEL', $GEM_IN, $GEM_OUT)" -c "INSERT INTO ai_budget_limits (tenant_id, set_by, period, max_tokens, max_cost_usd) VALUES (NULL, 'operator', 'month', $GEM_CAP, ${E2E_GEMINI_CAP_USD:-NULL})" >/dev/null
fi
start_api() {
  # application_name tells the processes apart in pg_stat_activity (CP.09: evidence for an intermittent idle-in-transaction; replicas inherit it)
  env "${COMMON[@]}" "$@" OMNIRA_DATABASE_URL="$APPDB&application_name=omnira-api" OMNIRA_AUTH_MODE=oidc OMNIRA_AUTH_ISSUER="$ISSUER" OMNIRA_AUTH_CLIENT_ID=omnira-web OMNIRA_AUTH_AUDIENCE=omnira-web OMNIRA_AUTH_CLIENT_SECRET="$CLIENT_SECRET" \
    OMNIRA_AUTH_REDIRECT_URL="http://127.0.0.1:$WEBPORT/api/v1/auth/oidc/callback" OMNIRA_HTTP_ADDR="127.0.0.1:$APIPORT" \
    "$WORK/bin/api" >>"$OUT/api.log" 2>&1 &
  API_PID=$!
  PIDS+=($API_PID)
}
start_api "${COPILOT_ON[@]}"
# the worker validates the same config as the api (the mock login must be explicit, so the OIDC settings are passed to it too)
env "${COMMON[@]}" OMNIRA_DATABASE_URL="$APPDB&application_name=omnira-worker" OMNIRA_AUTH_MODE=oidc OMNIRA_AUTH_ISSUER="$ISSUER" OMNIRA_AUTH_CLIENT_ID=omnira-web OMNIRA_AUTH_AUDIENCE=omnira-web OMNIRA_AUTH_CLIENT_SECRET="$CLIENT_SECRET" \
  OMNIRA_AUTH_REDIRECT_URL="http://127.0.0.1:$WEBPORT/api/v1/auth/oidc/callback" "$WORK/bin/worker" >"$OUT/worker.log" 2>&1 &
PIDS+=($!)
for i in $(seq 1 90); do curl -sf --max-time 2 "http://127.0.0.1:$APIPORT/internal/health/live" >/dev/null 2>&1 && break; sleep 0.5; done
curl -sf --max-time 2 "http://127.0.0.1:$APIPORT/internal/health/live" >/dev/null || { echo "API did not start"; tail -30 "$OUT/api.log"; exit 1; }
(cd "$SRC/web" && VITE_API_PROXY="http://127.0.0.1:$APIPORT" exec npx vite preview --outDir "$WORK/dist" --port "$WEBPORT" --host 127.0.0.1 --strictPort >"$OUT/web.log" 2>&1) &
PIDS+=($!)
for i in $(seq 1 60); do curl -sf --max-time 2 "http://127.0.0.1:$WEBPORT/" >/dev/null 2>&1 && break; sleep 0.5; done
curl -sf --max-time 2 "http://127.0.0.1:$WEBPORT/" >/dev/null || { echo "web did not start"; tail -20 "$OUT/web.log"; exit 1; }
sleep 2; kill -0 "${PIDS[2]}" 2>/dev/null || { echo "worker exited"; tail -30 "$OUT/worker.log"; exit 1; }

# everything the specs need (and nothing that is not this run's): written for --keep re-runs
{
  echo "export E2E_BASE_URL=http://127.0.0.1:$WEBPORT E2E_API_URL=http://127.0.0.1:$APIPORT E2E_KC_URL=http://127.0.0.1:$KCPORT E2E_CTL_URL=http://127.0.0.1:$CTLPORT"
  echo "export E2E_CRM_URL=http://$CRMHOST:$CRMPORT E2E_CRM_TOKEN=$CRM_TOKEN E2E_TA=$TA E2E_TB=$TB E2E_HUB=$HUB E2E_PG=$PG E2E_RUN=$RUN E2E_OUT=$OUT E2E_HUBCTL=$WORK/bin/hubctl E2E_APPDB='$APPDB'"
  for p in "${PEOPLE[@]}"; do key=${p%%:*}; echo "export E2E_${key^^}_EMAIL=${MAIL_OF[$key]} E2E_${key^^}_PW='${PW_OF[$key]}' E2E_${key^^}_ID=${UID_OF[$key]}"; done
  echo "export OMNIRA_SESSION_CTX_KEY=$OMNIRA_SESSION_CTX_KEY"
} >"$WORK/env.sh"; chmod 600 "$WORK/env.sh"
# shellcheck disable=SC1091
. "$WORK/env.sh"

echo "== browser journeys (Playwright, Chromium)"
rm -f "$OUT/journeys-state.json" "$OUT/scripts.txt"
set +e
if [ "$COPILOT" = 1 ]; then
  (cd "$SRC/web" && COPILOT_PHASE=on npx playwright test -c playwright.copilot.config.ts --grep-invert '@rollback' "${PWARGS[@]}")
  PW=$?
  if [ "$NOROLL" = 0 ]; then
  echo "== phase 2: the api restarted with EVERY Copilot flag OFF (rollback by flags)"
  kill "$API_PID" 2>/dev/null || true; wait "$API_PID" 2>/dev/null || true
  start_api OMNIRA_COPILOT_WORKSPACE_ENABLED=false OMNIRA_COPILOT_DELEGATED_ENABLED=false OMNIRA_COPILOT_MEDIA_ENABLED=false
  for i in $(seq 1 90); do curl -sf --max-time 2 "http://127.0.0.1:$APIPORT/internal/health/live" >/dev/null 2>&1 && break; sleep 0.5; done
  (cd "$SRC/web" && COPILOT_PHASE=off npx playwright test -c playwright.copilot.config.ts --grep '@rollback' "${PWARGS[@]}")
  PW2=$?
  [ "$PW2" -ne 0 ] && PW=$PW2
  fi
else
  (cd "$SRC/web" && npx playwright test -c playwright.journeys.config.ts "${PWARGS[@]}")
  PW=$?
fi
set -e
[ "$PW" -ne 0 ] && { echo "--- api log (tail)"; tail -25 "$OUT/api.log"; echo "--- worker log (tail)"; grep -v 'published' "$OUT/worker.log" | tail -15; }

# J21 (integrity after migration) runs on THIS run's database, full of the journeys' data: counts and a content digest of the core tables, then the
# latest $J21_DOWN migrations rolled back with their .down.sql and applied again, then the same digest and the api still answering. Plus the clean-install
# sequence (scripts/test-migration-sequence.sh, its own throwaway database). J22 is the compose clean room (its own throwaway project).
SCRIPT_RC=0
if [ "$SCRIPTS" = 1 ] && [ ${#PWARGS[@]} -eq 0 ]; then
  echo "== J21: data integrity across down/up of the latest ${J21_DOWN:=3} migrations (journeys database) + clean-install sequence"
  digest() { psql_o -c "SELECT string_agg(t || '=' || n || ':' || h, ' ' ORDER BY t) FROM (
      SELECT 'tenants' t, count(*) n, md5(coalesce(string_agg(id::text, ',' ORDER BY id), '')) h FROM tenants
      UNION ALL SELECT 'contacts', count(*), md5(coalesce(string_agg(id::text || phone_e164, ',' ORDER BY id), '')) FROM contacts
      UNION ALL SELECT 'conversations', count(*), md5(coalesce(string_agg(id::text || status || coalesce(wa_group_id::text, ''), ',' ORDER BY id), '')) FROM conversations
      UNION ALL SELECT 'messages', count(*), md5(coalesce(string_agg(id::text || coalesce(body, '') || status, ',' ORDER BY id), '')) FROM messages
      UNION ALL SELECT 'wa_groups', count(*), md5(coalesce(string_agg(id::text || reading_state, ',' ORDER BY id), '')) FROM wa_groups
      UNION ALL SELECT 'service_cases', count(*), md5(coalesce(string_agg(id::text || title, ',' ORDER BY id), '')) FROM service_cases
      UNION ALL SELECT 'tickets', count(*), md5(coalesce(string_agg(id::text, ',' ORDER BY id), '')) FROM tickets
      UNION ALL SELECT 'message_media', count(*), md5(coalesce(string_agg(id::text || status, ',' ORDER BY id), '')) FROM message_media) x"; }
  mig() { docker run --rm --network "container:$PG" -v "$SRC/migrations:/migrations:ro" -v "$SRC/tools:/tools:ro" -e PGHOST=127.0.0.1 -e PGUSER=omnira -e PGPASSWORD=pw -e PGDATABASE=journeys \
            -e OMNIRA_SESSION_CTX_KEY="$OMNIRA_SESSION_CTX_KEY" -e SESSION_CTX_MODE=enforce postgres:16-alpine sh /tools/migrate-sql.sh "$@"; }
  J21OK=1; BEFORE=$(digest); echo "$BEFORE" >"$OUT/j21-before.txt"
  for i in $(seq 1 "$J21_DOWN"); do V=$(psql_o -c "SELECT version FROM schema_migrations ORDER BY version DESC LIMIT 1"); mig down "$V" >>"$OUT/j21-data.log" 2>&1 || { echo "down $V failed" >>"$OUT/j21-data.log"; J21OK=0; }; done
  mig up >>"$OUT/j21-data.log" 2>&1 || J21OK=0
  mig verify >>"$OUT/j21-data.log" 2>&1 || J21OK=0
  AFTER=$(digest); echo "$AFTER" >"$OUT/j21-after.txt"
  [ "$BEFORE" = "$AFTER" ] || { echo "data digest changed across down/up" >>"$OUT/j21-data.log"; J21OK=0; }
  curl -sf --max-time 5 "http://127.0.0.1:$APIPORT/internal/health/ready" >/dev/null 2>&1 || curl -sf --max-time 5 "http://127.0.0.1:$APIPORT/internal/health/live" >/dev/null || J21OK=0
  (cd "$SRC" && bash scripts/test-migration-sequence.sh) >"$OUT/j21-sequence.log" 2>&1 || J21OK=0
  if [ "$J21OK" = 1 ]; then echo "J21 PASS [1] integridade após migration: digest de 8 tabelas igual após down/up das $J21_DOWN últimas + sequência limpa" >>"$OUT/scripts.txt"; else echo "J21 FAIL [5] integridade após migration (ver $OUT/j21-*.log)" >>"$OUT/scripts.txt"; SCRIPT_RC=1; fi
  echo "== J22: compose clean room (docker-compose.yml as the isolated project $RUN-cr, random secrets, browser through the web container)"
  J22KEEP="${E2E_KEEP_LOGS:-/tmp}/$RUN-j22-cleanroom.log"
  trap_keep() { cp "$OUT/j22-cleanroom.log" "$J22KEEP" 2>/dev/null && echo "   J22 log preserved at $J22KEEP"; }
  if (cd "$SRC" && CR_PROJECT="$RUN-cr" bash scripts/cleanroom-compose.sh) >"$OUT/j22-cleanroom.log" 2>&1; then echo "J22 PASS [1] instalação isolada (compose clean room)" >>"$OUT/scripts.txt"; else echo "J22 FAIL [5] instalação isolada (ver $OUT/j22-cleanroom.log: falha antes de \"== playwright\" = instalação; depois = suíte web/e2e, defasada da UI em 2026-12-08)" >>"$OUT/scripts.txt"; SCRIPT_RC=1; fi
  trap_keep
fi

echo "== summary ($COMMIT, load $(cut -d' ' -f1-3 /proc/loadavg))"
node "$SRC/web/e2e-journeys/summary.mjs" "$([ "$COPILOT" = 1 ] && echo "$OUT/results-on.json,$OUT/results-off.json" || echo "$OUT/results.json")" "$OUT/scripts.txt" | tee "$OUT/journeys-summary.txt"
[ "$KEEP" = 1 ] && echo "re-run: (. $WORK/env.sh; cd $SRC/web && npx playwright test -c playwright.journeys.config.ts)"
[ "$PW" -eq 0 ] && [ "$SCRIPT_RC" -eq 0 ]
