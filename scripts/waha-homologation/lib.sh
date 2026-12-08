# shellcheck shell=bash
# Shared helpers of scripts/waha-homologation/*. Sourced, never executed.
#
# Credentials come ONLY from the homologation env file (HOMOLOG_ENV_FILE, default ~/.config/omnira-homolog/homolog.env):
#   * mode 600, owned by the caller, OUTSIDE any git work tree — the scripts refuse to run otherwise;
#   * never passed on a command line (WAHA key goes to curl through stdin config, Postgres password through PG* env vars);
#   * never printed (logs carry only masked values).
# See docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md "Credenciais".

set -euo pipefail

HOMOLOG_ENV_FILE=${HOMOLOG_ENV_FILE:-$HOME/.config/omnira-homolog/homolog.env}
HOMOLOG_FAILS=0

say()  { printf '%s\n' "$*"; }
ok()   { printf 'OK    %s\n' "$*"; }
warn() { printf 'WARN  %s\n' "$*"; }
bad()  { printf 'FAIL  %s\n' "$*"; HOMOLOG_FAILS=$((HOMOLOG_FAILS + 1)); }
die()  { printf 'ABORT %s\n' "$*" >&2; exit 2; }

# mask: kind-preserving, last 4 digits only ("…0077@g.us", "+…0001").
mask() {
  local v=$1 digits suffix=""
  case $v in *@*) suffix="@${v#*@}" ;; esac
  digits=$(printf '%s' "${v%%@*}" | tr -cd '0-9')
  if [ "${#digits}" -gt 4 ]; then digits=${digits: -4}; fi
  case $v in +*) printf '+…%s' "$digits" ;; *) printf '…%s%s' "$digits" "$suffix" ;; esac
}

# load_env: checks the file's safety, then sources it. Refuses group/world-readable files, foreign owners and files inside a git tree.
load_env() {
  local f=$HOMOLOG_ENV_FILE perm owner
  [ -f "$f" ] || die "env file not found: $f (create it from scripts/waha-homologation/homolog.env.example, chmod 600, outside the repo)"
  perm=$(stat -c '%a' "$f"); owner=$(stat -c '%u' "$f")
  [ "$perm" = "600" ] || [ "$perm" = "400" ] || die "env file $f has mode $perm; it must be 600 (chmod 600 '$f')"
  [ "$owner" = "$(id -u)" ] || die "env file $f is not owned by the current user"
  if git -C "$(dirname "$f")" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    die "env file $f is inside a git work tree; keep it outside any repository"
  fi
  set -a
  # shellcheck disable=SC1090
  . "$f"
  set +a
  # Postgres: libpq reads PG* from the environment; a URL with a password would land in argv. Read-only by default for every session.
  export PGOPTIONS="${PGOPTIONS:-} -c default_transaction_read_only=on -c statement_timeout=15000"
  export PGCONNECT_TIMEOUT=${PGCONNECT_TIMEOUT:-5}
}

require_vars() {
  local v missing=0
  for v in "$@"; do
    if [ -z "${!v:-}" ]; then bad "variable $v is not set in the env file"; missing=1; fi
  done
  return $missing
}

# waha_get PATH: GET on WAHA with the key sent through curl's stdin config (never argv). Prints the body; non-zero on HTTP error.
waha_get() {
  local path=$1
  printf 'header = "X-Api-Key: %s"\n' "$HOMOLOG_WAHA_API_KEY" |
    curl -sS --fail --max-time "${HOMOLOG_HTTP_TIMEOUT:-10}" -K - "${HOMOLOG_WAHA_URL%/}$path"
}

# sql FILE [psql -v args...]: read-only query (PGOPTIONS above), unaligned, no psqlrc. Values go in as psql variables (:'name'), never
# interpolated into the SQL text.
sql() {
  local file=$1; shift
  psql -X -q -v ON_ERROR_STOP=1 -A -F $'\t' -P footer=off "$@" -f "$file"
}

# host_of URL -> lowercase host
host_of() { printf '%s' "$1" | sed -E 's#^[a-zA-Z]+://([^/@]*@)?([^/:]+).*$#\2#' | tr 'A-Z' 'a-z'; }

# is_production_host HOST: matches HOMOLOG_PRODUCTION_HOSTS (comma list; the K3G production names are the default).
is_production_host() {
  local h=$1 p
  IFS=',' read -r -a prods <<<"${HOMOLOG_PRODUCTION_HOSTS:-omnira.k3gsolutions.com.br,auth.omnira.k3gsolutions.com.br,omnira-remoto}"
  for p in "${prods[@]}"; do
    p=$(printf '%s' "$p" | tr -d ' ' | tr 'A-Z' 'a-z')
    [ -n "$p" ] || continue
    if [ "$h" = "$p" ] || [[ "$h" == *".$p" ]]; then return 0; fi
  done
  return 1
}

# evidence_dir: where outputs go (outside the repo by default). Created 700.
evidence_dir() {
  local d=${HOMOLOG_EVIDENCE_DIR:-$HOME/.local/state/omnira-homolog/evidence}
  mkdir -p "$d"; chmod 700 "$d"
  printf '%s' "$d"
}
