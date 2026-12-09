#!/usr/bin/env bash
# Rehearses the restore of a REAL (or synthetic) pg_dump -Fc into an ISOLATED throwaway Postgres, without touching the source:
#   * the script receives only a dump FILE; it never connects to the database the dump came from;
#   * the target is a new container `omnira-hml-restore` (no network, no published port, anonymous volume), created and removed by this script
#     (a container of that name that already exists is refused, never reused or removed);
#   * after pg_restore it measures the time (RTO of the rehearsal), compares the migration ledger with the repository, checks that row level
#     security is on for every tenant table and that the application role really sees nothing without a tenant context.
#
#   scripts/homologation/restore-rehearsal.sh [--roles roles.sql] [--keep] <dump file>
#
#   --roles FILE   `pg_dumpall --roles-only` of the source cluster (a per-database dump does not carry roles); without it omnira_app is created empty
#   --keep         leave omnira-hml-restore running for inspection (remove with: docker rm -fv omnira-hml-restore)
# Exit 0 = restore finished and every check passed. A dump that is not exactly the current schema is reported, not hidden.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
NAME=omnira-hml-restore
IMAGE=${HML_RESTORE_IMAGE:-postgres:16-alpine}
ROLES="" KEEP=0 DUMP=""
while [ $# -gt 0 ]; do
  case $1 in --roles) ROLES=$2; shift ;; --keep) KEEP=1 ;; -h|--help) sed -n 2,16p "$0"; exit 0 ;; *) DUMP=$1 ;; esac
  shift
done
[ -n "$DUMP" ] && [ -f "$DUMP" ] && [ -r "$DUMP" ] || { echo "usage: $0 [--roles roles.sql] [--keep] <dump.dump>"; exit 2; }
[ -z "$ROLES" ] || [ -r "$ROLES" ] || { echo "roles file not readable"; exit 2; }
FAILS=0; CREATED=0
ok() { echo "OK    $*"; }; bad() { echo "FAIL  $*"; FAILS=$((FAILS + 1)); }; warn() { echo "WARN  $*"; }
cleanup() {
  if [ "$CREATED" -eq 1 ] && [ "$KEEP" -eq 0 ]; then docker rm -fv "$NAME" >/dev/null 2>&1 && echo "removed $NAME (the only thing this run created)"; fi
  [ "$CREATED" -eq 1 ] && [ "$KEEP" -eq 1 ] && echo "kept $NAME: docker exec -it $NAME psql -U omnira -d omnira_restored ; remove with: docker rm -fv $NAME"
}
trap cleanup EXIT
if docker inspect "$NAME" >/dev/null 2>&1; then echo "ABORT: a container named $NAME already exists (not created by this run); remove it first with: docker rm -fv $NAME"; exit 2; fi
pg() { docker exec -i "$NAME" psql -U omnira -X -q -t -A -v ON_ERROR_STOP=1 "$@"; }

echo "== dump: $(basename "$DUMP") ($(stat -c %s "$DUMP") bytes, sha256 $(sha256sum "$DUMP" | cut -c1-16)...)"
docker run -d --name "$NAME" --label omnira.hml=restore --network none -e POSTGRES_USER=omnira -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=postgres "$IMAGE" >/dev/null || { echo "ABORT: cannot start $IMAGE"; exit 2; }
CREATED=1
for _ in $(seq 1 120); do [ "$(docker logs "$NAME" 2>&1 | grep -c 'database system is ready to accept connections')" -ge 2 ] && break; sleep 1; done
docker exec "$NAME" pg_isready -U omnira >/dev/null || { echo "ABORT: $NAME did not start"; exit 2; }
docker cp "$DUMP" "$NAME:/tmp/rehearsal.dump" || { echo "ABORT: cannot copy the dump"; exit 2; }
if ! docker exec "$NAME" pg_restore -l /tmp/rehearsal.dump >/tmp/.hml-restore-list.$$ 2>/dev/null; then rm -f /tmp/.hml-restore-list.$$; bad "the file is not a pg_dump -Fc archive"; exit 1; fi
rm -f /tmp/.hml-restore-list.$$
ok "archive readable by pg_restore -l (target container $NAME, image $IMAGE, no network, no ports)"

if [ -n "$ROLES" ]; then docker exec -i "$NAME" psql -U omnira -X -q -v ON_ERROR_STOP=0 -d postgres < "$ROLES" >/dev/null 2>&1; echo "roles file applied (errors for roles that already exist are expected)"
else pg -d postgres -c "CREATE ROLE omnira_app NOLOGIN" >/dev/null; echo "no roles file: omnira_app created empty (grants in the dump apply to it)"; fi
pg -d postgres -c "CREATE DATABASE omnira_restored" >/dev/null

echo "== pg_restore"
T0=$(date +%s.%N)
docker exec "$NAME" pg_restore -U omnira -d omnira_restored --no-password /tmp/rehearsal.dump >/tmp/.hml-restore-out.$$ 2>&1; RC=$?
T1=$(date +%s.%N)
SECS=$(awk -v a="$T0" -v b="$T1" 'BEGIN{printf "%.1f", b-a}')
errs=$(grep -c '^pg_restore: error' /tmp/.hml-restore-out.$$ || true)
if [ "$RC" -eq 0 ]; then ok "pg_restore finished in ${SECS}s (0 errors)"
else bad "pg_restore exit $RC with $errs error line(s) in ${SECS}s; first ones:"; grep '^pg_restore: error' /tmp/.hml-restore-out.$$ | head -5 | cut -c1-220 | sed 's/^/        /'; fi
rm -f /tmp/.hml-restore-out.$$

echo "== migration ledger vs the repository"
files=$(ls "$ROOT"/migrations/*.up.sql | wc -l); last=$(ls "$ROOT"/migrations/*.up.sql | sed 's#.*/##; s#\.up\.sql##' | sort | tail -1)
led=$(pg -d omnira_restored -c "select count(*)||'|'||coalesce(max(version),'')||'|'||count(*) filter (where checksum is null) from schema_migrations" 2>&1)
IFS='|' read -r n maxv nocs <<<"$led"
if ! [[ ${n:-} =~ ^[0-9]+$ ]]; then bad "schema_migrations unreadable after the restore: $led"
else
  echo "      dump ledger: $n rows, last $maxv; repository: $files files, last $last"
  [ "$n" -gt 0 ] && ok "the restored database carries its migration ledger" || bad "empty migration ledger"
  if [ "$maxv" = "$last" ] && [ "$n" = "$files" ]; then ok "ledger equals the repository (every migration applied)"
  elif [[ "$maxv" < "$last" ]]; then warn "the dump is OLDER than the repository: $((files - n)) migration(s) still to apply by the production migrator after a restore"
  else bad "the dump is NEWER than this repository (last $maxv > $last): do not restore it with this code"; fi
fi

echo "== row level security"
nors=$(pg -d omnira_restored -c "select count(*) from pg_class c where relkind='r' and relnamespace='public'::regnamespace and not relrowsecurity and exists (select 1 from pg_attribute a where a.attrelid=c.oid and a.attname='tenant_id' and not a.attisdropped)" 2>&1)
tbl=$(pg -d omnira_restored -c "select count(*) from pg_class c where relkind='r' and relnamespace='public'::regnamespace and exists (select 1 from pg_attribute a where a.attrelid=c.oid and a.attname='tenant_id' and not a.attisdropped)" 2>&1)
pol=$(pg -d omnira_restored -c "select count(*) from pg_policies where schemaname='public'" 2>&1)
[ "$nors" = 0 ] && ok "all $tbl tenant_id tables have row level security enabled ($pol policies restored)" || bad "tenant_id tables WITHOUT row level security: $nors"
[ "${pol:-0}" -gt 0 ] 2>/dev/null || bad "no policy restored"
for t in messages conversations contacts; do
  owner_rows=$(pg -d omnira_restored -c "select count(*) from $t" 2>&1)
  app_rows=$(docker exec -i "$NAME" psql -U omnira -d omnira_restored -X -q -t -A -c "SET ROLE omnira_app; select count(*) from $t" 2>&1 | tail -1)
  if ! [[ $owner_rows =~ ^[0-9]+$ ]]; then warn "$t: not readable ($owner_rows)"
  elif [ "$owner_rows" -eq 0 ]; then warn "$t: empty in this dump, the application-role test is inconclusive"
  elif [ "$app_rows" = 0 ]; then ok "$t: owner sees $owner_rows rows, omnira_app without a tenant context sees 0 (RLS enforced after the restore)"
  else bad "$t: omnira_app without a tenant context sees '$app_rows' of $owner_rows rows"; fi
done
echo "== rows (restored)"
for t in tenants users conversations messages channel_credentials audit_events; do printf '      %s=%s' "$t" "$(pg -d omnira_restored -c "select count(*) from $t" 2>&1)"; done; echo
echo "== time: restore ${SECS}s for $(stat -c %s "$DUMP") bytes (rehearsal RTO of the data load, not of a production failover)"
echo
if [ "$FAILS" -eq 0 ]; then echo "RESULT restore rehearsal PASS"; exit 0; fi
echo "RESULT restore rehearsal FAIL ($FAILS)"; exit 1
