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
HOMOLOG_LIB_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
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

# check_file_safe PATH LABEL: the CANONICAL file (symlinks resolved) is mode 600/400, owned by the caller and outside any git work tree.
# Records a FAIL and returns 1 otherwise.
check_file_safe() {
  local f=$1 label=$2 real perm owner
  real=$(realpath -e -- "$f" 2>/dev/null) || { bad "$label $f not found"; return 1; }
  [ -f "$real" ] || { bad "$label $f is not a regular file"; return 1; }
  perm=$(stat -c '%a' "$real"); owner=$(stat -c '%u' "$real")
  if [ "$perm" != "600" ] && [ "$perm" != "400" ]; then bad "$label $f has mode $perm; it must be 600 (chmod 600)"; return 1; fi
  if [ "$owner" != "$(id -u)" ]; then bad "$label $f is not owned by the current user"; return 1; fi
  if git -C "$(dirname "$real")" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    bad "$label $f is inside a git work tree (resolved: $real); keep it outside any repository"; return 1
  fi
  return 0
}

# load_env: checks the file's safety (check_file_safe), then sources it.
load_env() {
  local f=$HOMOLOG_ENV_FILE
  [ -e "$f" ] || die "env file not found: $f (create it from scripts/waha-homologation/homolog.env.example, chmod 600, outside the repo)"
  check_file_safe "$f" "env file" || die "env file $f refused (see FAIL above): it must be 600, yours, and outside any git work tree"
  set -a
  # shellcheck disable=SC1090
  . "$(realpath -e -- "$f")"
  set +a
  # Postgres: libpq reads PG* from the environment; a URL with a password would land in argv. Read-only by default for every session.
  export PGOPTIONS="${PGOPTIONS:-} -c default_transaction_read_only=on -c statement_timeout=15000"
  export PGCONNECT_TIMEOUT=${PGCONNECT_TIMEOUT:-5}
}

# svc_env api|worker KEY: the WHOLE value of KEY in the running service's environment ('' when unset). Never printed by this function's
# callers except for the flags they check. Sources:
#   HOMOLOG_SERVICE_ENV=docker  docker inspect of HOMOLOG_API_CONTAINER / HOMOLOG_WORKER_CONTAINER (JSON: multi-line values come out whole)
#   HOMOLOG_SERVICE_ENV=file    HOMOLOG_API_ENV_FILE / HOMOLOG_WORKER_ENV_FILE: checked like the homologation file (600, own user,
#                               outside git) and refused when any line is not KEY=VALUE (a multi-line value would hide entries)
# fail_msg: a FAIL line on stderr for helpers that run inside $(...) (their counter would be lost); the caller counts the failure from rc.
fail_msg() { printf 'FAIL  %s\n' "$*" >&2; }

svc_env() {
  local svc=$1 key=$2 src
  case ${HOMOLOG_SERVICE_ENV:-} in
    docker)
      src=$([ "$svc" = api ] && echo "${HOMOLOG_API_CONTAINER:-}" || echo "${HOMOLOG_WORKER_CONTAINER:-}")
      [ -n "$src" ] || { fail_msg "$svc: container name not set"; return 1; }
      local v
      v=$(docker inspect -f '{{json .Config.Env}}' "$src" 2>/dev/null | jq -j --arg k "$key" \
        '[.[] | select(startswith($k + "="))] | if length > 1 then "\u0001DUPLICATE" elif length == 0 then "" else .[0][($k | length) + 1:] end') \
        || { fail_msg "$svc: cannot inspect container $src"; return 1; }
      if [ "$v" = $'\001DUPLICATE' ]; then fail_msg "$svc: $key appears more than once in the container env: refused"; return 1; fi
      printf '%s' "$v"
      ;;
    file)
      src=$([ "$svc" = api ] && echo "${HOMOLOG_API_ENV_FILE:-}" || echo "${HOMOLOG_WORKER_ENV_FILE:-}")
      [ -n "$src" ] || { fail_msg "$svc: env file not set"; return 1; }
      check_file_safe "$src" "$svc env file" >&2 || return 1
      if grep -vEq '^[[:space:]]*(#.*)?$|^[A-Za-z_][A-Za-z0-9_]*=' "$src"; then
        fail_msg "$svc env file has a line that is not KEY=VALUE (multi-line value?): refused"; return 1
      fi
      if [ "$(grep -c "^$key=" "$src")" -gt 1 ]; then fail_msg "$svc env file: $key appears more than once: refused"; return 1; fi
      local v
      v=$(awk -v k="$key" -v q="'" 'index($0, k"=") == 1 {v = substr($0, length(k) + 2)
        f = substr(v, 1, 1); l = substr(v, length(v), 1)
        if ((f == "\"" || f == q) && (length(v) < 2 || l != f)) {print "\001UNBALANCED"; exit}
        if (f == "\"" || f == q) v = substr(v, 2, length(v) - 2)
        printf "%s", v; exit}' "$src")
      if [ "$v" = $'\001UNBALANCED' ]; then fail_msg "$svc env file: $key has an unbalanced quote (multi-line value?): refused"; return 1; fi
      printf '%s' "$v"
      ;;
    *) fail_msg "HOMOLOG_SERVICE_ENV must be docker or file"; return 1 ;;
  esac
}

# allowlist_key ENTRY -> normalized key, or non-zero when the entry is invalid. SAME rules as channels/application.recipientKey.
allowlist_key() {
  local s; s=$(printf '%s' "$1" | tr 'A-Z' 'a-z')
  if [[ $s =~ ^[0-9]{5,20}(-[0-9]{1,20})?@g\.us$ ]] || [[ $s =~ ^[0-9]{5,20}@lid$ ]]; then printf '%s' "$s"; return 0; fi
  if [[ $s =~ ^([1-9][0-9]{7,14})@(c\.us|s\.whatsapp\.net)$ ]]; then printf '+%s' "${BASH_REMATCH[1]}"; return 0; fi
  if [[ $s =~ ^\+?([1-9][0-9]{7,14})$ ]]; then printf '+%s' "${BASH_REMATCH[1]}"; return 0; fi
  return 1
}

# allowlist_check VALUE GROUP_JID PARTICIPANTS(comma) [EXTRA_IDS(space)]: the worker's allowlist must be one line, every entry valid
# (same parser rules as the worker), and the set EXACTLY the test group + both participants (+ their optional @lid ids).
allowlist_check() {
  local value=$1 group=$2 parts=$3 extra=${4:-} e k p n=0 gk
  if [ -z "$value" ]; then bad "worker OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST is NOT set: sends could reach anyone"; return 0; fi
  if [[ $value == *$'\n'* || $value == *$'\r'* ]]; then bad "allowlist contains a line break (the worker refuses it; use commas)"; return 0; fi
  declare -A authorized=() present=()
  gk=$(allowlist_key "$group") || { bad "HOMOLOG_GROUP_JID is not a valid group id"; return 0; }
  authorized[$gk]=group
  IFS=', ' read -r -a plist <<<"$parts"
  local pkeys=()
  for p in "${plist[@]}"; do
    [ -n "$p" ] || continue
    k=$(allowlist_key "$p") || { bad "participant $(mask "$p") is not a valid E.164 number"; continue; }
    authorized[$k]=participant; pkeys+=("$k")
  done
  local distinct
  distinct=$(printf '%s\n' "${pkeys[@]}" | sort -u | grep -c .)
  if [ ${#pkeys[@]} -eq 2 ] && [ "$distinct" -eq 2 ]; then ok "2 DISTINCT authorized participants declared"
  else bad "HOMOLOG_PARTICIPANTS must hold exactly 2 DISTINCT valid numbers (got ${#pkeys[@]} entries, $distinct distinct after normalization)"; fi
  for e in $extra; do k=$(allowlist_key "$e") && authorized[$k]=participant_id; done
  IFS=',; '$'\t' read -r -a entries <<<"$value"
  for e in "${entries[@]}"; do
    [ -n "$e" ] || continue
    n=$((n + 1))
    if ! k=$(allowlist_key "$e"); then bad "allowlist has an invalid entry $(mask "$e") (the worker would refuse to start)"; continue; fi
    present[$k]=1
    [ -n "${authorized[$k]:-}" ] || bad "allowlist entry $(mask "$e") is not the test group nor an authorized participant"
  done
  [ -n "${present[$gk]:-}" ] && ok "allowlist contains the test group" || bad "allowlist does not contain the test group"
  for k in "${pkeys[@]}"; do
    [ -n "${present[$k]:-}" ] && ok "allowlist contains participant $(mask "$k")" || bad "allowlist does not contain participant $(mask "$k")"
  done
  ok "allowlist parsed: $n entries"
}

# dbident_bin: the dbident helper, always built (static) from THIS repo's source with go into the evidence dir; no go = no helper.
dbident_bin() {
  local root out; root=$(cd "$HOMOLOG_LIB_DIR/../.." && pwd); out="$(evidence_dir)/bin"
  mkdir -p "$out"; chmod 700 "$out"
  command -v go >/dev/null || return 1
  (cd "$root" && CGO_ENABLED=0 go build -o "$out/dbident" ./scripts/waha-homologation/dbident) >&2 || return 1
  printf '%s' "$out/dbident"
}

# marker_check LABEL IDENT: IDENT is dbident's "marker<TAB>recovery<TAB>db". The marker must be exactly HOMOLOG_DB_MARKER (one row),
# the database must not be in recovery (a replica, e.g. of production, could carry anything else) and its name must be HOMOLOG_DB_NAME
# (a second, independent defence: a logical copy of the marker into production still lands in a production-named database).

# db_name_check: HOMOLOG_DB_NAME is set and is none of HOMOLOG_FORBIDDEN_DB_NAMES (default: the compose production name omnira_dev and
# other non-homologation names). Records FAIL and returns 1 otherwise.
db_name_check() {
  local n f
  if [ -z "${HOMOLOG_DB_NAME:-}" ]; then bad "HOMOLOG_DB_NAME is not set (the homologation database name): fail closed"; return 1; fi
  IFS=', ' read -r -a forb <<<"${HOMOLOG_FORBIDDEN_DB_NAMES:-omnira_dev,omnira,omnira_prod,omnira_production,postgres}"
  for f in "${forb[@]}"; do
    [ -n "$f" ] || continue
    if [ "$HOMOLOG_DB_NAME" = "$f" ]; then bad "HOMOLOG_DB_NAME '$HOMOLOG_DB_NAME' is in HOMOLOG_FORBIDDEN_DB_NAMES (a production name): fail closed"; return 1; fi
  done
  return 0
}

marker_check() {
  local label=$1 marker recovery db; IFS=$'\t' read -r marker recovery db <<<"$2"
  if [ "$marker" != "$HOMOLOG_DB_MARKER" ]; then bad "$label database ($db) does not carry the homologation marker HOMOLOG_DB_MARKER"; return 1; fi
  if [ "$recovery" != "false" ]; then bad "$label database ($db) is in recovery (a replica): refused"; return 1; fi
  if [ "$db" != "$HOMOLOG_DB_NAME" ]; then bad "$label database name '$db' is not HOMOLOG_DB_NAME"; return 1; fi
  ok "$label database ($db) carries the homologation marker, is a primary and is named HOMOLOG_DB_NAME"
}

# service_db_check api|worker URL: decided by CONNECTING with the service's own URL, never by comparing strings. dbident
# (pgxpool.ParseConfig, the services' parser) connects read-only — from inside the service's network namespace in docker mode (ephemeral
# container, URL on stdin), from this machine with a clean environment in file mode — and reads omnira_homolog.marker,
# pg_is_in_recovery() and current_database(). Both the scripts' connection (PG*) and the service's must carry HOMOLOG_DB_MARKER and be
# primaries. Any error = FAIL (fail closed: production has no marker). Known production hosts are refused on top. The URL is never
# printed, logged or passed in argv.
service_db_check() {
  local svc=$1 url=$2 bin mine got rc line h c img hosts="" ident=""
  if [ -z "$url" ]; then bad "$svc OMNIRA_DATABASE_URL unset"; return 0; fi
  if ! [[ ${HOMOLOG_DB_MARKER:-} =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]]; then
    bad "HOMOLOG_DB_MARKER is not set to the marker UUID (lowercase) of the homologation database: fail closed"; return 0
  fi
  db_name_check || return 0
  bin=$(dbident_bin) || { bad "$svc database: cannot build dbident (go required): fail closed"; return 0; }
  mine=$(: | "$bin" 2>/dev/null | sed -n 's/^ident\t//p')
  [ -n "$mine" ] || { bad "cannot read the homologation marker through the scripts' connection (PG*): fail closed"; return 0; }
  marker_check "scripts' (PG*)" "$mine" || return 0
  case ${HOMOLOG_SERVICE_ENV:-} in
    docker)
      c=$([ "$svc" = api ] && echo "${HOMOLOG_API_CONTAINER:-}" || echo "${HOMOLOG_WORKER_CONTAINER:-}")
      img=$(docker inspect -f '{{.Image}}' "$c" 2>/dev/null) || { bad "$svc: cannot inspect container $c: fail closed"; return 0; }
      got=$(printf '%s' "$url" | docker run --rm -i --network "container:$c" --label com.omnira.homolog-preflight=1 --read-only \
        --cap-drop ALL --security-opt no-new-privileges --user "$(id -u):$(id -g)" -v "$bin:/dbident:ro" --entrypoint /dbident "$img" 2>&1); rc=$? ;;
    *)
      got=$(printf '%s' "$url" | env -i PATH="$PATH" "$bin" 2>&1); rc=$? ;;
  esac
  while IFS= read -r line; do
    case $line in
      host$'\t'*) h=${line#host$'\t'}; hosts="$hosts ${h:-<default>}"
                  if is_production_host "$h"; then bad "$svc database host '$h' is a PRODUCTION host"; fi ;;
      ident$'\t'*) ident=${line#ident$'\t'} ;;
      dbident:*) say "      $svc: $line" ;;
    esac
  done <<<"$got"
  if [ $rc -ne 0 ] || [ -z "$ident" ]; then bad "$svc database: cannot read the homologation marker with the service's own URL (host:$hosts): fail closed"; return 0; fi
  marker_check "$svc" "$ident" || return 0
}

# image_check SVC CONTAINER WANT_COMMIT: the container was created from <repo>:sha-<commit> with that commit a prefix of WANT_COMMIT
# (or vice versa, >= 7 chars), AND the image it actually runs (immutable id) is the image that tag names now. A moved tag or a container
# started from an older build fails. Records OK/FAIL.
image_check() {
  local svc=$1 c=$2 want=$3 cfg tag repo short running expected
  cfg=$(docker inspect -f '{{.Config.Image}}' "$c" 2>/dev/null) || { bad "$svc: cannot inspect container $c"; return 0; }
  tag=${cfg##*:}; repo=${cfg%:*}
  if [ "$tag" = "$cfg" ] || [[ $tag == */* ]] || ! [[ $tag =~ ^sha-([0-9a-f]{7,40})$ ]]; then bad "$svc image '$cfg' has no sha-<commit> tag"; return 0; fi
  short=${BASH_REMATCH[1]}
  if [[ $want != "$short"* && $short != "$want"* ]] || [ ${#want} -lt 7 ]; then bad "$svc image tag $tag does not match HOMOLOG_EXPECTED_COMMIT ${want:0:12}"; return 0; fi
  running=$(docker inspect -f '{{.Image}}' "$c" 2>/dev/null); expected=$(docker image inspect -f '{{.Id}}' "$repo:$tag" 2>/dev/null)
  if [ -n "$running" ] && [ "$running" = "$expected" ]; then ok "$svc runs $repo:$tag (image id ${running:7:12})"
  else bad "$svc runs image ${running:7:12} but $repo:$tag is ${expected:7:12}: not the expected build"; fi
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
  psql -X -q -t -v ON_ERROR_STOP=1 -A -F $'\t' "$@" -f "$file"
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
