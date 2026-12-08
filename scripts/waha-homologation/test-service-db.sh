#!/usr/bin/env bash
# Integration test of the preflight's service-database check (lib.sh service_db_check + dbident) against REAL Postgres:
# two disposable clusters (labelled com.omnira.integration-test, removed at the end), a NON-superuser role, two databases.
# Needs docker and go. No network beyond loopback/docker, no WAHA, no real data.
#   scripts/waha-homologation/test-service-db.sh
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
IMG=${TEST_PG_IMAGE:-postgres:16-alpine}
T=""
for d in "${TEST_TMPDIR:-}" "${TMPDIR:-}" /tmp /var/tmp "$HOME"; do
  [ -n "$d" ] && [ -d "$d" ] && [ -w "$d" ] || continue
  T=$(mktemp -d "$d/waha-homolog-dbtest.XXXXXX" 2>/dev/null) && break
done
[ -n "$T" ] || { echo "no writable temp dir (set TEST_TMPDIR)"; exit 2; }
A=whdb-a-$$; B=whdb-b-$$; SVC=whdb-svc-$$; SVC2=whdb-svc2-$$
cleanup() { docker rm -fv "$SVC" "$SVC2" "$A" "$B" >/dev/null 2>&1; rm -rf "$T"; }
trap cleanup EXIT
pass=0; fail=0
check() { local name=$1 want=$2 got=$3 out=${4:-} needle=${5:-}
  if [ "$want" = "$got" ] && { [ -z "$needle" ] || grep -qF -- "$needle" <<<"$out"; }; then pass=$((pass + 1)); echo "ok   $name"
  else fail=$((fail + 1)); echo "FAIL $name (rc want=$want got=$got; needle='$needle')"; printf '%s\n' "$out" | sed 's/^/     /'; fi; }

(cd "$HERE/../.." && CGO_ENABLED=0 go build -o "$T/dbident" ./scripts/waha-homologation/dbident) || { echo "go build dbident failed"; exit 2; }
for c in "$A" "$B"; do
  docker run -d --label com.omnira.integration-test=1 --name "$c" -p 127.0.0.1::5432 -e POSTGRES_PASSWORD=superpw "$IMG" >/dev/null || exit 2
done
for c in "$A" "$B"; do
  for i in $(seq 1 300); do docker exec "$c" psql -U postgres -h 127.0.0.1 -tAc 'select 1' >/dev/null 2>&1 && break; sleep 1; done
  docker exec "$c" psql -q -U postgres -h 127.0.0.1 -v ON_ERROR_STOP=1 \
    -c "create role app login password 'S3cretPw' nosuperuser" -c "create database omnira_h owner app" -c "create database omnira_other owner app" \
    >/dev/null || { echo "setup of $c failed"; exit 2; }
done
PA=$(docker port "$A" 5432/tcp | head -1 | sed 's/.*://'); PB=$(docker port "$B" 5432/tcp | head -1 | sed 's/.*://')

# the scripts' homologation connection: cluster A / omnira_h, through PG* (as in homolog.env)
export PGHOST=127.0.0.1 PGPORT=$PA PGDATABASE=omnira_h PGUSER=app PGPASSWORD=S3cretPw HOMOLOG_DBIDENT_BIN=$T/dbident HOMOLOG_EVIDENCE_DIR=$T/ev
run() { bash -c ". '$HERE/lib.sh'; set +e; $1; [ \"\$HOMOLOG_FAILS\" -eq 0 ]" 2>&1; }
U="app:S3cretPw"
fm() { HOMOLOG_SERVICE_ENV=file run "service_db_check api '$1'"; }

out=$(fm "postgres://$U@127.0.0.1:$PA/omnira_h?sslmode=disable"); check "same cluster + database passes (non-superuser role)" 0 $? "$out" "is the homologation database"
grep -q S3cretPw <<<"$out"; check "password never printed" 1 $? "$out"
out=$(fm "postgres://$U@localhost:$PA/omnira_h?sslmode=disable"); check "different host string, same cluster passes (no string compare)" 0 $? "$out"
out=$(fm "postgres://$U@127.0.0.1:$PA/omnira_h?sslmode=disable&dbname=omnira_other"); check "?dbname= in the query (pgx applies it) is refused" 1 $? "$out" "not the homologation database"
out=$(fm "postgres://$U@127.0.0.1:$PA/omnira_h?sslmode=disable&port=$PB"); check "?port= in the query pointing to another cluster is refused" 1 $? "$out" "not the homologation database"
out=$(fm "postgres://$U@127.0.0.1:$PA/omnira_h?sslmode=disable&host=127.0.0.2&host=127.0.0.1&port=$PB"); check "repeated host= in the query (last wins) is refused" 1 $? "$out" "not the homologation database"
out=$(fm "postgres://$U@localhost:$PB/omnira_h?sslmode=disable"); check "alias-like name on another cluster, same db name is refused" 1 $? "$out" "not the homologation database"
out=$(fm "host=127.0.0.1 port=$PB dbname=omnira_h user=app password=S3cretPw sslmode=disable"); check "key=value DSN on another cluster is refused" 1 $? "$out" "not the homologation database"
grep -q S3cretPw <<<"$out"; check "password never printed (DSN case)" 1 $? "$out"
out=$(fm "postgres://$U@127.0.0.1:1/omnira_h?sslmode=disable"); check "unreachable service database fails closed" 1 $? "$out" "fail closed"
grep -q S3cretPw <<<"$out"; check "password never printed (connect error)" 1 $? "$out"
out=$(fm "postgres://app:wrong@127.0.0.1:$PA/omnira_h?sslmode=disable"); check "wrong credentials fail closed" 1 $? "$out" "fail closed"

# docker mode: the service container shares cluster A's network namespace; 127.0.0.1:5432 there is cluster A, not the host
docker run -d --label com.omnira.integration-test=1 --name "$SVC" --network "container:$A" \
  -e "OMNIRA_DATABASE_URL=postgres://$U@127.0.0.1:5432/omnira_h?sslmode=disable" --entrypoint sleep "$IMG" 600 >/dev/null
docker run -d --label com.omnira.integration-test=1 --name "$SVC2" --network "container:$A" \
  -e "OMNIRA_DATABASE_URL=postgres://$U@127.0.0.1:5432/omnira_h?sslmode=disable&dbname=omnira_other" --entrypoint sleep "$IMG" 600 >/dev/null
dm() { HOMOLOG_SERVICE_ENV=docker HOMOLOG_API_CONTAINER=$1 run "service_db_check api \"\$(svc_env api OMNIRA_DATABASE_URL)\""; }
out=$(dm "$SVC"); check "docker: service network namespace, same cluster + database passes" 0 $? "$out" "is the homologation database"
grep -q S3cretPw <<<"$out"; check "docker: password never printed" 1 $? "$out"
out=$(dm "$SVC2"); check "docker: ?dbname= override in the service URL is refused" 1 $? "$out" "not the homologation database"

echo "test-service-db: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
