#!/bin/bash
# ADR-0024: proves that the web container lets a file of up to 16 MiB reach the upload routes and keeps the 1 MB default everywhere else.
# Throwaway docker network and containers; touches nothing of the real stack.
# Usage: scripts/test-web-nginx-upload-limit.sh [path/to/nginx.conf]
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
CONF=${1:-$ROOT/web/nginx.conf}
NET=ngxup-$$; WEB=ngxupweb-$$; API=ngxupapi-$$; fail=0
TMP=$(mktemp -d); chmod 755 "$TMP"; trap 'docker rm -f $WEB $API >/dev/null 2>&1; docker network rm $NET >/dev/null 2>&1; rm -rf "$TMP"' EXIT
cat > "$TMP/api.py" <<'PY'
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", 0))
        while n > 0: n -= len(self.rfile.read(min(n, 65536)))
        self.send_response(200); self.send_header("Content-Length", "0"); self.end_headers()
    def log_message(self, *a): pass
ThreadingHTTPServer(("0.0.0.0", 8080), H).serve_forever()
PY
head -c $((16 * 1024 * 1024)) /dev/zero > "$TMP/f16"; head -c $((18 * 1024 * 1024)) /dev/zero > "$TMP/f18"; chmod 644 "$TMP"/*
docker network create $NET >/dev/null
docker run -d --rm --name $API --network $NET --network-alias api -v "$TMP/api.py":/api.py:ro python:3-alpine python /api.py >/dev/null
docker run -d --rm --name $WEB --network $NET -v "$CONF":/etc/nginx/conf.d/default.conf:ro -v "$TMP":/up:ro \
  -v "$ROOT/web/security-headers.conf":/etc/nginx/snippets/security-headers.conf:ro nginx:alpine >/dev/null
sleep 3
T=11111111-1111-1111-1111-111111111111; C=22222222-2222-2222-2222-222222222222
chk() { got=$(docker exec $WEB curl -s -o /dev/null -w '%{http_code}' -F "file=@/up/$2" "http://127.0.0.1$1"); if [ "$got" = "$3" ]; then echo "  OK   $2 $1 -> $got"; else echo "  FAIL $2 $1 -> $got (wanted $3)"; fail=1; fi; }
chk "/api/v1/tenants/$T/inbox/conversations/$C/attachments" f16 200
chk "/api/v1/hubs/$T/inbox/$C/attachments" f16 200
chk "/api/v1/external/conversations/$C/attachments" f16 200
chk "/api/v1/tenants/$T/inbox/conversations/$C/attachments" f18 413
chk "/api/v1/tenants/$T/inbox/conversations/$C/messages" f16 413
[ $fail -eq 0 ] && echo "PASS" || echo "FAIL"
exit $fail
