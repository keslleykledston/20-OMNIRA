#!/usr/bin/env bash
# Tears down the homologation environment: ONLY the compose project omnira-hml (containers, network, named volumes) and the rehearsal
# container omnira-hml-restore. Nothing else on this machine is touched: every command is scoped by `-p omnira-hml`.
#
#   scripts/homologation/down.sh                 docker compose -p omnira-hml down -v --remove-orphans, then proves nothing named omnira-hml* is left
#   scripts/homologation/down.sh --rmi           also removes the images the project built (omnira-hml-api, -worker, -web)
#   scripts/homologation/down.sh --purge-secrets also deletes the config directory (stack.env, TLS key, Keycloak admin password, backups of the realm)
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"
RMI=0 PURGE=0
for a in "$@"; do case $a in --rmi) RMI=1 ;; --purge-secrets) PURGE=1 ;; *) sed -n 2,8p "$0"; exit 2 ;; esac; done

echo "== docker compose -p $HML_PROJECT down -v --remove-orphans"
hml_dc --profile '*' down -v --remove-orphans 2>&1 | tail -20 || true
if docker inspect omnira-hml-restore >/dev/null 2>&1 && [ "$(docker inspect -f '{{index .Config.Labels "omnira.hml"}}' omnira-hml-restore)" = restore ]; then
  docker rm -fv omnira-hml-restore >/dev/null && echo "removed the rehearsal container omnira-hml-restore"
fi
if [ "$RMI" -eq 1 ]; then
  for i in api worker web; do docker image rm "$HML_PROJECT-$i" >/dev/null 2>&1 && echo "removed image $HML_PROJECT-$i" || true; done
fi
echo "== left over (must be empty)"
left=$( { docker ps -a --format 'container {{.Names}}' | grep -E ' omnira-hml' || true
          docker volume ls --format 'volume {{.Name}}' | grep -E ' omnira-hml' || true
          docker network ls --format 'network {{.Name}}' | grep -E ' omnira-hml' || true; } )
if [ -n "$left" ]; then echo "$left"; echo "FAIL: resources of $HML_PROJECT remain"; exit 1; fi
echo "(nothing named omnira-hml* remains)"
if [ "$PURGE" -eq 1 ]; then
  [ -n "$HML_CONFIG_DIR" ] && [ "$HML_CONFIG_DIR" != / ] && [ "$HML_CONFIG_DIR" != "$HOME" ] || die "refusing to purge '$HML_CONFIG_DIR'"
  rm -rf -- "$HML_CONFIG_DIR" && echo "secrets directory $HML_CONFIG_DIR deleted"
else
  echo "secrets kept in $HML_CONFIG_DIR (the next up.sh reuses them; --purge-secrets deletes them)"
fi
