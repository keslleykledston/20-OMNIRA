#!/bin/bash
# CP.08 (Copilot): proves the proxy chain of the web container for the two long Copilot routes. Throwaway docker network and containers; touches nothing of the real stack.
#   - a slow "api" (answers after $DELAY s, default 75) behind web/nginx.conf;
#   - the Copilot routes (messages, proposals/{id}/confirm) must come back 200 (read timeout 150 s);
#   - any other /api route must still be cut at the default 60 s (504): the long timeout is NOT global.
# Usage: scripts/test-web-nginx-copilot-timeout.sh [path/to/nginx.conf]      (takes about 2 minutes)
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
CONF=${1:-$ROOT/web/nginx.conf}
DELAY=${DELAY:-75}
NET=ngxcop-$$; WEB=ngxcopweb-$$; API=ngxcopapi-$$; fail=0
TMP=$(mktemp -d); trap 'docker rm -f $WEB $API >/dev/null 2>&1; docker network rm $NET >/dev/null 2>&1; rm -rf "$TMP"' EXIT
cat > "$TMP/slow.py" <<PY
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    def _do(self):
        time.sleep($DELAY)
        body = ("ok uri=" + self.path + "\n").encode()
        self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    do_GET = do_POST = _do
    def log_message(self, *a): pass
ThreadingHTTPServer(("0.0.0.0", 8080), H).serve_forever()
PY
docker network create $NET >/dev/null
docker run -d --rm --name $API --network $NET --network-alias api -v "$TMP/slow.py":/slow.py:ro python:3-alpine python /slow.py >/dev/null
docker run -d --rm --name $WEB --network $NET -v "$CONF":/etc/nginx/conf.d/default.conf:ro \
  -v "$ROOT/web/security-headers.conf":/etc/nginx/snippets/security-headers.conf:ro nginx:alpine >/dev/null
sleep 3
T=11111111-1111-1111-1111-111111111111; C=22222222-2222-2222-2222-222222222222; P=33333333-3333-3333-3333-333333333333
code() { docker exec $WEB wget -q -S -O /dev/null --post-data='{}' --header 'Host: omnira.devops.k3gsolutions.com.br' --timeout=170 "http://127.0.0.1$1" 2>&1 | awk '/HTTP\//{print $2; exit}'; }
# the four requests run in parallel (each waits ~DELAY s); a background job cannot set $fail, so each writes its status code to a file
start() { ( code "$2" > "$TMP/$1.code" ) & }
echo "[api answers after ${DELAY}s]"
start 1 "/api/v1/tenants/$T/conversations/$C/copilot/messages"
start 2 "/api/v1/tenants/$T/conversations/$C/copilot/proposals/$P/confirm"
start 3 "/api/v1/tenants/$T/conversations/$C/copilot/session"
start 4 "/api/v1/tenants/$T/inbox/conversations/$C/messages"
wait
chk() { got=$(cat "$TMP/$1.code" 2>/dev/null); if [ "${got:-none}" = "$3" ]; then echo "  OK   $2 -> $got"; else echo "  FAIL $2 -> ${got:-none} (wanted $3)"; fail=1; fi; }
chk 1 "copilot messages passes the 60 s mark"         200
chk 2 "copilot proposal confirm passes the 60 s mark" 200
chk 3 "copilot session (GET-like route) is still cut at 60 s" 504
chk 4 "another POST under /api is still cut at 60 s"  504
[ $fail -eq 0 ] && echo "PASS" || echo "FAIL"
exit $fail
