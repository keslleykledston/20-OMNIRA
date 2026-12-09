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

# ---- services' database: decided by CONNECTING (dbident) and reading the homologation marker. Here dbident_bin is replaced, inside the
#      test shell only, by a fake to test the decision logic (incl. a replica: pg_is_in_recovery()=true, not reproduced with a real
#      replica here); test-service-db.sh runs the real dbident against real Postgres.
M=11111111-2222-4333-8444-555555555555
cat >"$T/fake-dbident" <<FAKE
#!/usr/bin/env bash
in=\$(cat)
case \$in in
  "")         printf 'host\tdb-homolog\nident\t$M\tfalse\tomnira_h\n' ;;
  *same*)     printf 'host\tdb-homolog\nident\t$M\tfalse\tomnira_h\n' ;;
  *nomarker*) printf 'host\tdb-homolog\n'; echo 'dbident: cannot read the homologation marker (omnira_homolog.marker): ERROR: relation "omnira_homolog.marker" does not exist' >&2; exit 1 ;;
  *othermark*)printf 'host\tdb-homolog\nident\t99999999-2222-4333-8444-555555555555\tfalse\tomnira_h\n' ;;
  *tworows*)  printf 'host\tdb-homolog\nident\t$M,99999999-2222-4333-8444-555555555555\tfalse\tomnira_h\n' ;;
  *replica*)  printf 'host\tdb-replica\nident\t$M\ttrue\tomnira_h\n' ;;
  *prod*)     printf 'host\tomnira.k3gsolutions.com.br\nident\t$M\tfalse\tomnira_h\n' ;;
  *down*)     printf 'host\tdb-homolog\n'; echo "dbident: cannot connect: failed to connect to user=u database=omnira_h" >&2; exit 1 ;;
esac
FAKE
chmod 700 "$T/fake-dbident"
export HOMOLOG_SERVICE_ENV=file HOMOLOG_DB_MARKER=$M HOMOLOG_DB_NAME=omnira_h
fk="dbident_bin() { printf %s '$T/fake-dbident'; };"
out=$(run "$fk service_db_check api 'postgres://u:S3cretPw@same/x'"); check "service db with the homologation marker passes" 0 $? "$out" "carries the homologation marker"
grep -q S3cretPw <<<"$out"; check "service db password never printed" 1 $? "$out"
out=$(run "$fk service_db_check api 'postgres://u:S3cretPw@h/omnira_h?nomarker'"); check "service db without the marker (e.g. production) fails closed" 1 $? "$out" "fail closed"
out=$(run "$fk service_db_check worker 'postgres://u:p@h/omnira_h?othermark'"); check "service db with another marker is refused" 1 $? "$out" "does not carry the homologation marker"
out=$(run "$fk service_db_check worker 'postgres://u:p@h/omnira_h?tworows'"); check "service db with two marker rows is refused" 1 $? "$out" "does not carry the homologation marker"
out=$(run "$fk service_db_check api 'postgres://u:p@h/omnira_h?replica'"); check "service db in recovery (replica, simulated) is refused" 1 $? "$out" "in recovery"
out=$(run "$fk service_db_check api 'postgres://u:S3cretPw@prod/omnira_h'"); check "service db on a production host is refused" 1 $? "$out" "PRODUCTION"
grep -q S3cretPw <<<"$out"; check "service db password never printed (prod case)" 1 $? "$out"
out=$(run "$fk service_db_check api 'postgres://u:p@down/omnira_h'"); check "service db unreachable fails closed" 1 $? "$out" "fail closed"
out=$(run "$fk service_db_check api ''"); check "service db unset is refused" 1 $? "$out" "unset"
out=$(HOMOLOG_DB_MARKER= run "$fk service_db_check api 'postgres://u:p@same/x'"); check "HOMOLOG_DB_MARKER unset fails closed" 1 $? "$out" "HOMOLOG_DB_MARKER"
out=$(HOMOLOG_DB_MARKER=99999999-2222-4333-8444-555555555555 run "$fk service_db_check api 'postgres://u:p@same/x'"); check "scripts' own connection without the expected marker is refused" 1 $? "$out" "scripts' (PG*)"
out=$(HOMOLOG_DBIDENT_BIN="$T/fake-dbident" run "service_db_check api 'postgres://u:p@same/x'" | grep -c "fake" ); [ "$out" = 0 ]; check "HOMOLOG_DBIDENT_BIN override is ignored" 0 $? "$out"
grep -q 'HOMOLOG_DBIDENT_BIN' "$HERE/lib.sh"; check "lib.sh has no dbident override" 1 $? ""
out=$(HOMOLOG_DB_NAME= run "$fk service_db_check api 'postgres://u:p@same/x'"); check "HOMOLOG_DB_NAME unset fails closed" 1 $? "$out" "HOMOLOG_DB_NAME"
out=$(HOMOLOG_DB_NAME=omnira_other run "$fk service_db_check api 'postgres://u:p@same/x'"); check "database name different from HOMOLOG_DB_NAME is refused" 1 $? "$out" "is not HOMOLOG_DB_NAME"
out=$(HOMOLOG_DB_NAME=omnira_dev run "$fk service_db_check api 'postgres://u:p@same/x'"); check "HOMOLOG_DB_NAME = production default (omnira_dev) is refused" 1 $? "$out" "HOMOLOG_FORBIDDEN_DB_NAMES"
out=$(HOMOLOG_FORBIDDEN_DB_NAMES=omnira_h run "$fk service_db_check api 'postgres://u:p@same/x'"); check "HOMOLOG_DB_NAME in a custom forbidden list is refused" 1 $? "$out" "HOMOLOG_FORBIDDEN_DB_NAMES"
grep -q 'HOMOLOG_DB_NAME' "$HERE/preflight.sh"; check "preflight requires HOMOLOG_DB_NAME" 0 $? ""
grep -Eq 'require_vars[^#]*HOMOLOG_HUB_AGENT_USER_ID|HOMOLOG_HUB_AGENT_USER_ID[^#]*\|\| true' "$HERE/preflight.sh" && ! grep -q 'warn "HOMOLOG_HUB_AGENT_USER_ID' "$HERE/preflight.sh"; check "preflight: HOMOLOG_HUB_AGENT_USER_ID required (FAIL, not WARN)" 0 $? ""
unset HOMOLOG_SERVICE_ENV HOMOLOG_DB_MARKER HOMOLOG_DB_NAME

# ---- docker image: tag sha-<commit> AND the running image id equals what the tag names now
fd='docker() { case "$1 $2 $3" in
  "inspect -f {{.Config.Image}}") printf "%s\n" "${FAKE_CFG:-20-omnira-api:sha-abcdef1}" ;;
  "inspect -f {{.Image}}") printf "%s\n" "${FAKE_RUN:-sha256:aaaa111122223333}" ;;
  "image inspect -f") printf "%s\n" "${FAKE_TAGID:-sha256:aaaa111122223333}" ;;
  esac; };'
out=$(run "$fd image_check api c abcdef1234567890"); check "image: tag and running id match" 0 $? "$out"
out=$(FAKE_TAGID=sha256:bbbb999988887777 run "$fd image_check api c abcdef1234567890"); check "image: running id differs from the tag's id (moved tag/old container) is refused" 1 $? "$out" "not the expected build"
out=$(FAKE_CFG=20-omnira-api:sha-1234567 run "$fd image_check api c abcdef1234567890"); check "image: tag of another commit is refused" 1 $? "$out" "does not match"
out=$(FAKE_CFG=20-omnira-api:latest run "$fd image_check api c abcdef1234567890"); check "image: non sha tag is refused" 1 $? "$out" "no sha-<commit>"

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
