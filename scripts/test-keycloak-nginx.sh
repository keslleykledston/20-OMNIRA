#!/usr/bin/env bash
# The public nginx snippet for Keycloak (deploy/nginx/keycloak-public-locations.conf + keycloak-proxy-params.conf) in front of a
# DISPOSABLE Keycloak 25 (production image and realm file), checked with curl from outside and with a real sign-in through it (including
# the TOTP registration of an administrator). The administration console is reached only on the "tunnel" port (KC_HOSTNAME_ADMIN).
# Leaves nothing behind; never touches the development or production services.
set -euo pipefail
cd "$(dirname "$0")/.."
ID=$$
NET=omnira-kcnginx-$ID KC=omnira-kcnginx-kc-$ID NG=omnira-kcnginx-ng-$ID
NGPORT=$((29000 + RANDOM % 900)) KCPORT=$((29900 + RANDOM % 90))
WORK=$(mktemp -d); chmod 700 "$WORK"
cleanup() { docker rm -fv "$NG" "$KC" >/dev/null 2>&1 || true; docker network rm "$NET" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
trap cleanup EXIT
install -m 600 /dev/null "$WORK/admin.pw"; head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24 > "$WORK/admin.pw"
FAILS=0
expect() { # $1 = label, $2 = expected status, rest = curl args
  local label=$1 want=$2; shift 2
  local got; got=$(curl -s -o /dev/null -w '%{http_code}' "$@")
  if [ "$got" = "$want" ]; then echo "PASS $label ($got)"; else echo "FAIL $label: got $got, want $want"; FAILS=$((FAILS + 1)); fi
}

docker network create "$NET" >/dev/null
echo "== Keycloak (public name http://localhost:$NGPORT through nginx; admin console only on the tunnel port $KCPORT)"
docker run -d --name "$KC" --network "$NET" --network-alias keycloak -p "127.0.0.1:$KCPORT:8080" \
  -e KEYCLOAK_ADMIN=admin -e KEYCLOAK_ADMIN_PASSWORD="$(cat "$WORK/admin.pw")" -e KC_HTTP_ENABLED=true \
  -e KC_HOSTNAME="http://localhost:$NGPORT" -e KC_HOSTNAME_ADMIN="http://localhost:$KCPORT" -e KC_PROXY_HEADERS=xforwarded \
  -v "$PWD/deploy/keycloak/omnira-realm.json:/opt/keycloak/data/import/omnira-realm.json:ro" \
  quay.io/keycloak/keycloak:25.0 start-dev --import-realm >/dev/null
cat > "$WORK/default.conf" <<'EOF'
upstream omnira_keycloak { server keycloak:8080; }
server {
    listen 80;
    server_name _;
    include /etc/nginx/snippets/keycloak-public-locations.conf;
}
EOF
docker run -d --name "$NG" --network "$NET" -p "127.0.0.1:$NGPORT:80" \
  -v "$WORK/default.conf:/etc/nginx/conf.d/default.conf:ro" \
  -v "$PWD/deploy/nginx/keycloak-public-locations.conf:/etc/nginx/snippets/keycloak-public-locations.conf:ro" \
  -v "$PWD/deploy/nginx/keycloak-proxy-params.conf:/etc/nginx/snippets/keycloak-proxy-params.conf:ro" \
  nginx:1.27-alpine >/dev/null
for _ in $(seq 1 150); do curl -sf "http://127.0.0.1:$KCPORT/realms/omnira/.well-known/openid-configuration" >/dev/null && break; sleep 2; done
docker exec "$NG" nginx -t 2>&1 | tail -1

B=http://127.0.0.1:$NGPORT
echo "== open through nginx"
expect "discovery" 200 "$B/realms/omnira/.well-known/openid-configuration"
ISS=$(curl -s "$B/realms/omnira/.well-known/openid-configuration" | python3 -c 'import json,sys; print(json.load(sys.stdin)["issuer"])')
[ "$ISS" = "http://localhost:$NGPORT/realms/omnira" ] && echo "PASS issuer is the public name ($ISS)" || { echo "FAIL issuer $ISS"; FAILS=$((FAILS + 1)); }
expect "jwks" 200 "$B/realms/omnira/protocol/openid-connect/certs"
AUTHQ="client_id=omnira-web&response_type=code&scope=openid&redirect_uri=http%3A%2F%2Flocalhost%3A28080%2Fapi%2Fv1%2Fauth%2Foidc%2Fcallback&state=s&nonce=n"
expect "login page" 200 "$B/realms/omnira/protocol/openid-connect/auth?$AUTHQ"
CSS=$(curl -s "$B/realms/omnira/protocol/openid-connect/auth?$AUTHQ" | grep -o '/resources/[^"]*\.css' | head -1)
expect "theme resource $CSS" 200 "$B$CSS"
expect "token endpoint reachable (bad request without a grant)" 400 -X POST "$B/realms/omnira/protocol/openid-connect/token"
expect "account console" 200 "$B/realms/omnira/account/"
expect "password reset page (login-actions)" 200 "$B/realms/omnira/login-actions/reset-credentials?client_id=omnira-web"

echo "== closed through nginx"
expect "admin console" 404 "$B/admin/"
expect "admin console of master" 404 "$B/admin/master/console/"
expect "admin REST API" 404 "$B/admin/realms/omnira/users"
expect "realm master discovery" 404 "$B/realms/master/.well-known/openid-configuration"
expect "realm master token" 404 -X POST -d "grant_type=password&client_id=admin-cli&username=admin&password=x" "$B/realms/master/protocol/openid-connect/token"
expect "realm master login page" 404 "$B/realms/master/protocol/openid-connect/auth?client_id=security-admin-console"
expect "client registration" 404 -X POST "$B/realms/omnira/clients-registrations/openid-connect"
expect "realm info" 404 "$B/realms/omnira"
expect "health" 404 "$B/health/ready"
expect "metrics" 404 "$B/metrics"
expect "dot segments to admin" 404 --path-as-is "$B/realms/omnira/protocol/openid-connect/../../../../admin/master/console/"
expect "encoded dot segments to admin" 404 --path-as-is "$B/realms/omnira/protocol/openid-connect/%2e%2e/%2e%2e/%2e%2e/%2e%2e/admin/"
# nginx normalizes before matching: these resolve inside an open prefix, so only the raw-URI guard (keycloak-proxy-params.conf) stops them
expect "encoded dots that resolve inside an open prefix" 400 --path-as-is "$B/realms/omnira/protocol/openid-connect/x/%2e%2e/auth"
expect "matrix parameter trick" 400 --path-as-is "$B/realms/omnira/login-actions/..;/..;/..;/realms/master/"
expect "encoded slash inside an open prefix" 400 --path-as-is "$B/realms/omnira/protocol/openid-connect/auth%2Fx"
expect "encoded slash climbing out of it (normalized to /realms/master)" 404 --path-as-is "$B/realms/omnira/protocol/openid-connect/auth%2F..%2F..%2F..%2Fmaster"
expect "root goes to the account console" 302 "$B/"

echo "== administration only on the tunnel port"
expect "admin console via the tunnel" 200 "http://127.0.0.1:$KCPORT/admin/master/console/"
TOK=$(curl -s -d grant_type=password -d client_id=admin-cli -d username=admin --data-urlencode "password=$(cat "$WORK/admin.pw")" \
  "http://127.0.0.1:$KCPORT/realms/master/protocol/openid-connect/token" | python3 -c 'import json,sys; print("yes" if json.load(sys.stdin).get("access_token") else "no")')
[ "$TOK" = yes ] && echo "PASS master admin token via the tunnel" || { echo "FAIL master admin token via the tunnel"; FAILS=$((FAILS + 1)); }

echo "== a real sign-in through nginx (agent, then an administrator registering TOTP)"
CONFIGURE="KEYCLOAK_ADMIN_PW_FILE=$WORK/admin.pw KEYCLOAK_CONTAINER=$KC KEYCLOAK_INTERNAL_URL=http://localhost:8080 KEYCLOAK_BACKUP_DIR=$WORK deploy/keycloak/configure-2fa.sh"
eval "$CONFIGURE enforce" 2>/dev/null | tail -1
python3 - "$NGPORT" "$KCPORT" "$WORK/admin.pw" <<'PY' || FAILS=$((FAILS + 1))
import importlib.util, json, sys, urllib.parse, urllib.request, uuid
spec = importlib.util.spec_from_file_location("kb", "scripts/keycloak-2fa-browser.py"); kb = importlib.util.module_from_spec(spec); spec.loader.exec_module(kb)
ng, kcp, pwf = sys.argv[1], sys.argv[2], sys.argv[3]
tok = json.load(urllib.request.urlopen(f"http://127.0.0.1:{kcp}/realms/master/protocol/openid-connect/token", urllib.parse.urlencode(
    {"grant_type": "password", "client_id": "admin-cli", "username": "admin", "password": open(pwf).read().strip()}).encode()))["access_token"]
def adm(method, path, body=None):
    req = urllib.request.Request(f"http://127.0.0.1:{kcp}/admin/realms/omnira{path}", method=method, data=json.dumps(body).encode() if body is not None else None,
                                 headers={"Authorization": "Bearer " + tok, "Content-Type": "application/json"})
    r = urllib.request.urlopen(req); raw = r.read(); return r, (json.loads(raw) if raw else None)
pw = "Lab1" + uuid.uuid4().hex[:10]
redirect = "http://localhost:28080/api/v1/auth/oidc/callback"
url = f"http://localhost:{ng}/realms/omnira/protocol/openid-connect/auth?" + urllib.parse.urlencode(
    {"client_id": "omnira-web", "response_type": "code", "scope": "openid", "redirect_uri": redirect, "state": "s", "nonce": "n"})
gid = next(g["id"] for g in adm("GET", "/groups?search=omnira-mfa-required&exact=true")[1] if g["name"] == "omnira-mfa-required")
ok = True
for who, admin in (("agent", False), ("administrator", True)):
    email = f"{who}-{uuid.uuid4().hex[:6]}@lab.test"
    r, _ = adm("POST", "/users", {"username": email, "email": email, "emailVerified": True, "enabled": True, "firstName": who, "lastName": "Lab",
                                   "credentials": [{"type": "password", "value": pw, "temporary": False}]})
    if admin:
        adm("PUT", f"/users/{r.headers['Location'].rsplit('/', 1)[1]}/groups/{gid}")
    res = kb.Browser().sign_in(url, email, pw, stop_prefix=redirect)
    want = ["login", "configure-totp"] if admin else ["login"]
    good = res["final"] is not None and "code=" in res["final"] and res["pages"] == want
    ok &= good
    print(("PASS " if good else "FAIL ") + f"{who} signs in through nginx: {res['pages']}")
sys.exit(0 if ok else 1)
PY
echo
[ "$FAILS" = 0 ] && echo "ALL PASS" || { echo "FAILED: $FAILS"; exit 1; }
