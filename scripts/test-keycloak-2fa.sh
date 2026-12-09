#!/usr/bin/env bash
# Two-step verification (docs/ops/KEYCLOAK-2FA.md) against a DISPOSABLE Keycloak 25 (production image and realm file), configured by the
# SAME scripts production runs (scripts/keycloak-provisioner-setup.sh, deploy/keycloak/configure-2fa.sh), then scenarios driven by a
# minimal HTTP browser with real TOTP codes (scripts/test-keycloak-2fa.py). With E2E=1 (default) it also builds and starts the real OMNIRA
# API (throwaway Postgres + NATS, production migrator, OMNIRA_AUTH_ADMIN_MFA=enforce) pointed at that Keycloak. Leaves nothing behind.
# Never touches the development or production services. Usage: scripts/test-keycloak-2fa.sh   (E2E=0: Keycloak scenarios only;
# CONFIGURE_SCRIPT=<path>: run the scenarios against another version of configure-2fa.sh, e.g. to see a new check fail first)
set -euo pipefail
cd "$(dirname "$0")/.."
ID=$$
KC=omnira-kc2fa-$ID PG=omnira-test-pg-kc2fa-$ID NATS=omnira-test-nats-kc2fa-$ID
PORT=$((21000 + RANDOM % 4000)) APIPORT=$((25000 + RANDOM % 3000))
WORK=$(mktemp -d)
chmod 700 "$WORK"
API_PID=
cleanup() {
  [ -n "$API_PID" ] && kill "$API_PID" 2>/dev/null || true
  [ -n "${KEEP_LOGS:-}" ] && cp "$WORK/api.log" "$KEEP_LOGS" 2>/dev/null || true
  docker rm -fv "$KC" "$PG" "$NATS" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT
rnd() { head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c "$1"; }
install -m 600 /dev/null "$WORK/admin.pw"; rnd 24 > "$WORK/admin.pw"
install -m 600 /dev/null "$WORK/web.secret"; rnd 32 > "$WORK/web.secret"

echo "== disposable Keycloak (quay.io/keycloak/keycloak:25.0, deploy/keycloak/omnira-realm.json) on 127.0.0.1:$PORT"
docker run -d --name "$KC" --label omnira.test=kc2fa -p "127.0.0.1:$PORT:$PORT" \
  -e KEYCLOAK_ADMIN=admin -e KEYCLOAK_ADMIN_PASSWORD="$(cat "$WORK/admin.pw")" -e KC_HTTP_PORT="$PORT" \
  -e KC_HOSTNAME="http://localhost:$PORT" -e KC_HTTP_ENABLED=true \
  -v "$PWD/deploy/keycloak/omnira-realm.json:/opt/keycloak/data/import/omnira-realm.json:ro" \
  quay.io/keycloak/keycloak:25.0 start-dev --import-realm >/dev/null
for _ in $(seq 1 450); do curl -sf "http://127.0.0.1:$PORT/realms/omnira/.well-known/openid-configuration" >/dev/null && break; sleep 2; done
curl -sf "http://127.0.0.1:$PORT/realms/omnira/.well-known/openid-configuration" >/dev/null || { echo "FAIL: Keycloak did not start in 15 min (host load: $(cut -d" " -f1-3 /proc/loadavg))"; exit 1; }

kc() { docker exec -i "$KC" /opt/keycloak/bin/kcadm.sh "$@" --config /tmp/kc.cfg; }
docker exec -i "$KC" sh -c 'read -r P; KC_CLI_PASSWORD="$P" /opt/keycloak/bin/kcadm.sh config credentials --server "http://localhost:'"$PORT"'" --realm master --user admin --config /tmp/kc.cfg >/dev/null' < "$WORK/admin.pw"
WEB=$(kc get clients -r omnira -q clientId=omnira-web --fields id | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')
kc get "clients/$WEB" -r omnira | python3 -c '
import json, sys
c = json.load(sys.stdin)
c["secret"] = open(sys.argv[1]).read().strip()
c["redirectUris"] = c["redirectUris"] + ["http://localhost:" + sys.argv[2] + "/api/v1/auth/oidc/callback"]
print(json.dumps(c))' "$WORK/web.secret" "$APIPORT" | kc update "clients/$WEB" -r omnira -f -

echo "== realm changes with the production scripts"
install -m 600 /dev/null "$WORK/env"
ENV_FILE="$WORK/env" KEYCLOAK_ADMIN_PW_FILE="$WORK/admin.pw" KEYCLOAK_CONTAINER="$KC" KEYCLOAK_INTERNAL_URL="http://localhost:$PORT" \
  KEYCLOAK_BACKUP_DIR="$WORK" scripts/keycloak-provisioner-setup.sh | tail -1
CONFIGURE="KEYCLOAK_ADMIN_PW_FILE=$WORK/admin.pw KEYCLOAK_CONTAINER=$KC KEYCLOAK_INTERNAL_URL=http://localhost:$PORT KEYCLOAK_BACKUP_DIR=$WORK ${CONFIGURE_SCRIPT:-deploy/keycloak/configure-2fa.sh}"
eval "$CONFIGURE status" 2>/dev/null
eval "$CONFIGURE prepare" 2>/dev/null | sed 's/^/  /'
eval "$CONFIGURE prepare" 2>/dev/null | grep -q '^flow omnira-browser-mfa: structure ok' && echo "prepare run twice: idempotent"
ls "$WORK"/realm-omnira-before-2fa-prepare-*.json >/dev/null && echo "realm backup written before the change"

OMNIRA_ARGS=()
if [ "${E2E:-1}" = 1 ]; then
  echo "== throwaway Postgres + NATS + the real OMNIRA API (enforce) on 127.0.0.1:$APIPORT"
  KEY=$(printf 'f6%.0s' $(seq 1 32))
  docker run -d --name "$PG" --label com.omnira.integration-test=true -e POSTGRES_USER=omnira -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=postgres \
    -p 127.0.0.1::5432 postgres:16-alpine >/dev/null
  docker run -d --name "$NATS" --label com.omnira.integration-test=true -p 127.0.0.1::4222 nats:2.10-alpine -js >/dev/null
  for _ in $(seq 1 120); do [ "$(docker logs "$PG" 2>&1 | grep -c 'database system is ready to accept connections')" -ge 2 ] && break; sleep 0.5; done
  PGPORT=$(docker port "$PG" 5432/tcp | head -1 | cut -d: -f2); NPORT=$(docker port "$NATS" 4222/tcp | head -1 | cut -d: -f2)
  docker exec "$PG" psql -U omnira -d postgres -X -q -c "CREATE DATABASE omnira_kc2fa" >/dev/null
  docker run --rm --network "container:$PG" -v "$PWD/migrations:/migrations:ro" -v "$PWD/tools:/tools:ro" \
    -e PGHOST=127.0.0.1 -e PGUSER=omnira -e PGPASSWORD=pw -e PGDATABASE=omnira_kc2fa -e OMNIRA_SESSION_CTX_KEY="$KEY" -e SESSION_CTX_MODE=enforce \
    postgres:16-alpine sh /tools/migrate-sql.sh up | tail -1
  docker exec "$PG" psql -U omnira -d postgres -X -q -c "GRANT CONNECT ON DATABASE omnira_kc2fa TO omnira_app" >/dev/null
  GOFLAGS=-buildvcs=false go build -o "$WORK/omnira-api" ./apps/api/cmd/omnira-api
  # On a loaded host the API's OIDC discovery (10 s timeout) can lose to a slow Keycloak: warm it first and retry the start (environment,
  # not the code under test; the reason is printed).
  for _ in $(seq 1 30); do curl -sf -m 5 "http://127.0.0.1:$PORT/realms/omnira/.well-known/openid-configuration" >/dev/null && break; sleep 2; done
  start_api() {
  (
    export OMNIRA_ENV=development OMNIRA_HTTP_ADDR="127.0.0.1:$APIPORT" OMNIRA_SESSION_CTX_KEY="$KEY" OMNIRA_CREDENTIALS_KEY="$(head -c 32 /dev/urandom | base64)"
    export OMNIRA_DATABASE_URL="postgres://omnira_app:omnira_app@127.0.0.1:$PGPORT/omnira_kc2fa?sslmode=disable" OMNIRA_NATS_URL="nats://127.0.0.1:$NPORT"
    export OMNIRA_VALKEY_URL= OMNIRA_OTEL_ENDPOINT=
    export OMNIRA_AUTH_MODE=oidc OMNIRA_AUTH_ISSUER="http://localhost:$PORT/realms/omnira" OMNIRA_AUTH_AUDIENCE=omnira-web OMNIRA_AUTH_CLIENT_ID=omnira-web
    OMNIRA_AUTH_CLIENT_SECRET="$(cat "$WORK/web.secret")"; export OMNIRA_AUTH_CLIENT_SECRET
    export OMNIRA_AUTH_REDIRECT_URL="http://localhost:$APIPORT/api/v1/auth/oidc/callback" OMNIRA_AUTH_POST_LOGIN_URL="/login?oidc=complete"
    export OMNIRA_WEB_BASE_URL="http://localhost:3000" OMNIRA_INVITE_PROVISION_LOGIN=true OMNIRA_KEYCLOAK_ADMIN_URL="http://localhost:$PORT"
    OMNIRA_KEYCLOAK_PROVISIONER_SECRET=$(grep '^OMNIRA_KEYCLOAK_PROVISIONER_SECRET=' "$WORK/env" | cut -d= -f2-); export OMNIRA_KEYCLOAK_PROVISIONER_SECRET
    export OMNIRA_AUTH_ADMIN_MFA=enforce
    exec "$WORK/omnira-api"
  ) > "$WORK/api.log" 2>&1 &
  API_PID=$!
  for _ in $(seq 1 120); do curl -sf "http://127.0.0.1:$APIPORT/api/v1/auth/mode" >/dev/null 2>&1 && return 0; kill -0 "$API_PID" 2>/dev/null || return 1; sleep 0.5; done
  return 1
  }
  for attempt in 1 2 3; do
    start_api && break
    echo "API start attempt $attempt failed: $(tail -1 "$WORK/api.log")"
    kill "$API_PID" 2>/dev/null || true
  done
  curl -sf "http://127.0.0.1:$APIPORT/api/v1/auth/mode" >/dev/null || { echo "FAIL: the API did not start"; tail -30 "$WORK/api.log"; exit 1; }
  grep -m1 "admin two-step verification" "$WORK/api.log" || { echo "FAIL: enforce mode not reported"; exit 1; }
  OMNIRA_ARGS=(--omnira "http://localhost:$APIPORT" --psql "docker exec -i $PG psql -U omnira -d omnira_kc2fa -X -q -t -A -v ON_ERROR_STOP=1")
fi

echo "== scenarios"
set +e
python3 scripts/test-keycloak-2fa.py --kc "http://localhost:$PORT" --admin-user admin --admin-pw-file "$WORK/admin.pw" \
  --client-secret-file "$WORK/web.secret" --configure "$CONFIGURE" "${OMNIRA_ARGS[@]}"
RC=$?
set -e
if [ "${E2E:-1}" = 1 ]; then
  echo "== API log lines about two-step verification"
  grep -E "admin mfa|two-step" "$WORK/api.log" | sed 's/^/  /' | tail -12
fi
exit $RC
