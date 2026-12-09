#!/usr/bin/env bash
# Dev local do OMNIRA atras de https://omnira.devops.k3gsolutions.com.br (projeto compose 20-omnira = os MESMOS volumes do dev anterior).
#   OMNIRA_DEV_ENV=/caminho/.env OMNIRA_DEV_OVERLAY=/caminho/dev-overrides.env scripts/dev-devops.sh up|down|status|logs [servico]
# `down` NUNCA remove volumes. WhatsApp: so WAHA (volumes novos waha_dev_*), allowlist de destinatarios fechada; Meta desligado.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
ENV_FILE=${OMNIRA_DEV_ENV:?OMNIRA_DEV_ENV = .env real (modo 600, fora do git)}
OVERLAY=${OMNIRA_DEV_OVERLAY:?OMNIRA_DEV_OVERLAY = dev-overrides.env}
for f in "$ENV_FILE" "$OVERLAY"; do [ -r "$f" ] || { echo "ABORT: $f ilegivel"; exit 2; }; done
dc() { docker compose -p 20-omnira --profile whatsapp-unofficial --env-file "$ENV_FILE" --env-file "$OVERLAY" -f "$ROOT/docker-compose.yml" -f "$ROOT/deploy/compose/dev-devops.yml" "$@"; }
case ${1:-} in
  up)     dc config --quiet; dc up -d --build ;;
  down)   dc down --remove-orphans ;;
  status) dc ps; echo; printf 'web  : '; curl -s -o /dev/null -w '%{http_code}\n' "http://127.0.0.1:${DEV_PORT_WEB:-23000}/"; printf 'api  : '; docker exec omnira-api wget -q -O /dev/null http://localhost:8080/healthz && echo ok || echo FALHA ;;
  logs)   shift; dc logs --tail 100 "$@" ;;
  *)      sed -n 2,5p "$0"; exit 2 ;;
esac
