#!/usr/bin/env bash
# READ-ONLY inventory of the Hub grants/contracts affected by the legacy-inbox retirement (docs/product/W5-W6-PARITY.md, migration 000229),
# against the HOMOLOGATION database. Changes nothing: every statement runs in BEGIN READ ONLY ... ROLLBACK. Ids only: no names, phones or e-mails.
#
#   scripts/homologation/grants-inventory.sh                 report on the database of the omnira-hml stack
#   scripts/homologation/grants-inventory.sh --counts        machine form (name<TAB>value), used by preflight.sh
#   scripts/homologation/grants-inventory.sh --container C --db D [--user U]
#                                                            any other Postgres container (e.g. a throwaway database); the SAME read-only
#                                                            statements. For PRODUCTION the administrator runs, by hand and on their own
#                                                            responsibility, docs/ops/HUB-GRANTS-PROD-COUNT.sql (aggregates only):
#                                                              docker exec -i <postgres> psql -U <owner> -d <db> -X -v ON_ERROR_STOP=1 < docs/ops/HUB-GRANTS-PROD-COUNT.sql
#
# Report: counts by category (the SQL file above), then the ids of (1) live grants without conversation.read and (2) contracts whose queue
# scope is legacy_all or has no queues, for administrative review in the Acessos screen (the grant/contract id is what the panel and hubctl take).
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
MODE=report CONTAINER="" DB="" USER_=omnira
while [ $# -gt 0 ]; do
  case $1 in
    --counts) MODE=counts ;;
    --container) CONTAINER=$2; shift ;;
    --db) DB=$2; shift ;;
    --user) USER_=$2; shift ;;
    *) sed -n 2,16p "$0"; exit 2 ;;
  esac
  shift
done
if [ -n "$CONTAINER" ]; then
  [ -n "$DB" ] || { echo "--container needs --db" >&2; exit 2; }
  psqlro() { docker exec -i "$CONTAINER" psql -U "$USER_" -d "$DB" -X -q -v ON_ERROR_STOP=1 "$@"; }
  TARGET="container $CONTAINER, database $DB"
else
  . "$HERE/lib.sh"
  hml_have_env || { echo "no $HML_ENV_FILE: the homologation stack was never created (scripts/homologation/up.sh)" >&2; exit 2; }
  cid=$(hml_cid postgres); [ -n "$cid" ] || { echo "the postgres of $HML_PROJECT is not running" >&2; exit 2; }
  DB=$(hml_get OMNIRA_DB_NAME)
  psqlro() { docker exec -i "$cid" psql -U omnira -d "$DB" -X -q -v ON_ERROR_STOP=1 "$@"; }
  TARGET="stack $HML_PROJECT, database $DB"
fi

LIVE="g.status = 'active' AND (g.valid_until IS NULL OR g.valid_until > now())"
LEGACY="(jsonb_typeof(c.service_scope) = 'object' AND (c.service_scope ->> 'queues' = 'legacy_all' OR (NOT (c.service_scope ? 'queues') AND NOT (c.service_scope ? 'queue_ids'))))"
NOQUEUES="(jsonb_typeof(c.service_scope) = 'object' AND (c.service_scope ->> 'queues' = 'none'
          OR (c.service_scope ->> 'queues' = 'listed' AND coalesce(jsonb_array_length(CASE WHEN jsonb_typeof(c.service_scope -> 'queue_ids') = 'array' THEN c.service_scope -> 'queue_ids' END), 0) = 0)
          OR (NOT (c.service_scope ? 'queues') AND c.service_scope ? 'queue_ids' AND coalesce(jsonb_array_length(CASE WHEN jsonb_typeof(c.service_scope -> 'queue_ids') = 'array' THEN c.service_scope -> 'queue_ids' END), 0) = 0)))"
HEAD="BEGIN READ ONLY; SET LOCAL statement_timeout = '10s'; SET LOCAL lock_timeout = '1s';"

if [ "$MODE" = counts ]; then
  psqlro -t -A -F $'\t' <<SQL
$HEAD
SELECT 'grants_vivos_sem_conversation_read', count(*) FROM effective_access_grants g WHERE $LIVE AND NOT ('conversation.read' = ANY (g.permissions));
SELECT 'teto_sem_conversation_read', count(*) FROM effective_access_grants g JOIN hub_tenant_service_contracts c ON c.id = g.service_contract_id
 WHERE $LIVE AND NOT ('conversation.read' = ANY (g.permissions)) AND NOT ('conversation.read' = ANY (c.delegable_permissions));
SELECT 'contratos_legacy_all', count(*) FROM hub_tenant_service_contracts c WHERE $LEGACY;
SELECT 'contratos_legacy_all_com_concessao_viva', count(*) FROM hub_tenant_service_contracts c
 WHERE $LEGACY AND EXISTS (SELECT 1 FROM effective_access_grants g WHERE g.service_contract_id = c.id AND $LIVE);
ROLLBACK;
SQL
  exit 0
fi

echo "OMNIRA - inventario de concessoes do Hub (SOMENTE LEITURA) - $(date -u +%FT%TZ)"
echo "alvo: $TARGET"
echo "ids apenas (concessao, contrato, organizacao, hub, pessoa); nenhum nome, telefone ou e-mail; nada foi alterado (READ ONLY + ROLLBACK)"
echo
echo "== 1. contagens por categoria (docs/ops/HUB-GRANTS-PROD-COUNT.sql)"
psqlro -P pager=off < "$ROOT/docs/ops/HUB-GRANTS-PROD-COUNT.sql"
echo
echo "== 2. concessoes vivas SEM conversation.read (revisar na tela de Acessos ou 'hubctl serving grant'; so o inbox legado as atende)"
psqlro -P pager=off -P footer=off <<SQL
$HEAD
SELECT g.id AS concessao, g.service_contract_id AS contrato, g.tenant_id AS organizacao, g.hub_id AS hub, g.user_id AS pessoa,
       CASE WHEN g.can_reply THEN 'responder' ELSE 'ler' END AS modo,
       CASE WHEN cardinality(g.permissions) = 0 THEN 'sem_chave_alguma' ELSE 'chaves_sem_leitura' END AS situacao,
       CASE WHEN 'conversation.read' = ANY (c.delegable_permissions) THEN 'teto_ok' ELSE 'TETO_SEM_conversation.read' END AS teto_do_contrato
  FROM effective_access_grants g JOIN hub_tenant_service_contracts c ON c.id = g.service_contract_id
 WHERE $LIVE AND NOT ('conversation.read' = ANY (g.permissions))
 ORDER BY g.tenant_id, g.hub_id, g.id;
ROLLBACK;
SQL
echo
echo "== 3. contratos com escopo de filas legacy_all (todas as filas) ou sem filas (none / listed vazio), para revisao administrativa"
psqlro -P pager=off -P footer=off <<SQL
$HEAD
SELECT c.id AS contrato, c.tenant_id AS organizacao, c.hub_id AS hub, c.status,
       CASE WHEN $LEGACY THEN 'legacy_all' ELSE 'sem_filas' END AS categoria,
       (SELECT count(*) FROM effective_access_grants g WHERE g.service_contract_id = c.id AND $LIVE) AS concessoes_vivas
  FROM hub_tenant_service_contracts c
 WHERE $LEGACY OR $NOQUEUES
 ORDER BY categoria, c.tenant_id, c.hub_id, c.id;
ROLLBACK;
SQL
echo
echo "fim do inventario (somente leitura)"
