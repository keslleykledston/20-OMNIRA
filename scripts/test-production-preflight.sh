#!/usr/bin/env bash
# Tests of scripts/production-preflight.sh --static: the infrastructure passwords the compose file defaults for development
# (Postgres owner "omnira", Keycloak database "keycloak", Keycloak admin "admin") must not pass a staging/production preflight,
# and development keeps its defaults. Needs only the docker CLI (docker compose config), no daemon work, nothing is started.
set -uo pipefail
cd "$(dirname "$0")/.."
REPO=$PWD
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
FAILS=0
strong() { head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24; }
base_env() {   # a production .env whose infrastructure passwords are strong
  cat <<EOF
OMNIRA_ENV=production
OMNIRA_AUTH_MODE=oidc
OMNIRA_AUTH_ISSUER=https://auth.omnira.k3gsolutions.com.br/realms/omnira
COMPOSE_FILE=docker-compose.yml:deploy/compose/k3g-production.yml
POSTGRES_PASSWORD=$(strong)
OMNIRA_APP_DB_PASSWORD=$(strong)
KEYCLOAK_ADMIN=platform-admin
KEYCLOAK_ADMIN_PASSWORD=$(strong)
KEYCLOAK_DB_PASSWORD=$(strong)
EOF
}
run() { (cd "$REPO" && env -i PATH="$PATH" HOME="$HOME" scripts/production-preflight.sh --static --env-file "$1" 2>&1); }
expect_fail() {   # $1 name, $2 env file, $3 text the output must contain
  out=$(run "$2"); rc=$?
  if [ $rc -ne 0 ] && grep -q "$3" <<<"$out"; then echo "  ok   $1"; else echo "  FAIL $1 (rc=$rc): $out"; FAILS=$((FAILS+1)); fi
  for secret in $(grep -E '_PASSWORD=' "$2" | cut -d= -f2-); do
    [ ${#secret} -ge 6 ] && grep -qF "$secret" <<<"$out" && { echo "  FAIL $1 printed a password"; FAILS=$((FAILS+1)); }
  done
}
expect_ok() {
  out=$(run "$2"); rc=$?
  if [ $rc -eq 0 ]; then echo "  ok   $1"; else echo "  FAIL $1 (rc=$rc): $out"; FAILS=$((FAILS+1)); fi
}

echo "== production-preflight --static"
base_env >"$T/good.env"; expect_ok "strong production passwords pass" "$T/good.env"
for case in "POSTGRES_PASSWORD=omnira:POSTGRES_PASSWORD" "POSTGRES_PASSWORD=:POSTGRES_PASSWORD" "KEYCLOAK_DB_PASSWORD=keycloak:KEYCLOAK_DB_PASSWORD" \
            "KEYCLOAK_ADMIN_PASSWORD=admin:KEYCLOAK_ADMIN_PASSWORD" "KEYCLOAK_ADMIN_PASSWORD=short1:KEYCLOAK_ADMIN_PASSWORD" \
            "OMNIRA_APP_DB_PASSWORD=omnira_app:OMNIRA_APP_DB_PASSWORD" "KEYCLOAK_DB_PASSWORD=CHANGE_ME_KEYCLOAK_DB_PASSWORD:KEYCLOAK_DB_PASSWORD"; do
  line=${case%:*}; want=${case##*:}; key=${line%%=*}
  { base_env | grep -v "^$key="; echo "$line"; } >"$T/bad.env"
  expect_fail "refuses $key=${line#*=}" "$T/bad.env" "$want"
done
{ base_env | grep -v '^KEYCLOAK_ADMIN_PASSWORD='; } >"$T/unset.env"
expect_fail "refuses KEYCLOAK_ADMIN_PASSWORD unset (compose default admin)" "$T/unset.env" "KEYCLOAK_ADMIN_PASSWORD"
{ base_env | sed 's/^OMNIRA_ENV=production/OMNIRA_ENV=staging/' | grep -v '^POSTGRES_PASSWORD='; } >"$T/staging.env"
expect_fail "staging refuses the default owner password too" "$T/staging.env" "POSTGRES_PASSWORD"
echo "== production-preflight --static: host compose file, Keycloak route, media, edge profile (§5.1)"
{ base_env | grep -v '^COMPOSE_FILE='; } >"$T/nohost.env"
expect_fail "refuses without COMPOSE_FILE (host file missing)" "$T/nohost.env" "deploy/compose/k3g-production.yml"
expect_fail "the refusal points to §5.1" "$T/nohost.env" "§5.1"
{ base_env | grep -v '^COMPOSE_FILE='; echo "COMPOSE_FILE=docker-compose.yml"; } >"$T/baseonly.env"
expect_fail "refuses COMPOSE_FILE with only docker-compose.yml" "$T/baseonly.env" "não está em COMPOSE_FILE"
{ base_env | grep -v '^OMNIRA_AUTH_ISSUER='; echo "OMNIRA_AUTH_ISSUER=https://auth.elsewhere.example/realms/omnira"; } >"$T/noroute.env"
expect_fail "refuses an issuer host api/worker cannot reach (no extra_hosts/alias)" "$T/noroute.env" "rota interna"
cat >"$T/host-nomedia.yml" <<'YML'
services:
  api:    { extra_hosts: ["auth.omnira.k3gsolutions.com.br:172.30.0.107"] }
  worker: { extra_hosts: ["auth.omnira.k3gsolutions.com.br:172.30.0.107"] }
YML
{ base_env | grep -v '^COMPOSE_FILE='; echo "COMPOSE_FILE=docker-compose.yml:$T/host-nomedia.yml"; echo "OMNIRA_HOST_COMPOSE_FILE=$T/host-nomedia.yml"; } >"$T/nomedia.env"
expect_fail "refuses a declared host file without the media bind" "$T/nomedia.env" "mídia"
{ base_env; echo "COMPOSE_PROFILES=edge"; } >"$T/edge.env"
expect_fail "refuses COMPOSE_PROFILES=edge (80/443 on every interface)" "$T/edge.env" "OMNIRA_ALLOW_EDGE_PROFILE"
{ base_env; echo "COMPOSE_PROFILES=edge"; echo "OMNIRA_ALLOW_EDGE_PROFILE=true"; } >"$T/edge-ok.env"
expect_ok "COMPOSE_PROFILES=edge with explicit OMNIRA_ALLOW_EDGE_PROFILE=true passes" "$T/edge-ok.env"
printf 'OMNIRA_ENV=development\nOMNIRA_AUTH_MODE=mock\n' >"$T/dev.env"
expect_ok "development keeps the compose defaults" "$T/dev.env"
[ "$FAILS" -eq 0 ] && echo "PASS" || { echo "FAILED: $FAILS"; exit 1; }
