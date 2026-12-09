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
printf 'OMNIRA_ENV=development\nOMNIRA_AUTH_MODE=mock\n' >"$T/dev.env"
expect_ok "development keeps the compose defaults" "$T/dev.env"
[ "$FAILS" -eq 0 ] && echo "PASS" || { echo "FAILED: $FAILS"; exit 1; }
