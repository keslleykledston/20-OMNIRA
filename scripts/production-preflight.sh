#!/usr/bin/env bash
# Preflight of a staging/production installation (docs/architecture/DEPLOYMENT-NGINX.md §4-§6). Fails closed; never prints a value.
#
#   scripts/production-preflight.sh [--env-file F]            --static + the new api/worker images' -check-config (nothing connects)
#   scripts/production-preflight.sh --static [--env-file F]    only the infrastructure passwords the compose file would use
#   scripts/production-preflight.sh --db [--env-file F]        the api connects with OMNIRA_DATABASE_URL and refuses a superuser/BYPASSRLS role
#                                                              (postgres must be up; on an upgrade run it BEFORE `up migrate`, on a new
#                                                              install right after the first migrate, which creates omnira_app)
#
# --static: with OMNIRA_ENV staging/production, POSTGRES_PASSWORD, OMNIRA_APP_DB_PASSWORD, KEYCLOAK_DB_PASSWORD and KEYCLOAK_ADMIN_PASSWORD
# must be set, not the compose development defaults, not an example value and at least 16 characters. Development/test/lab keep the defaults.
# It reads the effective configuration (`docker compose config`: .env, environment and COMPOSE_FILE), inside this process only.
set -euo pipefail
cd "$(dirname "$0")/.."
MODE=all; ENVF=()
while [ $# -gt 0 ]; do
  case "$1" in
    --static) MODE=static ;;
    --db) MODE=db ;;
    --env-file) ENVF=(--env-file "$2"); shift ;;
    *) sed -n 2,12p "$0"; exit 2 ;;
  esac
  shift
done
dc() { docker compose "${ENVF[@]}" "$@"; }

static() {
  local cfg err
  err=$(mktemp); trap 'rm -f "$err"' RETURN
  if ! cfg=$(dc config --format json 2>"$err"); then
    echo "static preflight: docker compose config failed: $(head -1 "$err" | cut -c1-200)"; return 1
  fi
  printf '%s' "$cfg" | python3 -c '
import json, sys
c = json.load(sys.stdin)["services"]
def env(svc, key):
    return ((c.get(svc) or {}).get("environment") or {}).get(key)
mode = env("api", "OMNIRA_ENV") or ""
if mode not in ("staging", "production"):
    print("static preflight: OMNIRA_ENV=" + (mode or "?") + ": development defaults allowed"); sys.exit(0)
defaults = {"", "omnira", "omnira_app", "keycloak", "admin", "postgres", "password"}
checks = [("POSTGRES_PASSWORD", env("postgres", "POSTGRES_PASSWORD")),
          ("OMNIRA_APP_DB_PASSWORD", env("migrate", "APP_DB_PASSWORD")),
          ("KEYCLOAK_DB_PASSWORD", env("keycloak-postgres", "POSTGRES_PASSWORD")),
          ("KEYCLOAK_ADMIN_PASSWORD", env("keycloak", "KEYCLOAK_ADMIN_PASSWORD"))]
problems = []
for name, val in checks:
    v = (val or "").strip()
    if v.lower() in defaults:
        problems.append(f"{name} ausente ou com o padrão de desenvolvimento do compose")
    elif any(m in v.upper() for m in ("CHANGE_ME", "CHANGEME", "REPLACE_WITH")):
        problems.append(f"{name} ainda tem o valor de exemplo")
    elif len(v) < 16:
        problems.append(f"{name} precisa de pelo menos 16 caracteres")
if not (env("keycloak", "KEYCLOAK_ADMIN") or "").strip():
    problems.append("KEYCLOAK_ADMIN vazio")
if problems:
    print(f"static preflight: OMNIRA_ENV={mode} recusado ({len(problems)}): " + "; ".join(problems)); sys.exit(1)
print(f"static preflight: OMNIRA_ENV={mode}: infrastructure passwords OK")
'
}

case "$MODE" in
  static) static ;;
  db) dc run --rm --no-deps --entrypoint /app/omnira-api api -check-db ;;
  all)
    static
    dc run --rm --no-deps --entrypoint /app/omnira-api api -check-config
    dc run --rm --no-deps --entrypoint /app/omnira-worker worker -check-config
    ;;
esac
