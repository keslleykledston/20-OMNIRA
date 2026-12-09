# shellcheck shell=bash
# Shared helpers of scripts/homologation/*. Sourced, never executed.
#
# The isolated homologation environment (docs/ops/HOMOLOGATION-ENV.md): compose project `omnira-hml`, ONE secrets file
# (stack.env, 600, outside any git tree) read by docker compose through --env-file, so no secret is ever on a command line, in an
# environment dump or in a log. Reuses scripts/waha-homologation/lib.sh (file-safety check, masking, allowlist rules).
set -euo pipefail

HML_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
HML_PROJECT=omnira-hml
# Where the secrets live: HML_CONFIG_DIR, else /etc/omnira-hml (when writable), else ~/.config/omnira-hml. It must be OUTSIDE every git work tree
# (the shared file-safety rule refuses otherwise); if $HOME is itself a repository, set HML_CONFIG_DIR to another place.
if [ -z "${HML_CONFIG_DIR:-}" ]; then
  if [ -d /etc/omnira-hml ] && [ -w /etc/omnira-hml ]; then HML_CONFIG_DIR=/etc/omnira-hml
  elif ! git -C "$HOME" rev-parse --is-inside-work-tree >/dev/null 2>&1; then HML_CONFIG_DIR=$HOME/.config/omnira-hml
  else printf 'ABORT %s is inside a git work tree: set HML_CONFIG_DIR to a directory outside any repository (mode 700), e.g. /etc/omnira-hml\n' "$HOME" >&2; exit 2; fi
fi
HML_ENV_FILE=${HML_ENV_FILE:-$HML_CONFIG_DIR/stack.env}
HML_CRM_HOMOLOG_HOST=api-homol.k3gsolutions.com.br
HML_CRM_PRODUCTION_HOST=api.k3gsolutions.com.br
# a syntactically valid E.164 number in the country code ITU keeps reserved (999): the worker accepts it and can never reach anybody
HML_ALLOWLIST_CLOSED=+99999999999
HOMOLOG_PRODUCTION_HOSTS=${HOMOLOG_PRODUCTION_HOSTS:-omnira.k3gsolutions.com.br,auth.omnira.k3gsolutions.com.br,omnira.devops.k3gsolutions.com.br,auth.devops.k3gsolutions.com.br,omnira-remoto,$HML_CRM_PRODUCTION_HOST}
export HOMOLOG_PRODUCTION_HOSTS
# shellcheck source=../waha-homologation/lib.sh
. "$HML_ROOT/scripts/waha-homologation/lib.sh"

hml_rand() { openssl rand -base64 96 | tr -dc 'A-Za-z0-9' | cut -c1-"$1"; }

# hml_get KEY: the last KEY=VALUE of stack.env ('' when absent); surrounding quotes removed. Never echoes anything else.
hml_get() {
  [ -r "$HML_ENV_FILE" ] || return 0
  { grep -E "^$1=" "$HML_ENV_FILE" || true; } | tail -1 | cut -d= -f2- | sed -E 's/^"(.*)"$/\1/'
}

# hml_set KEY VALUE: replaces (or appends) KEY in stack.env keeping mode 600. The value never goes on a command line of another program.
hml_set() {
  local key=$1 val=$2 tmp
  case $val in *$'\n'*|*$'\r'*) die "hml_set $key: value with a line break refused" ;; esac
  tmp=$(mktemp "$HML_CONFIG_DIR/.stack.XXXXXX"); chmod 600 "$tmp"
  KEY=$key VAL=$val awk 'BEGIN{k=ENVIRON["KEY"]; v=ENVIRON["VAL"]; done=0}
    index($0, k"=")==1 {if(!done){print k"="v; done=1}; next} {print}
    END{if(!done) print k"="v}' "$HML_ENV_FILE" > "$tmp"
  mv "$tmp" "$HML_ENV_FILE"
}

hml_have_env() { [ -f "$HML_ENV_FILE" ]; }

# hml_dc ARGS...: docker compose of the homologation project. From the repository root (relative bind mounts and COMPOSE_FILE).
# Without stack.env (teardown after the file was lost) a minimal interpolation environment is used: down/ps only need the names.
hml_dc() {
  cd "$HML_ROOT"
  local files=(-f docker-compose.yml -f deploy/compose/k3g-homologation.yml)
  if hml_have_env; then
    docker compose -p "$HML_PROJECT" --env-file "$HML_ENV_FILE" "${files[@]}" --profile whatsapp-unofficial "$@"
  else
    OMNIRA_ENV=staging OMNIRA_AUTH_MODE=oidc HML_CONFIG_DIR=${HML_CONFIG_DIR} \
      docker compose -p "$HML_PROJECT" "${files[@]}" --profile whatsapp-unofficial "$@"
  fi
}

hml_cid() { hml_dc ps -q "$1" 2>/dev/null | head -1; }

# hml_wait_healthy SERVICE SECONDS: waits for the container healthcheck to say healthy
hml_wait_healthy() {
  local svc=$1 secs=$2 cid st i
  for ((i = 0; i < secs; i += 3)); do
    cid=$(hml_cid "$svc"); st=""
    [ -n "$cid" ] && st=$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$cid" 2>/dev/null || true)
    [ "$st" = healthy ] && return 0
    sleep 3
  done
  return 1
}

hml_port() { local v; v=$(hml_get "$1"); printf '%s' "${v:-$2}"; }

# hml_sql SQL...: psql as the database OWNER inside the postgres container (unix socket: no password anywhere). Extra args go to psql.
hml_sql() {
  local cid; cid=$(hml_cid postgres)
  [ -n "$cid" ] || { echo "postgres of $HML_PROJECT is not running" >&2; return 1; }
  docker exec -i "$cid" psql -U omnira -d "$(hml_get OMNIRA_DB_NAME)" -X -q -t -A -v ON_ERROR_STOP=1 "$@"
}

# hml_waha_get PATH: GET on the homologation WAHA through the loopback port; the key goes through curl's stdin config, never argv
hml_waha_get() {
  printf 'header = "X-Api-Key: %s"\n' "$(hml_get WAHA_API_KEY)" |
    curl -sS --fail --max-time 10 -K - "http://127.0.0.1:$(hml_port HML_PORT_WAHA 19300)$1"
}

# hml_kcadm ARGS...: kcadm inside the Keycloak container, logged in by hml_kc_login (the admin password is read from its 600 file by stdin)
HML_KC_CFG=/tmp/kc-hml.cfg
hml_kcadm() { docker exec -i "$(hml_cid keycloak)" /opt/keycloak/bin/kcadm.sh "$@" --config "$HML_KC_CFG"; }
hml_kc_login() {
  docker exec -i "$(hml_cid keycloak)" sh -c 'read -r P; KC_CLI_PASSWORD="$P" /opt/keycloak/bin/kcadm.sh config credentials --server http://localhost:8888 --realm master --user "$KEYCLOAK_ADMIN" --config '"$HML_KC_CFG"' >/dev/null' \
    < "$HML_CONFIG_DIR/keycloak-admin.pw"
}
hml_kc_logout() { docker exec "$(hml_cid keycloak)" rm -f "$HML_KC_CFG" >/dev/null 2>&1 || true; }
