#!/usr/bin/env bash
# HML Gemini real — orchestrator of the Copilot homologation battery (web/e2e-copilot/hml-gemini-real.spec.ts, journeys G01-G23).
#
#   REAL (spends money, within E2E_GEMINI_CAP_USD):
#     E2E_GEMINI_KEY_FILE=<file, mode 600> E2E_GEMINI_MODEL=<model id> E2E_GEMINI_PRICE_IN=<US$/1M> E2E_GEMINI_PRICE_OUT=<US$/1M> scripts/hml-gemini-real.sh
#   SIMULATED (development of the battery; no key, no cost; assertions are structural invariants only):
#     HML_GEMINI_SIM=1 E2E_CRM_HOST=127.0.0.3 scripts/hml-gemini-real.sh
#
# What it does: (a) checks the settings (the key ONLY from a file with mode 600, never printed), (b) E2E_CRM_HOST defaults to 127.0.0.2 (the lab-sim owns 127.0.0.1:8443) and
# E2E_GEMINI_CAP_USD to 8, (c) brings the stack up with scripts/e2e-journeys.sh --copilot [--real-gemini] --keep --no-scripts --no-rollback -g CJ00 (CJ00 prepares the WhatsApp line, the
# company, the CRM ticket and the attendance), (d) runs the spec, (e) prints the cost summary (tokens, US$, balance of the US$ 10 ceiling), (f) leaves the stack RUNNING (--keep) and says how to stop it.
# Output: $E2E_OUT/gemini-real/{observations.json,observations.md,screens/GNN-*.png}.
# Settings: E2E_GEMINI_STOP_USD (default 7: the spec stops the battery above it), E2E_GEMINI_PACE_MS (default 20000 real / 0 simulated), E2E_GEMINI_CAP_TOKENS (default 10000000, the US$ cap rules),
#           HML_GEMINI_CEILING_USD (default 10, only for the balance line), HML_GEMINI_OUT (output folder), HML_GEMINI_GREP (spec filter, default all journeys), E2E_NODE_MODULES.
set -euo pipefail
umask 077
HERE="$(cd "$(dirname "$0")/.." && pwd)"
SIM="${HML_GEMINI_SIM:-0}"
export E2E_CRM_HOST="${E2E_CRM_HOST:-127.0.0.2}"
CEILING="${HML_GEMINI_CEILING_USD:-10}"
GREP="${HML_GEMINI_GREP:-G[0-9][0-9] }"

if [ "$SIM" != 1 ]; then
  : "${E2E_GEMINI_KEY_FILE:?set E2E_GEMINI_KEY_FILE (a file with mode 600; never paste the key in a chat or on a command line)}" "${E2E_GEMINI_MODEL:?set E2E_GEMINI_MODEL}" "${E2E_GEMINI_PRICE_IN:?set E2E_GEMINI_PRICE_IN (US\$ per 1M input tokens, at or above the published price)}" "${E2E_GEMINI_PRICE_OUT:?set E2E_GEMINI_PRICE_OUT}"
  [ -f "$E2E_GEMINI_KEY_FILE" ] && [ "$(stat -c %a "$E2E_GEMINI_KEY_FILE")" = 600 ] || { echo "E2E_GEMINI_KEY_FILE must be a regular file with mode 600"; exit 1; }
  export E2E_GEMINI_CAP_USD="${E2E_GEMINI_CAP_USD:-8}" E2E_GEMINI_CAP_TOKENS="${E2E_GEMINI_CAP_TOKENS:-10000000}"
  MODE_ARGS=(--real-gemini)
  echo "== REAL Gemini: model $E2E_GEMINI_MODEL, price in/out US\$ $E2E_GEMINI_PRICE_IN/$E2E_GEMINI_PRICE_OUT per 1M, cap US\$ $E2E_GEMINI_CAP_USD (stop of the battery at US\$ ${E2E_GEMINI_STOP_USD:-7}), CRM at $E2E_CRM_HOST:8443"
else
  MODE_ARGS=()
  echo "== SIMULATED Gemini (development): no key, no cost, CRM at $E2E_CRM_HOST:8443"
fi

# this host's Docker default address pools can be exhausted by other projects: take a free /24 of 10.211.0.0/16 for the stack network (override with E2E_DOCKER_SUBNET)
if [ -z "${E2E_DOCKER_SUBNET:-}" ]; then
  for x in $(seq 77 140); do
    if ! ip -4 route | grep -q "^10\.211\.$x\." && ! docker network ls -q | xargs -r docker network inspect --format '{{range .IPAM.Config}}{{.Subnet}} {{end}}' | grep -q "^10\.211\.$x\."; then E2E_DOCKER_SUBNET="10.211.$x.0/24"; break; fi
  done
  export E2E_DOCKER_SUBNET
fi
echo "== docker subnet for the stack: ${E2E_DOCKER_SUBNET:-default}"
export E2E_OUT="${HML_GEMINI_OUT:-/data/cafegpt/omnira-hml/gemini/runs/$(date +%Y%m%d-%H%M%S)$([ "$SIM" = 1 ] && echo -sim)}"
mkdir -p "$E2E_OUT"; chmod 700 "$E2E_OUT"
echo "== output: $E2E_OUT"

LOG="$E2E_OUT/stack-up.log"
set +e
"$HERE/scripts/e2e-journeys.sh" --copilot "${MODE_ARGS[@]}" --keep --no-scripts --no-rollback -g 'CJ00' 2>&1 | tee "$LOG"
RC=${PIPESTATUS[0]}
set -e
ENVSH=$(sed -n 's/^--keep: stack \(jrn-[0-9]*\) left running.* env: \(.*\/env\.sh\)\..*/\2/p' "$LOG" | tail -1)
RUN=$(sed -n 's/^--keep: stack \(jrn-[0-9]*\) left running.*/\1/p' "$LOG" | tail -1)
[ -n "$ENVSH" ] && [ -f "$ENVSH" ] || { echo "the stack did not come up (rc=$RC): see $LOG"; exit 1; }
[ "$RC" = 0 ] || { echo "CJ00 (preparation) failed (rc=$RC): see $LOG. The stack $RUN is still up; stop it as printed above."; exit 1; }
STOPCMD="docker rm -fv \$(docker ps -aq -f name=$RUN-); docker network rm $RUN-net; kill \$(pgrep -f '$(dirname "$ENVSH")/(bin|dist)'); rm -rf $(dirname "$ENVSH")"

echo "== battery G01-G23 (stack $RUN)"
set +e
(
  # shellcheck disable=SC1090
  . "$ENVSH"
  cd "$HERE/web"
  if [ "$SIM" = 1 ]; then export HML_GEMINI_SIM=1; else export COPILOT_REAL_GEMINI=1; fi
  COPILOT_PHASE=hml npx playwright test -c playwright.copilot.config.ts hml-gemini-real.spec.ts -g "$GREP"
)
PW=$?
set -e

echo "== cost summary"
PG=$RUN-pg
q() { docker exec "$PG" psql -U omnira -d journeys -X -q -At -F '|' -c "$1"; }
IFS='|' read -r CALLS DENIED TOK COST < <(q "SELECT calls, denied, used_tokens, round(used_cost_usd, 6) FROM ai_budget_counters WHERE tenant_id IS NULL AND period='month' ORDER BY period_start DESC LIMIT 1" || true)
IN=$(q "SELECT coalesce(sum(input_tokens),0) FROM ai_budget_calls WHERE status IN ('settled','expired','released')" || echo 0)
OUTT=$(q "SELECT coalesce(sum(output_tokens),0) FROM ai_budget_calls WHERE status IN ('settled','expired','released')" || echo 0)
echo "model calls: ${CALLS:-0} (denied: ${DENIED:-0}) | tokens in/out: $IN/$OUTT (platform counter: ${TOK:-0}) | estimated cost: US\$ ${COST:-0}"
awk -v c="${COST:-0}" -v t="$CEILING" 'BEGIN { printf "VIRTUAL balance of the US$ %s ceiling (paid-tier equivalent of the estimate): US$ %.4f left. This is NOT the financial balance: on the Free Tier Google bills US$ 0, so the financial balance is untouched. (The estimate uses the prices typed for the run.)\n", t, t - c }'
q "SELECT 'calls by status: ' || coalesce(string_agg(status || '=' || n, ', '), 'none') FROM (SELECT status, count(*) n FROM ai_budget_calls GROUP BY status) x" || true
echo "observations: $E2E_OUT/gemini-real/observations.md (json next to it), screenshots: $E2E_OUT/gemini-real/screens/"
echo "playwright exit code: $PW"
echo "== the stack $RUN is STILL RUNNING (--keep). Stop it with:"
echo "   $STOPCMD"
exit "$PW"
