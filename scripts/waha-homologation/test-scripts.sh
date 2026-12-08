#!/usr/bin/env bash
# Tests of the homologation helpers (lib.sh) that the preflight relies on. Plain bash, no network, no database, no WAHA.
#   scripts/waha-homologation/test-scripts.sh
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
pass=0; fail=0
check() { # name expected-rc actual-rc [output] [must-contain]
  local name=$1 want=$2 got=$3 out=${4:-} needle=${5:-}
  if [ "$want" = "$got" ] && { [ -z "$needle" ] || grep -qF -- "$needle" <<<"$out"; }; then pass=$((pass + 1)); echo "ok   $name"
  else fail=$((fail + 1)); echo "FAIL $name (rc want=$want got=$got; needle='$needle')"; printf '%s\n' "$out" | sed 's/^/     /'; fi
}
# run "snippet": a fresh bash that sources lib.sh and runs the snippet; prints output, returns its rc (FAIL lines -> rc 1)
run() { bash -c ". '$HERE/lib.sh'; set +e; $1; [ \"\$HOMOLOG_FAILS\" -eq 0 ]" 2>&1; }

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

# ---- services' database: must be the homologation database, never production; the URL (password) is never printed
export PGHOST=db-homolog PGPORT=5432 PGDATABASE=omnira_h
out=$(run "service_db_check api 'postgres://omnira_app:S3cretPw@db-homolog:5432/omnira_h?sslmode=disable'"); check "service db = homologation db passes" 0 $? "$out"
grep -q S3cretPw <<<"$out"; check "service db password never printed" 1 $? "$out"
out=$(run "service_db_check api 'postgres://u:S3cretPw@omnira.k3gsolutions.com.br:5432/omnira_h'"); check "service db on a production host is refused" 1 $? "$out" "PRODUCTION"
grep -q S3cretPw <<<"$out"; check "service db password never printed (prod case)" 1 $? "$out"
out=$(run "service_db_check worker 'postgres://u:p@other-db:5432/omnira_h'"); check "service db on another host is refused" 1 $? "$out" "not the homologation database"
out=$(run "service_db_check worker 'postgres://u:p@db-homolog:5432/omnira_prod'"); check "service db with another database name is refused" 1 $? "$out" "not the homologation database"
out=$(run "HOMOLOG_SERVICE_DB_HOSTS=postgres service_db_check api 'postgres://u:p@postgres:5432/omnira_h'"); check "service db alias host (compose name) passes" 0 $? "$out"
out=$(run "service_db_check api ''"); check "service db unset is refused" 1 $? "$out" "unset"
out=$(run "service_db_check api 'host=db-homolog port=5432 dbname=omnira_h user=u password=S3cretPw'"); check "service db key=value DSN passes" 0 $? "$out"
unset PGHOST PGPORT PGDATABASE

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

echo "test-scripts: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
