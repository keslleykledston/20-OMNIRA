-- HUB-GRANTS-PROD-COUNT.sql — contagem SOMENTE LEITURA para o administrador rodar em produção ANTES de aplicar a migration 000229
-- (W5/W6 passo 2: o painel de Acessos passa a gravar chaves; backfill dos grants vivos sem conversation.read).
--
-- Só agregados: nenhum id, nome, telefone, e-mail ou conteúdo sai daqui. Roda em transação READ ONLY com limites curtos e termina em ROLLBACK.
-- Serve para qualquer versão a partir da 000108 (colunas permissions/delegable_permissions); não usa nada criado pela 000219 ou pela 000229
-- (o "legacy_all" é contado pela regra que a 000219 usa para marcá-lo: contrato sem a chave queues e sem queue_ids).
--
-- Como rodar (exemplo; ajuste o container/banco):
--   docker exec -i <container-postgres> psql -U <usuario> -d <banco> -X -v ON_ERROR_STOP=1 < docs/ops/HUB-GRANTS-PROD-COUNT.sql
--
-- "vivo" = status 'active' e validade não terminada (valid_until nulo ou futuro), o mesmo critério do backfill.

BEGIN READ ONLY;
SET LOCAL statement_timeout = '5s';
SET LOCAL lock_timeout = '1s';

-- 1. Concessões vivas sem conversation.read (as que só o inbox legado do Hub atende hoje), por tipo
SELECT 'grants_vivos_sem_conversation_read' AS medida,
       count(*)                                                       AS total,
       count(*) FILTER (WHERE cardinality(g.permissions) = 0)          AS sem_chave_alguma,
       count(*) FILTER (WHERE cardinality(g.permissions) > 0)          AS com_chaves_sem_leitura,
       count(*) FILTER (WHERE g.can_reply)                            AS modo_responder,
       count(*) FILTER (WHERE NOT g.can_reply)                        AS modo_ler,
       count(*) FILTER (WHERE NOT ('conversation.read' = ANY (c.delegable_permissions))) AS teto_do_contrato_sem_conversation_read
FROM effective_access_grants g
JOIN hub_tenant_service_contracts c ON c.id = g.service_contract_id
WHERE g.status = 'active' AND (g.valid_until IS NULL OR g.valid_until > now())
  AND NOT ('conversation.read' = ANY (g.permissions));

-- 2. Contratos, organizações (empresas titulares) e hubs afetados
SELECT 'afetados' AS medida,
       count(DISTINCT g.service_contract_id) AS contratos,
       count(DISTINCT g.tenant_id)           AS organizacoes,
       count(DISTINCT g.hub_id)              AS hubs,
       count(DISTINCT g.user_id)             AS pessoas
FROM effective_access_grants g
WHERE g.status = 'active' AND (g.valid_until IS NULL OR g.valid_until > now())
  AND NOT ('conversation.read' = ANY (g.permissions));

-- 3. Distribuição dos tipos de permissão de TODAS as concessões vivas (conjunto de chaves + can_reply; chaves são nomes de permissão, não dados pessoais)
SELECT CASE WHEN g.can_reply THEN 'responder' ELSE 'ler' END                        AS modo,
       COALESCE((SELECT string_agg(k, ',' ORDER BY k) FROM unnest(g.permissions) k), '(nenhuma)') AS chaves,
       count(*)                                                                    AS concessoes
FROM effective_access_grants g
WHERE g.status = 'active' AND (g.valid_until IS NULL OR g.valid_until > now())
GROUP BY 1, 2
ORDER BY 3 DESC, 1, 2;

-- 4. Teto dos contratos ativos que têm concessões afetadas (o backfill só grava dentro do teto)
SELECT COALESCE((SELECT string_agg(k, ',' ORDER BY k) FROM unnest(c.delegable_permissions) k), '(vazio)') AS teto_do_contrato,
       count(DISTINCT c.id) AS contratos
FROM hub_tenant_service_contracts c
WHERE EXISTS (SELECT 1 FROM effective_access_grants g
              WHERE g.service_contract_id = c.id AND g.status = 'active' AND (g.valid_until IS NULL OR g.valid_until > now())
                AND NOT ('conversation.read' = ANY (g.permissions)))
GROUP BY 1
ORDER BY 2 DESC, 1;

-- 5. Contratos legacy_all pendentes de revisão (marcados pela 000219, ou que ela marcaria se ainda não rodou)
SELECT 'contratos_legacy_all' AS medida,
       count(*)                                         AS total,
       count(*) FILTER (WHERE c.status = 'active')      AS ativos,
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM effective_access_grants g
                                      WHERE g.service_contract_id = c.id AND g.status = 'active'
                                        AND (g.valid_until IS NULL OR g.valid_until > now()))) AS com_concessao_viva,
       count(DISTINCT c.tenant_id)                      AS organizacoes
FROM hub_tenant_service_contracts c
WHERE jsonb_typeof(c.service_scope) = 'object'
  AND (c.service_scope ->> 'queues' = 'legacy_all' OR (NOT (c.service_scope ? 'queues') AND NOT (c.service_scope ? 'queue_ids')));

ROLLBACK;
