#!/usr/bin/env bash
# Tests of the homologation helpers (lib.sh) that the preflight relies on. Plain bash, no network, no database, no WAHA.
#   scripts/waha-homologation/test-scripts.sh
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
# a writable temp dir outside any git tree: TEST_TMPDIR, then TMPDIR, then /tmp, /var/tmp, $HOME (first that works)
T=""
for d in "${TEST_TMPDIR:-}" "${TMPDIR:-}" /tmp /var/tmp "$HOME"; do
  [ -n "$d" ] && [ -d "$d" ] && [ -w "$d" ] || continue
  T=$(mktemp -d "$d/waha-homolog-test.XXXXXX" 2>/dev/null) && break
done
[ -n "$T" ] || { echo "test-scripts: no writable temp dir (set TEST_TMPDIR)"; exit 2; }
trap 'rm -rf "$T"' EXIT
pass=0; fail=0
check() { # name expected-rc actual-rc [output] [must-contain]
  local name=$1 want=$2 got=$3 out=${4:-} needle=${5:-}
  if [ "$want" = "$got" ] && { [ -z "$needle" ] || grep -qF -- "$needle" <<<"$out"; }; then pass=$((pass + 1)); echo "ok   $name"
  else fail=$((fail + 1)); echo "FAIL $name (rc want=$want got=$got; needle='$needle')"; printf '%s\n' "$out" | sed 's/^/     /'; fi
}
# run "snippet": a fresh bash that sources lib.sh and runs the snippet; prints output, returns its rc (FAIL lines -> rc 1)
run() { bash -c ". '$HERE/lib.sh'; set +e; $1; [ \"\$HOMOLOG_FAILS\" -eq 0 ]" 2>&1; }

# ---- every helper the scripts call is defined by lib.sh
fns=$(grep -ohE '\b(require_vars|waha_get|sql|load_env|svc_env|allowlist_check|service_db_check|check_file_safe|host_of|is_production_host|evidence_dir|mask|dbident_bin)\b' "$HERE"/*.sh | sort -u | tr '\n' ' ')
out=$(run "for f in $fns; do declare -F \$f >/dev/null || bad \"lib.sh does not define \$f\"; done"); check "lib.sh defines every helper the scripts call" 0 $? "$out"

G=120363000000000077@g.us; A=+5511988880001; B=+5511988880002

# ---- allowlist: same rules as channels/application.ParseRecipientAllowlist
out=$(run "allowlist_check '$G,$A,$B' '$G' '$A,$B'"); check "allowlist exact set passes" 0 $? "$out"
out=$(run "allowlist_check '$G;5511988880001@c.us 5511988880002@s.whatsapp.net' '$G' '$A,$B'"); check "allowlist other separators/forms pass" 0 $? "$out"
out=$(run "allowlist_check \"\$(printf '%s,%s,%s\n+5511977770000' $G $A $B)\" '$G' '$A,$B'"); check "allowlist with a line break is refused" 1 $? "$out" "line break"
out=$(run "allowlist_check '$G,$A,$B,+5511977770000' '$G' '$A,$B'"); check "allowlist extra number is refused" 1 $? "$out" "not the test group nor an authorized participant"
out=$(run "allowlist_check '$G,$A' '$G' '$A,$B'"); check "allowlist missing participant B is refused" 1 $? "$out" "does not contain participant"
out=$(run "allowlist_check '$A,$B' '$G' '$A,$B'"); check "allowlist missing the group is refused" 1 $? "$out" "does not contain the test group"
out=$(run "allowlist_check '$G,$A,$B,abc' '$G' '$A,$B'"); check "allowlist invalid entry is refused" 1 $? "$out" "invalid entry"
out=$(run "allowlist_check '' '$G' '$A,$B'"); check "allowlist empty is refused" 1 $? "$out" "NOT set"
out=$(run "allowlist_check '$G,$A' '$G' '$A,5511988880001@c.us'"); check "participants repeated after normalization are refused" 1 $? "$out" "2 DISTINCT"

# ---- services' database: decided by CONNECTING (dbident, same parser as the services), never by comparing strings. Here a fake
#      dbident stands in to test the decision logic; test-service-db.sh runs the real one against real Postgres clusters.
cat >"$T/fake-dbident" <<'FAKE'
#!/usr/bin/env bash
in=$(cat)
case $in in
  "")            printf 'host\tdb-homolog\nident\t7000000000000000001\tomnira_h\n' ;;
  *same*)        printf 'host\tdb-homolog\nident\t7000000000000000001\tomnira_h\n' ;;
  *otherdb*)     printf 'host\tdb-homolog\nident\t7000000000000000001\tomnira_other\n' ;;
  *othercluster*)printf 'host\tpostgres\nident\t7999999999999999999\tomnira_h\n' ;;
  *prod*)        printf 'host\tomnira.k3gsolutions.com.br\nident\t7000000000000000001\tomnira_h\n' ;;
  *down*)        printf 'host\tdb-homolog\n'; echo "dbident: cannot connect: failed to connect to user=u database=omnira_h" >&2; exit 1 ;;
esac
FAKE
chmod 700 "$T/fake-dbident"
export HOMOLOG_DBIDENT_BIN="$T/fake-dbident" HOMOLOG_SERVICE_ENV=file
out=$(run "service_db_check api 'postgres://u:S3cretPw@same/x'"); check "service db = same cluster and database passes" 0 $? "$out"
grep -q S3cretPw <<<"$out"; check "service db password never printed" 1 $? "$out"
out=$(run "service_db_check api 'postgres://u:S3cretPw@h/omnira_h?otherdb'"); check "service db with another database (e.g. ?dbname=) is refused" 1 $? "$out" "not the homologation database"
out=$(run "service_db_check worker 'postgres://u:p@postgres/omnira_h?othercluster'"); check "service db on another cluster (alias/host=) is refused" 1 $? "$out" "not the homologation database"
out=$(run "service_db_check api 'postgres://u:S3cretPw@prod/omnira_h'"); check "service db on a production host is refused" 1 $? "$out" "PRODUCTION"
grep -q S3cretPw <<<"$out"; check "service db password never printed (prod case)" 1 $? "$out"
out=$(run "service_db_check api 'postgres://u:p@down/omnira_h'"); check "service db unreachable fails closed" 1 $? "$out" "fail closed"
out=$(run "service_db_check api ''"); check "service db unset is refused" 1 $? "$out" "unset"
unset HOMOLOG_DBIDENT_BIN HOMOLOG_SERVICE_ENV

# ---- env file safety: mode, owner, canonical location outside git (symlinks resolved)
mkdir -p "$T/safe" "$T/repo"; git -C "$T/repo" init -q
printf 'X=1\n' >"$T/safe/h.env"; chmod 600 "$T/safe/h.env"
out=$(run "check_file_safe '$T/safe/h.env' env"); check "env file 600 outside git passes" 0 $? "$out"
chmod 644 "$T/safe/h.env"; out=$(run "check_file_safe '$T/safe/h.env' env"); check "env file 644 is refused" 1 $? "$out" "must be 600"; chmod 600 "$T/safe/h.env"
printf 'X=1\n' >"$T/repo/h.env"; chmod 600 "$T/repo/h.env"; ln -s "$T/repo/h.env" "$T/safe/link.env"
out=$(run "check_file_safe '$T/safe/link.env' env"); check "symlink to a file inside git is refused" 1 $? "$out" "inside a git work tree"
out=$(HOMOLOG_ENV_FILE="$T/safe/link.env" bash -c ". '$HERE/lib.sh'; load_env" 2>&1); check "load_env refuses a symlink into git" 2 $? "$out" "inside a git work tree"

# ---- service env files (file mode): whole value, no multi-line
printf 'OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=%s,%s,%s\nOMNIRA_ENV=test\n' $G $A $B >"$T/safe/w.env"; chmod 600 "$T/safe/w.env"
out=$(run "HOMOLOG_SERVICE_ENV=file HOMOLOG_WORKER_ENV_FILE='$T/safe/w.env'; v=\$(svc_env worker OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST); [ \"\$v\" = '$G,$A,$B' ]"); check "svc_env file reads the value" 0 $? "$out"
printf 'OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST="%s,%s,%s\n+5511977770000"\n' $G $A $B >"$T/safe/w2.env"; chmod 600 "$T/safe/w2.env"
out=$(run "HOMOLOG_SERVICE_ENV=file HOMOLOG_WORKER_ENV_FILE='$T/safe/w2.env'; svc_env worker OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST || bad rc"); check "svc_env file with a multi-line value is refused" 1 $? "$out" "multi-line"
printf 'OMNIRA_ENV="test\n' >"$T/safe/w3.env"; chmod 600 "$T/safe/w3.env"
out=$(run "HOMOLOG_SERVICE_ENV=file HOMOLOG_WORKER_ENV_FILE='$T/safe/w3.env'; svc_env worker OMNIRA_ENV || bad rc"); check "svc_env file with an unbalanced quote is refused" 1 $? "$out" "unbalanced"
out=$(run "HOMOLOG_SERVICE_ENV=file HOMOLOG_WORKER_ENV_FILE='$T/safe/w.env'; v=\$(svc_env worker OMNIRA_ENV 2>/dev/null); [ \"\$v\" = test ]"); check "svc_env value is clean (no FAIL text mixed in)" 0 $? "$out"
chmod 644 "$T/safe/w.env"
out=$(run "HOMOLOG_SERVICE_ENV=file HOMOLOG_WORKER_ENV_FILE='$T/safe/w.env'; svc_env worker OMNIRA_ENV || bad rc"); check "svc_env file with mode 644 is refused" 1 $? "$out" "must be 600"

# ---- docker mode: every checked variable must occur exactly once in the container env (a duplicate could hide the effective value)
fake_docker='docker() { [ "$1" = inspect ] && printf "%s\n" "$FAKE_ENV_JSON"; }'
out=$(FAKE_ENV_JSON='["OMNIRA_ENV=test","OMNIRA_WAHA_ENABLED=true"]' run "$fake_docker; HOMOLOG_SERVICE_ENV=docker HOMOLOG_WORKER_CONTAINER=w; v=\$(svc_env worker OMNIRA_ENV); [ \"\$v\" = test ]"); check "svc_env docker reads a single occurrence" 0 $? "$out"
out=$(FAKE_ENV_JSON='["OMNIRA_ENV=test","OMNIRA_ENV=production"]' run "$fake_docker; HOMOLOG_SERVICE_ENV=docker HOMOLOG_WORKER_CONTAINER=w; svc_env worker OMNIRA_ENV || bad rc"); check "svc_env docker with a duplicated variable is refused" 1 $? "$out" "more than once"
printf 'OMNIRA_ENV=test\nOMNIRA_ENV=production\n' >"$T/safe/w4.env"; chmod 600 "$T/safe/w4.env"
out=$(run "HOMOLOG_SERVICE_ENV=file HOMOLOG_WORKER_ENV_FILE='$T/safe/w4.env'; svc_env worker OMNIRA_ENV || bad rc"); check "svc_env file with a duplicated variable is refused" 1 $? "$out" "more than once"

echo "test-scripts: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
