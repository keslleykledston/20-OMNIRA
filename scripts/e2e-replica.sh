#!/bin/bash
# CP.08: starts a SECOND omnira-api (a "replica") against the stack that scripts/e2e-journeys.sh left running (--keep): same binary, same database, same
# NATS/simulators, same flags; only the listen address differs. Prints the PID. The environment is copied from the running api of the throwaway stack, so
# nothing secret is written to a file and nothing outside this run is touched.
# Usage: . $WORK/env.sh; scripts/e2e-replica.sh <port> [NAME=value ...]      (extra NAME=value override, e.g. OMNIRA_GRACEFUL_SHUTDOWN=2)
set -eu
PORT=${1:?port}; shift || true
: "${E2E_API_URL:?source the env.sh of the kept stack first}" "${E2E_RUN:?}" "${E2E_OUT:?}"
case "$E2E_RUN" in jrn-[0-9]*) ;; *) echo "not a throwaway run: $E2E_RUN" >&2; exit 2 ;; esac
case "$PORT" in ''|*[!0-9]*) echo "bad port" >&2; exit 2 ;; esac
API_PORT=${E2E_API_URL##*:}
PID=$(ss -ltnpH "sport = :$API_PORT" 2>/dev/null | sed -n 's/.*pid=\([0-9]*\).*/\1/p' | head -1)
[ -n "$PID" ] || { echo "no api listening on :$API_PORT" >&2; exit 1; }
EXE=$(readlink "/proc/$PID/exe"); [ -x "$EXE" ] || { echo "cannot find the api binary" >&2; exit 1; }
case "$(tr '\0' '\n' < /proc/$PID/environ | grep -c "^OMNIRA_HTTP_ADDR=127.0.0.1:$API_PORT$")" in 1) ;; *) echo "pid $PID is not the throwaway api" >&2; exit 1 ;; esac
# the environment is copied from /proc and handed to the replica by python (os.execve environment), never through `env NAME=value` on a command line: `ps` shows argv, and with the
# real Gemini the api's environment holds the provider key (HML Gemini real). Overrides (NAME=value arguments) are applied on top.
RP=$(python3 - "$PID" "$EXE" "$PORT" "$E2E_OUT/api-replica-$PORT.log" "$@" <<'PY'
import os, subprocess, sys
pid, exe, port, log, *over = sys.argv[1:]
env = {}
for item in open(f'/proc/{pid}/environ', 'rb').read().split(b'\0'):
    if item.startswith(b'OMNIRA_'):
        k, _, v = item.partition(b'=')
        env[k.decode()] = v.decode()
env['OMNIRA_HTTP_ADDR'] = f'127.0.0.1:{port}'
for o in over:
    k, _, v = o.partition('=')
    env[k] = v
out = open(log, 'ab')
p = subprocess.Popen([exe], env=env, stdout=out, stderr=out, stdin=subprocess.DEVNULL, start_new_session=True)
print(p.pid)
PY
)
for i in $(seq 1 90); do curl -sf --max-time 2 "http://127.0.0.1:$PORT/internal/health/live" >/dev/null 2>&1 && { echo "$RP"; exit 0; }; sleep 0.5; done
echo "replica did not start" >&2; tail -20 "$E2E_OUT/api-replica-$PORT.log" >&2; exit 1
