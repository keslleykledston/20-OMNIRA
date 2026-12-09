#!/usr/bin/env bash
# Clean-room proof of the PRODUCTION path of docker-compose.yml (docs/architecture/DEPLOYMENT-NGINX.md), in an isolated compose project:
#   0. the refusals: the real image, in production mode, refuses mock sign-in, example credentials and an unset mode (-check-config), without
#      printing a secret; the compose file refuses to run without OMNIRA_ENV/OMNIRA_AUTH_MODE
#   1. clean install of FROM_REF (default: main, what production runs) in production mode: migrations, signed session context in enforce,
#      a real Keycloak behind a TLS proxy (stand-in for the NPM), healthz of api/worker/web
#   2. real sign-in over HTTPS: authorization code + PKCE through Keycloak's login form, Secure session cookie, /api/v1/auth/session
#   3. upgrade to the CURRENT commit (git archive HEAD): preflight -check-config, migrate (the new migrations), recreate api/worker/web, healthy
#   4. recovery: scripts/backup-omnira-db.sh -> simulated loss -> restore (docs/operations/PILOT-RUNBOOK.md §2) -> healthy, data back, sign-in again
# Isolation: project omnira-pv-<pid>, no container_name, no host port except the TLS proxy on a random loopback port, own named volumes,
# own image tags (omnira-pv-*). Everything is removed at the end (`down -v`, images), unless --keep. Never touches the omnira-* containers.
#
#   scripts/cleanroom-production.sh [--keep]        FROM_REF=<git ref> (default main)
#   PV_KEEP_IMAGES=1   keep the omnira-pv-* images at the end; a later run reuses the v1 (FROM_REF) images instead of rebuilding them
#                      and the v2 images when nothing outside scripts/ and docs/ changed. Builds take long on a loaded host.
set -euo pipefail
cd "$(dirname "$0")/.."
REPO=$PWD
KEEP=0; [ "${1:-}" = "--keep" ] && KEEP=1
FROM_REF=${FROM_REF:-main}
P=omnira-pv-$$
WORK=$(mktemp -d "${TMPDIR:-/tmp}/omnira-pv.XXXXXX"); chmod 700 "$WORK"
LOG=$WORK/run.log
step() { echo; echo "== $*"; }
ok()   { echo "   OK  $*"; }
die()  { echo "   FAIL $*" >&2; [ -f "$LOG" ] && tail -15 "$LOG" | sed 's/^/   log: /' >&2; dc logs --tail 30 api worker migrate keycloak edge 2>&1 | tail -60 >&2 || true; exit 1; }

[ -z "$(git status --porcelain)" ] || { echo "commit first: the upgrade target is git archive HEAD" >&2; exit 2; }
TO_SHA=$(git rev-parse --short HEAD); FROM_SHA=$(git rev-parse --short "$FROM_REF")
# last commit that changed what the v2 images run (scripts/ and docs/ are copied into the build context but never executed by them)
TO_IMG=$(git log -1 --format=%h HEAD -- . ':!scripts' ':!docs')

rnd() { head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c "$1"; }
free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
EDGE=$(free_port)

TREE=v1   # compose file of the tree being operated (v1 = FROM_REF, v2 = HEAD)
dc() { docker compose -p "$P" --project-directory "$WORK/$TREE" -f "$WORK/$TREE/docker-compose.yml" -f "$WORK/pv.yml" --env-file "$WORK/prod.env" "$@"; }

cleanup() {
  if [ "$KEEP" = 1 ]; then echo "--keep: project $P left up; https://app.pv.test via 127.0.0.1:$EDGE (work dir $WORK)"; return; fi
  echo; echo "== cleanup: down -v (containers, network, volumes) and the test images"
  TREE=v2; [ -f "$WORK/v2/docker-compose.yml" ] || TREE=v1
  dc down -v --remove-orphans >/dev/null 2>&1 || true
  [ "${PV_KEEP_IMAGES:-}" = 1 ] || docker rmi omnira-pv-api:v1 omnira-pv-worker:v1 omnira-pv-api:v2 omnira-pv-worker:v2 omnira-pv-web:v2 >/dev/null 2>&1 || true
  left=$(docker ps -a --filter "label=com.docker.compose.project=$P" -q | wc -l); vols=$(docker volume ls -q --filter "label=com.docker.compose.project=$P" | wc -l)
  echo "   left behind: $left container(s), $vols volume(s)"
  shred -u "$WORK/prod.env" "$WORK/realm.json" 2>/dev/null || true
  rm -rf "$WORK"
}
trap cleanup EXIT

step "trees: install $FROM_REF ($FROM_SHA), upgrade to HEAD ($TO_SHA)"
mkdir -p "$WORK/v1" "$WORK/v2"
git archive "$FROM_REF" | tar -x -C "$WORK/v1"
git archive HEAD | tar -x -C "$WORK/v2"
echo "   migrations: v1 up to $(ls "$WORK/v1/migrations" | grep -o '^[0-9]*' | sort | tail -1), v2 up to $(ls "$WORK/v2/migrations" | grep -o '^[0-9]*' | sort | tail -1)"

step "build images (api/worker for both versions, web once)"
for v in v1 v2; do
  sha=$([ $v = v1 ] && echo "$FROM_SHA" || echo "$TO_SHA")
  [ $v = v2 ] && sha=$TO_IMG
  if [ "${PV_KEEP_IMAGES:-}" = 1 ] && [ "$(docker image inspect -f '{{index .Config.Labels "omnira.pv.commit"}}' omnira-pv-api:$v omnira-pv-worker:$v 2>/dev/null | sort -u)" = "$sha" ]; then
    echo "   reusing omnira-pv-{api,worker}:$v ($sha)"; continue
  fi
  docker build -q --label omnira.pv.commit="$sha" --build-arg COMMIT="$sha" -f "$WORK/$v/Dockerfile.api" -t omnira-pv-api:$v "$WORK/$v" >/dev/null
  docker build -q --label omnira.pv.commit="$sha" --build-arg COMMIT="$sha" -f "$WORK/$v/Dockerfile.worker" -t omnira-pv-worker:$v "$WORK/$v" >/dev/null
done
docker build -q -t omnira-pv-web:v2 "$WORK/v2/web" >/dev/null
ok "omnira-pv-{api,worker}:{v1,v2}, omnira-pv-web:v2"

step "secrets (generated for this run, never printed), TLS for auth.pv.test and app.pv.test"
mkdir -p "$WORK/tls"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=omnira-pv-ca" -keyout "$WORK/tls/ca.key" -out "$WORK/tls/ca.pem" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=pv.test" -keyout "$WORK/tls/server.key" -out "$WORK/tls/server.csr" 2>/dev/null
printf 'subjectAltName=DNS:auth.pv.test,DNS:app.pv.test\n' >"$WORK/tls/san.ext"
openssl x509 -req -in "$WORK/tls/server.csr" -CA "$WORK/tls/ca.pem" -CAkey "$WORK/tls/ca.key" -CAcreateserial -days 1 -extfile "$WORK/tls/san.ext" -out "$WORK/tls/server.pem" 2>/dev/null
chmod 644 "$WORK/tls/"*.pem "$WORK/tls/server.key"
CLIENT_SECRET=$(rnd 32); USER_PW="Aa1$(rnd 16)"; USER_ID=$(cat /proc/sys/kernel/random/uuid)
python3 - "$WORK/v2/deploy/keycloak/omnira-realm.json" "$WORK/realm.json" "$CLIENT_SECRET" "$USER_ID" "$USER_PW" <<'PY'
import json, sys
src, out, secret, uid, pw = sys.argv[1:]
d = json.load(open(src))
c = next(c for c in d['clients'] if c['clientId'] == 'omnira-web')
c['secret'] = secret
c['redirectUris'] = ['https://app.pv.test/api/v1/auth/oidc/callback']
c['webOrigins'] = ['https://app.pv.test']
d['users'] = [{'id': uid, 'username': 'operador@pv.test', 'email': 'operador@pv.test', 'emailVerified': True, 'enabled': True,
               'firstName': 'Operador', 'lastName': 'PV', 'credentials': [{'type': 'password', 'value': pw, 'temporary': False}]}]
json.dump(d, open(out, 'w'))
PY
chmod 644 "$WORK/realm.json"   # read by the keycloak user inside the container; the work dir itself is 700
cat >"$WORK/prod.env" <<EOF
OMNIRA_ENV=production
OMNIRA_AUTH_MODE=oidc
OMNIRA_DEV_AUTH_ENABLED=false
OMNIRA_DB_NAME=omnira_pv
POSTGRES_PASSWORD=$(rnd 24)
OMNIRA_APP_DB_PASSWORD=$(rnd 24)
OMNIRA_CREDENTIALS_KEY=$(head -c 32 /dev/urandom | base64)
OMNIRA_SESSION_CTX_KEY=$(openssl rand -hex 32)
OMNIRA_SESSION_CTX_REQUIRE_ENFORCE=true
OMNIRA_SESSION_CTX_MODE=enforce
OMNIRA_AUTH_ISSUER=https://auth.pv.test/realms/omnira
OMNIRA_AUTH_AUDIENCE=omnira-web
OMNIRA_AUTH_CLIENT_ID=omnira-web
OMNIRA_AUTH_CLIENT_SECRET=$CLIENT_SECRET
OMNIRA_AUTH_REDIRECT_URL=https://app.pv.test/api/v1/auth/oidc/callback
OMNIRA_AUTH_COOKIE_SECURE=true
OMNIRA_WEB_BASE_URL=https://app.pv.test
OMNIRA_PUBLIC_BASE_URL=http://api:8080
KEYCLOAK_ADMIN=admin
KEYCLOAK_ADMIN_PASSWORD=$(rnd 24)
KEYCLOAK_DB_PASSWORD=$(rnd 24)
KEYCLOAK_HOSTNAME=https://auth.pv.test
EOF
chmod 600 "$WORK/prod.env"
SECRETS_RE="$CLIENT_SECRET|$(grep -E '^(POSTGRES_PASSWORD|OMNIRA_APP_DB_PASSWORD|OMNIRA_SESSION_CTX_KEY)=' "$WORK/prod.env" | cut -d= -f2 | paste -sd'|')"

cat >"$WORK/edge.conf" <<'EOF'
# Stand-in for the external NPM: TLS termination in front of Keycloak and of the web container. Upstreams resolve per request (Docker DNS),
# so the proxy starts before web exists - like the real NPM, which never waits for the stack.
resolver 127.0.0.11 valid=5s ipv6=off;
server { listen 443 ssl; server_name auth.pv.test; ssl_certificate /tls/server.pem; ssl_certificate_key /tls/server.key;
  proxy_buffer_size 128k; proxy_buffers 4 256k; proxy_busy_buffers_size 256k;
  location / { set $kc http://keycloak:8888; proxy_pass $kc; proxy_set_header Host $host; proxy_set_header X-Forwarded-Proto https; proxy_set_header X-Forwarded-For $remote_addr; } }
server { listen 443 ssl; server_name app.pv.test; ssl_certificate /tls/server.pem; ssl_certificate_key /tls/server.key;
  proxy_buffer_size 128k; proxy_buffers 4 256k; proxy_busy_buffers_size 256k;
  location / { set $web http://web:80; proxy_pass $web; proxy_set_header Host $host; proxy_set_header X-Forwarded-Proto https; proxy_set_header X-Forwarded-For $remote_addr; } }
EOF
write_override() {   # $1 = image tag of api/worker
  cat >"$WORK/pv.yml" <<YML
services:
  postgres:          { container_name: !reset null, ports: !override [] }
  nats:              { container_name: !reset null, ports: !override [] }
  valkey:            { container_name: !reset null, ports: !override [] }
  keycloak-postgres: { container_name: !reset null, ports: !override [] }
  migrate:           { container_name: !reset null }
  keycloak:
    container_name: !reset null
    ports: !override []
    volumes: !override ["$WORK/realm.json:/opt/keycloak/data/import/omnira-realm.json:ro"]
  api:
    container_name: !reset null
    image: omnira-pv-api:$1
    ports: !override []
    environment: { SSL_CERT_FILE: /pv-tls/ca.pem }
    volumes: ["$WORK/tls/ca.pem:/pv-tls/ca.pem:ro"]
  worker:
    container_name: !reset null
    image: omnira-pv-worker:$1
    environment: { SSL_CERT_FILE: /pv-tls/ca.pem }
    volumes: ["$WORK/tls/ca.pem:/pv-tls/ca.pem:ro"]
  web:
    container_name: !reset null
    image: omnira-pv-web:v2
    ports: !override []
  edge:
    image: nginx:alpine
    ports: ["127.0.0.1:$EDGE:443"]
    volumes: ["$WORK/edge.conf:/etc/nginx/conf.d/default.conf:ro", "$WORK/tls:/tls:ro"]
    networks: { omnira-network: { aliases: [auth.pv.test, app.pv.test] } }
YML
}

TREE=v1; write_override v1   # cleanup needs an override file even if a step below fails
step "0. refusals (image v2, production mode, nothing connects)"
# what docker-compose.yml derives from the .env (x-omnira-runtime) and a bare `docker run --env-file` does not have
RT=(-e OMNIRA_DATABASE_URL="postgres://omnira_app:$(grep '^OMNIRA_APP_DB_PASSWORD=' "$WORK/prod.env" | cut -d= -f2-)@postgres:5432/omnira_pv?sslmode=disable" -e OMNIRA_NATS_URL=nats://nats:4222)
chk() { docker run --rm --entrypoint /app/omnira-api "$@" omnira-pv-api:v2 -check-config 2>&1; }
out=$(chk --env-file "$WORK/prod.env" "${RT[@]}" -e OMNIRA_AUTH_MODE=mock) && die "mock accepted" || true
echo "$out" | grep -q "OMNIRA_AUTH_MODE=mock é proibido" && ok "mock sign-in refused: $(echo "$out" | grep -o 'recusa iniciar.*' | cut -c1-110)" || die "mock: $out"
out=$(chk --env-file "$REPO/.env.example" -e OMNIRA_ENV=production -e OMNIRA_AUTH_MODE=oidc -e OMNIRA_DEV_AUTH_ENABLED=false) && die ".env.example accepted as production" || true
echo "$out" | grep -q "valor de exemplo" && ok ".env.example values refused in production ($(echo "$out" | grep -o '([0-9]* problema(s))'))" || die "example values: $out"
out=$(chk --env-file "$WORK/prod.env" "${RT[@]}" -e OMNIRA_SESSION_CTX_KEY= -e OMNIRA_AUTH_COOKIE_SECURE=false -e OMNIRA_ORIGIN_CHECK=false) && die "insecure accepted" || true
echo "$out" | grep -q "OMNIRA_AUTH_COOKIE_SECURE" && echo "$out" | grep -q "OMNIRA_ORIGIN_CHECK" && ok "insecure switches refused, all reported at once" || die "insecure: $out"
out=$(chk -e OMNIRA_ENV=development -e OMNIRA_DATABASE_URL=postgres://x@y/z -e OMNIRA_CREDENTIALS_KEY="$(head -c 32 /dev/urandom | base64)") && die "implicit mock accepted" || true
echo "$out" | grep -q "OMNIRA_AUTH_MODE não foi definido" && ok "mock by default (OMNIRA_AUTH_MODE unset) refused even in development" || die "implicit mock: $out"
echo "$out$(chk --env-file "$WORK/prod.env" "${RT[@]}" -e OMNIRA_AUTH_MODE=mock)" | grep -Eq "$SECRETS_RE" && die "an error message printed a secret" || ok "no error message carries a secret value"
out=$(chk --env-file "$WORK/prod.env" "${RT[@]}") || die "valid production config refused: $out"
ok "complete production .env accepted: $(echo "$out" | grep -o 'config OK.*')"
grep -v '^KEYCLOAK_ADMIN_PASSWORD=' "$WORK/prod.env" >"$WORK/noadmin.env"; chmod 600 "$WORK/noadmin.env"
out=$(cd "$WORK/v2" && COMPOSE_PROJECT_NAME=$P COMPOSE_FILE="$WORK/v2/docker-compose.yml" scripts/production-preflight.sh --static --env-file "$WORK/noadmin.env" 2>&1) && die "default Keycloak admin password accepted" || true
echo "$out" | grep -q KEYCLOAK_ADMIN_PASSWORD && ok "static preflight refuses the compose default Keycloak admin password" || die "static: $out"
out=$(cd "$WORK/v2" && env -u OMNIRA_ENV -u OMNIRA_AUTH_MODE docker compose -f docker-compose.yml --env-file /dev/null config 2>&1) && die "compose ran without OMNIRA_ENV" || true
echo "$out" | grep -Eq "required variable OMNIRA_(ENV|AUTH_MODE)" && ok "compose refuses to run without the mode: $(echo "$out" | grep -Eo 'required variable OMNIRA_[A-Z_]+ is missing a value')" || die "compose: $out"

step "0b. api first on NEW media volumes (read-only media + nested outbound, as docker-compose.yml mounts them)"
api_first() {   # $1 image; prints the mount result; 0 = the api container could start
  local v=$P-media-$RANDOM rc
  docker volume create "$v" >/dev/null; docker volume create "$v-out" >/dev/null
  docker run --rm -v "$v:/var/lib/omnira/media:ro" -v "$v-out:/var/lib/omnira/media/outbound" --entrypoint /bin/sh "$1" \
    -c 'test -d /var/lib/omnira/media/outbound && touch /var/lib/omnira/media/outbound/.probe' >/dev/null 2>"$WORK/mount.err"; rc=$?
  docker volume rm "$v" "$v-out" >/dev/null
  return $rc
}
if api_first omnira-pv-api:v1; then echo "   $FROM_SHA: api started first on new volumes (race not hit)"; else echo "   $FROM_SHA: api cannot start first on new volumes ($(grep -o 'read-only file system' "$WORK/mount.err" | head -1)) - the old race"; fi
api_first omnira-pv-api:v2 && ok "$TO_SHA: api starts first on new volumes, outbound writable" || die "api-first mount on new volumes: $(tail -1 "$WORK/mount.err")"

step "1. clean install of $FROM_REF in production mode"
TREE=v1; write_override v1
dc up -d --no-build postgres nats valkey >>"$LOG" 2>&1 || die "postgres/nats/valkey"
dc up --no-build migrate >>"$LOG" 2>&1 || die "migrate v1"
PGC=$(dc ps -q postgres); q() { docker exec "$PGC" psql -U omnira -d omnira_pv -tAX -c "$1"; }
echo "   schema_migrations: $(q 'select count(*) from schema_migrations') rows, last $(q 'select max(version) from schema_migrations')"
PG_CONTAINER=$(docker inspect -f '{{.Name}}' "$PGC" | tr -d /) DB_NAME=omnira_pv "$REPO/scripts/session-ctx.sh" mode enforce >>"$LOG" 2>&1 || die "session-ctx mode enforce"
ok "session context: $(q 'select public.ctx_mode_public()') (key installed by migrate from OMNIRA_SESSION_CTX_KEY)"
# $FROM_REF images predate outbound/ in the image: the worker must create the nested mountpoint before the api mounts the volume read-only
dc up -d --no-build worker >>"$LOG" 2>&1 || die "worker v1"
# like production: the identity provider and its TLS edge are up before the api (it reads the OIDC discovery at boot)
dc up -d --no-build --wait --wait-timeout 600 keycloak edge >>"$LOG" 2>&1 || die "keycloak/edge not up"
dc up -d --no-build --wait --wait-timeout 600 api worker web >>"$LOG" 2>&1 || die "v1 stack did not become healthy"
ok "v1 healthy: $(dc ps --format '{{.Service}}={{.Health}}' api worker web keycloak | paste -sd' ')"
CURL=(curl -sS --max-time 20 --cacert "$WORK/tls/ca.pem" --connect-to auth.pv.test:443:127.0.0.1:"$EDGE" --connect-to app.pv.test:443:127.0.0.1:"$EDGE")
api_healthz() { dc exec -T api wget -qO- http://localhost:8080/healthz; }
echo "   api /healthz: $(api_healthz | head -c 120)"
echo "   issuer: $("${CURL[@]}" https://auth.pv.test/realms/omnira/.well-known/openid-configuration | python3 -c 'import json,sys;print(json.load(sys.stdin)["issuer"])')"

login() {   # real code flow through the TLS proxy; prints the session JSON
  local jar=$WORK/jar.$1; rm -f "$jar"
  local start auth_page action cb headers
  start=$("${CURL[@]}" -c "$jar" -b "$jar" -o /dev/null -w '%{redirect_url}' https://app.pv.test/api/v1/auth/oidc/start)
  case "$start" in https://auth.pv.test/realms/omnira/protocol/openid-connect/auth\?*) ;; *) die "oidc/start did not redirect to Keycloak: $start" ;; esac
  auth_page=$("${CURL[@]}" -c "$jar" -b "$jar" "$start")
  action=$(echo "$auth_page" | grep -o 'action="[^"]*"' | head -1 | sed 's/^action="//; s/"$//; s/&amp;/\&/g')
  [ -n "$action" ] || die "Keycloak login form not found"
  cb=$("${CURL[@]}" -c "$jar" -b "$jar" -o /dev/null -w '%{redirect_url}' --data-urlencode username=operador@pv.test --data-urlencode "password=$USER_PW" "$action")
  case "$cb" in https://app.pv.test/api/v1/auth/oidc/callback\?*) ;; *) die "Keycloak did not send the browser back to the callback (wrong password/redirect?)" ;; esac
  headers=$("${CURL[@]}" -c "$jar" -b "$jar" -D - -o /dev/null "$cb")
  echo "$headers" | grep -i '^set-cookie: omnira_session=' | grep -qi 'secure' || die "session cookie missing or not Secure"
  echo "$headers" | grep -i '^set-cookie: omnira_session=' | grep -qi 'httponly' || die "session cookie not HttpOnly"
  "${CURL[@]}" -b "$jar" -w '  [HTTP %{http_code}]' https://app.pv.test/api/v1/auth/session
}

step "2. real sign-in over HTTPS (v1)"
s=$(login v1); echo "   first sign-in, /api/v1/auth/session -> ${s:0:160}"
ok "Keycloak login form -> callback -> Secure+HttpOnly omnira_session cookie; user provisioned: $(q "select count(*) from users where email='operador@pv.test'")"
# docs/operations/PILOT-RUNBOOK.md "Provisionamento de tenant após o primeiro login": a company and a membership for the new user
q "insert into tenants (id, legal_name, trade_name, status) values ('0a0a0a0a-0000-0000-0000-0000000000a1','Empresa PV Ltda','Empresa PV','active')" >/dev/null
q "insert into memberships (tenant_id, user_id, role_id, status) select '0a0a0a0a-0000-0000-0000-0000000000a1', u.id, r.id, 'active' from users u, roles r where u.email='operador@pv.test' and r.tenant_id is null and r.key='tenant_admin' limit 1" >/dev/null
s=$("${CURL[@]}" -b "$WORK/jar.v1" -w '  [HTTP %{http_code}]' https://app.pv.test/api/v1/auth/session); echo "   after the membership -> ${s:0:200}"
echo "$s" | grep -q 'HTTP 200' && ok "session resolved to the company" || die "session after membership"
code=$("${CURL[@]}" -o /dev/null -w '%{http_code}' https://app.pv.test/api/v1/auth/dev/login -X POST -H 'Content-Type: application/json' -d '{"email":"x@pv.test"}')
[ "$code" != 200 ] && ok "dev login route absent in production (POST /api/v1/auth/dev/login -> $code)" || die "dev login answered 200"
resp=$("${CURL[@]}" -w ' [HTTP %{http_code}]' https://app.pv.test/internal/health/live | tr -d '\n' | tail -c 300)
# web/nginx.conf answers /internal/ itself (404 from nginx, or the SPA index in older images); the API's own answer would be JSON
if echo "$resp" | grep -Eqi '<!doctype html|<center>nginx'; then ok "/internal/* not reachable through the public edge (answered by the web nginx: ${resp##* \[})"; else die "/internal reachable: $resp"; fi

step "3. upgrade to HEAD ($TO_SHA): preflight, migrate, recreate"
TREE=v2; write_override v2
dc config --quiet || die "v2 compose config"
# the deploy's own preflight (scripts/production-preflight.sh of the new tree), pointed at this isolated project
pf() { COMPOSE_PROJECT_NAME=$P COMPOSE_FILE="$WORK/v2/docker-compose.yml:$WORK/pv.yml" OMNIRA_HOST_COMPOSE_FILE="$WORK/pv.yml" OMNIRA_MEDIA_SOURCE=media_data "$WORK/v2/scripts/production-preflight.sh" --env-file "$WORK/prod.env" "$@" 2>&1; }
out=$(pf) || die "preflight: $out"
echo "$out" | grep -E 'static preflight|config OK' | sed 's/^.*\(static preflight\|config OK\)/   \1/'
out=$(pf --db) || die "preflight --db: $out"
echo "$out" | grep -o 'database role OK.*' | sed 's/^/   /'
out=$(COMPOSE_PROJECT_NAME=$P docker compose --project-directory "$WORK/v2" -f "$WORK/v2/docker-compose.yml" -f "$WORK/pv.yml" --env-file "$WORK/prod.env" run --rm --no-deps \
  -e OMNIRA_DATABASE_URL="postgres://omnira:$(grep '^POSTGRES_PASSWORD=' "$WORK/prod.env" | cut -d= -f2-)@postgres:5432/omnira_pv?sslmode=disable" \
  --entrypoint /app/omnira-api api -check-db 2>&1) && die "owner role accepted by -check-db" || true
echo "$out" | grep -q 'superuser=true' && ok "-check-db refuses the owner (superuser) URL" || die "check-db owner: $out"
echo "$out" | grep -qF "$(grep '^POSTGRES_PASSWORD=' "$WORK/prod.env" | cut -d= -f2-)" && die "check-db printed the password" || true
before=$(q 'select max(version) from schema_migrations')
dc up --no-build migrate >>"$LOG" 2>&1 || die "migrate v2"
after=$(q 'select max(version) from schema_migrations')
ok "migrations $before -> $after ($(q "select count(*) from schema_migrations where version > '$before'") new)"
dc up -d --no-build --no-deps --force-recreate --wait --wait-timeout 300 api worker >>"$LOG" 2>&1 || die "v2 api/worker not healthy"
dc up -d --no-build --no-deps --force-recreate --wait --wait-timeout 120 web >>"$LOG" 2>&1 || die "web not healthy"
ok "v2 healthy: $(dc ps --format '{{.Service}}={{.Health}}' api worker web | paste -sd' ')  images: $(dc ps --format '{{.Image}}' api worker | paste -sd' ')"
echo "   api /healthz: $(api_healthz | head -c 120)"
s=$(login v2); echo "   sign-in after upgrade -> ${s:0:120}"; echo "$s" | grep -q 'HTTP 200' || die "sign-in after upgrade"

step "4. recovery: backup -> simulated loss -> restore"
q "insert into tenants (id, legal_name, trade_name, status) values ('0e0e0e0e-0000-0000-0000-00000000c0de','PV Restore Marker Ltda','PV Restore Marker','active')" >/dev/null
users_before=$(q 'select count(*) from users')
PGNAME=$(docker inspect -f '{{.Name}}' "$PGC" | tr -d /)
PG_CONTAINER=$PGNAME DB_NAME=omnira_pv BACKUP_DIR="$WORK/backups" EXTERNAL_MOUNT="$WORK/no-external-disk" BACKUP_CLOUD_CONF="$WORK/no-cloud.conf" \
  "$REPO/scripts/backup-omnira-db.sh" 2>&1 | grep -E 'backup OK|SKIPPED' | sed 's/^/   /'
DUMP=$(ls "$WORK/backups/omnira_pv/"*.dump | tail -1); [ -s "$DUMP" ] || die "no dump"
q "delete from tenants where id='0e0e0e0e-0000-0000-0000-00000000c0de'" >/dev/null
echo "   simulated loss: marker rows now $(q "select count(*) from tenants where id='0e0e0e0e-0000-0000-0000-00000000c0de'")"
t0=$(date +%s)
dc stop api worker >>"$LOG" 2>&1
docker exec -i "$PGNAME" pg_restore -U omnira -d omnira_pv --clean --if-exists <"$DUMP" >>"$LOG" 2>&1 || die "pg_restore"
dc up --no-build migrate >>"$LOG" 2>&1 || die "migrate after restore"
dc up -d --no-build --no-deps --wait --wait-timeout 300 api worker >>"$LOG" 2>&1 || die "api/worker after restore"
ok "restored in $(( $(date +%s) - t0 ))s: marker $(q "select count(*) from tenants where id='0e0e0e0e-0000-0000-0000-00000000c0de'"), users $(q 'select count(*) from users') (before $users_before), schema $(q 'select max(version) from schema_migrations'), session ctx $(q 'select public.ctx_mode_public()')"
s=$(login restored); echo "   sign-in after restore -> ${s:0:120}"; echo "$s" | grep -q 'HTTP 200' || die "sign-in after restore"
echo; echo "PASS: production compose path (refusals, clean install, real sign-in, upgrade $FROM_SHA -> $TO_SHA, backup/restore)"
