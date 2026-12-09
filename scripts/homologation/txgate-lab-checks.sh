#!/usr/bin/env bash
# Commit gate (ResponseGate + request transaction) on a real server, LAB numbers: media downloads of 3 MiB, 4 MiB, 4 MiB+1 and 30 MiB; a slow client
# (curl --limit-rate 50k) until the 15 s WriteTimeout; a client killed at 20%; a write cancelled in flight; 40 simultaneous downloads (RSS, connections
# in use, a probe request meanwhile); the longest transaction seen. See internal/hub/adapters/txgate_lab_checks_integration_test.go for what is real
# and what is not. Uses ONLY the throwaway PostgreSQL/NATS of scripts/test-integration-one.sh (loopback, labelled, removed on exit) and curl on loopback.
#
# Usage: scripts/homologation/txgate-lab-checks.sh [pool size ...]      default: 8 24   (production: max(4, NumCPU) connections)
#        OUT=<file>   where the numbers go (default /data/cafegpt/tmp/omnira-evidence/rc1-txgate/lab-checks.txt; appended)
# Do not run it on a loaded host without saying so: the timings are recorded together with /proc/loadavg.
set -euo pipefail
cd "$(dirname "$0")/../.."
OUT=${OUT:-/data/cafegpt/tmp/omnira-evidence/rc1-txgate/lab-checks.txt}
mkdir -p "$(dirname "$OUT")"
command -v curl >/dev/null || { echo "curl is required"; exit 1; }
POOLS=("$@"); [ ${#POOLS[@]} -gt 0 ] || POOLS=(8 24)
{ echo "### $(date -Is) tree $(git rev-parse --short HEAD)$(git diff --quiet HEAD -- . ':!docs' || echo +dirty), host $(nproc) cpus, load $(cut -d' ' -f1-3 /proc/loadavg)"; } >>"$OUT"
for pool in "${POOLS[@]}"; do
  echo "--- pool $pool" | tee -a "$OUT"
  TXGATE_LAB=1 TXGATE_OUT="$OUT" TXGATE_POOL="$pool" TIMEOUT=${TIMEOUT:-20m} VERBOSE=1 \
    scripts/test-integration-one.sh ./internal/hub/adapters 'TestTxGateLab' | grep -E '^(--- |FAIL|ok|PASS|panic)|txgate_lab' || true
done
echo "numbers appended to $OUT"
