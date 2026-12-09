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
# It also refuses (docs/architecture/DEPLOYMENT-NGINX.md §5.1) when the host compose file is not in COMPOSE_FILE
# (OMNIRA_HOST_COMPOSE_FILE, default deploy/compose/k3g-production.yml), when api or worker has no route to the OMNIRA_AUTH_ISSUER host
# (extra_hosts or a network alias/service of that name), when api/worker do not mount the media source at /var/lib/omnira/media
# (OMNIRA_MEDIA_SOURCE, default /opt/omnira-media), and when COMPOSE_PROFILES has `edge` (publishes 80/443 on every interface)
# without OMNIRA_ALLOW_EDGE_PROFILE=true.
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
# a compose-level variable as docker compose sees it: the environment wins over the env file (--env-file, else .env); last line wins
setting() {
  if [ -n "${!1+x}" ]; then printf '%s' "${!1}"; return; fi
  local f=.env; [ ${#ENVF[@]} -gt 0 ] && f=${ENVF[1]}
  [ -r "$f" ] && { grep -E "^[[:space:]]*$1=" "$f" | tail -1 | cut -d= -f2- | sed -E 's/^["'"'"'](.*)["'"'"']$/\1/'; } || true
}

static() {
  local cfg err
  err=$(mktemp); trap 'rm -f "$err"' RETURN
  if ! cfg=$(dc config --format json 2>"$err"); then
    echo "static preflight: docker compose config failed: $(head -1 "$err" | cut -c1-200)"; return 1
  fi
  printf '%s' "$cfg" | PF_COMPOSE_FILE=$(setting COMPOSE_FILE) PF_SEP=$(setting COMPOSE_PATH_SEPARATOR) \
    PF_HOST_FILE=$(setting OMNIRA_HOST_COMPOSE_FILE) PF_MEDIA=$(setting OMNIRA_MEDIA_SOURCE) \
    PF_PROFILES=$(setting COMPOSE_PROFILES) PF_ALLOW_EDGE=$(setting OMNIRA_ALLOW_EDGE_PROFILE) python3 -c '
import json, os, sys
from urllib.parse import urlparse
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
# host deployment wiring (§5.1): the host compose file, the internal route to Keycloak, the media mount, no edge profile
doc = "veja docs/architecture/DEPLOYMENT-NGINX.md §5.1"
host_file = os.environ.get("PF_HOST_FILE") or "deploy/compose/k3g-production.yml"
files = [f for f in (os.environ.get("PF_COMPOSE_FILE") or "").split(os.environ.get("PF_SEP") or ":") if f]
if os.path.realpath(host_file) not in [os.path.realpath(f) for f in files]:
    problems.append(f"arquivo do host {host_file} não está em COMPOSE_FILE ({doc})")
issuer_host = urlparse(env("api", "OMNIRA_AUTH_ISSUER") or "").hostname or ""
names = set(c)
for svc in c.values():
    for net in (svc.get("networks") or {}).values():
        names.update((net or {}).get("aliases") or [])
for svc in ("api", "worker"):
    hosts = [h.replace("=", ":").split(":")[0] for h in ((c.get(svc) or {}).get("extra_hosts") or [])]
    if not issuer_host or (issuer_host not in hosts and issuer_host not in names):
        problems.append(f"{svc} sem rota interna para o host do OMNIRA_AUTH_ISSUER (extra_hosts do arquivo do host; {doc})")
media = os.environ.get("PF_MEDIA") or "/opt/omnira-media"
for svc in ("api", "worker"):
    src = [v.get("source") for v in ((c.get(svc) or {}).get("volumes") or []) if v.get("target") == "/var/lib/omnira/media"]
    if src != [media]:
        problems.append(f"{svc} não monta a mídia esperada ({media}) em /var/lib/omnira/media ({doc})")
edge = "edge" in [p.strip() for p in (os.environ.get("PF_PROFILES") or "").split(",")] or \
       any("edge" in (s.get("profiles") or []) for s in c.values())
if edge and (os.environ.get("PF_ALLOW_EDGE") or "").strip().lower() != "true":
    problems.append(f"COMPOSE_PROFILES tem edge (publica 80/443 em todas as interfaces); só com OMNIRA_ALLOW_EDGE_PROFILE=true ({doc})")
if problems:
    print(f"static preflight: OMNIRA_ENV={mode} recusado ({len(problems)}): " + "; ".join(problems)); sys.exit(1)
print(f"static preflight: OMNIRA_ENV={mode}: infrastructure passwords, host compose file, Keycloak route, media and profiles OK")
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
