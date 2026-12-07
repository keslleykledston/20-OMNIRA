# Comunidades Operacionais — operação (ADR-0061)

Estado (2026-12-07): mesclado em `main` (PR #4) e **ativo em produção neste host**:
`OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED=true` (API registrada), `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED=false`
(sugestão de IA continua desligada, pendente de homologação — passo 6 abaixo). Migrations `000208`–`000210`
aplicadas no Postgres real. Backup pré-deploy: `backups/omnira_dev/omnira_dev_20261207T210312Z.dump`.
Nenhuma comunidade criada ainda em nenhum tenant real — API disponível, mas sem uso de produto ainda
(ver passo 5 abaixo, ainda pendente). Relatório completo: `docs/delivery/OPERATIONAL-COMMUNITIES-REPORT.md`.

## O que é

Agrupador organizacional, tenant-scoped, sobre `wa_groups` e opcionalmente `conversations` — nunca uma
caixa de entrada paralela, nunca uma concessão de acesso própria (quem pode ler um grupo/conversa continua
decidido só pela RLS dele). Permite ao agente ver rapidamente qual operação/empresa/cliente cada grupo
representa, com indicadores de atendimento/SLA agregados por comunidade. Grupo nunca ganha fila/SLA por
conta própria (ADR-0015 preservada) — só por clique explícito do agente ("Abrir atendimento").

## Chaves (variáveis de ambiente)

| Variável | Padrão | Efeito |
|---|---|---|
| `OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED` | false | registra toda a API de Comunidades (api) e a navegação no frontend passa a fazer sentido ter dados; **zero rotas montadas** com a flag desligada |
| `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED` | false | sub-flag independente: liga só `POST .../communities/suggestions/generate` (sugestão de IA). Regras determinísticas e classificação manual funcionam sem ela |
| `OMNIRA_AI_MODEL_COMMUNITY_CLASSIFY` | = `OMNIRA_AI_MODEL` | modelo da tarefa de classificação (curta, ~400 tokens de saída) |

Além dessas: `OMNIRA_AI_ENABLED=true` com provedor/modelo/chave da plataforma (a MESMA infraestrutura do
copiloto de grupo, ADR-0060 — não é a chave própria do tenant, ADR-0016). Sem isso, `NewModelRouterFromConfig`
simplesmente não registra a tarefa e `GenerateSuggestions` responde 503.

Permissões novas (migration 000208): `community.read` (admin + supervisor + **agente** — é a navegação do
próprio agente) e `community.manage` (admin + supervisor, igual a `account.manage`).

## Ordem de ativação (quando o dono mandar)

1. Backup: `scripts/backup-omnira-db.sh`.
2. Migrations `000208`–`000210`: `docker compose up migrate`.
3. Rebuild/recreate **api, worker e web**.
4. Ligar `OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED=true`, recriar api+web. Confirmar que `/communities`
   carrega vazio ("Nenhuma comunidade ainda") sem erro para quem já tem `community.read`.
5. Criar a primeira comunidade de teste (seção 7 do pacote original — ex.: um Cenário B real), vincular um
   grupo já habilitado, confirmar que ele aparece na árvore e que `GroupThread` continua idêntico (nenhuma
   regressão na aba Grupos).
6. Só depois, se pedido: `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED=true` — testar
   `POST /communities/suggestions/generate` num tenant de homologação antes de qualquer tenant real; revisar
   as primeiras sugestões manualmente (seção 8 do pacote exige validação humana, sempre).

Smoke público depois de qualquer deploy: as rotas de Comunidades vivem sob
`/api/v1/tenants/{tenant_id}/communities` e `/api/v1/tenants/{tenant_id}/groups/{group_id}/attendances` —
confirmar que o gateway/nginx já cobre esse prefixo (mesmo padrão de `/groups`, sem exceção nova).

## Conferir

```sql
-- comunidades por tenant e quantos grupos/conversas cada uma tem
SELECT c.tenant_id, c.name, c.operational_type, c.status,
  count(*) FILTER (WHERE l.group_id IS NOT NULL) AS grupos,
  count(*) FILTER (WHERE l.conversation_id IS NOT NULL) AS conversas
FROM operational_communities c
LEFT JOIN community_item_links l ON l.tenant_id=c.tenant_id AND l.community_id=c.id AND l.status='active'
GROUP BY c.id, c.tenant_id, c.name, c.operational_type, c.status ORDER BY c.tenant_id, c.name;

-- grupos habilitados ainda sem comunidade principal (Cenário F)
SELECT g.tenant_id, g.name FROM wa_groups g
WHERE g.enabled AND NOT EXISTS (
  SELECT 1 FROM community_item_links l WHERE l.tenant_id=g.tenant_id AND l.group_id=g.id AND l.classification='primary' AND l.status='active');

-- sugestões de IA pendentes de revisão humana
SELECT tenant_id, group_id, suggested_community_id, confidence, reason, created_at
FROM community_classification_suggestions WHERE status='pending' ORDER BY created_at DESC;

-- atendimentos abertos a partir de um grupo (ADR-0061 Decisão 2)
SELECT tenant_id, actor_id, resource_id AS conversation_id, created_at
FROM audit_events WHERE action='community.attendance_opened_from_group' ORDER BY created_at DESC LIMIT 20;

-- uso de IA da classificação (mesmo ledger do copiloto de grupo)
SELECT task, count(*), sum(input_tokens), sum(output_tokens), count(*) FILTER (WHERE NOT success)
FROM ai_usage WHERE task = 'community_classify' GROUP BY task;
```

## Rollback

A flag basta: `OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED=false` remove as ~20 rotas do roteamento
(`internal/platform/httpserver/server.go`, `RegisterCommunitiesHandlers`) sem exigir migração reversa — o
schema é aditivo e fica inerte. `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED=false` basta para
desligar só a geração de sugestões, deixando o resto intacto.

Reverter o schema (só se precisar desfazer de verdade, não para desligar a feature):
```
tools/migrate-sql.sh down 000210_community_user_preferences
tools/migrate-sql.sh down 000209_community_classification
tools/migrate-sql.sh down 000208_operational_communities
```
nessa ordem — testado em Postgres descartável nesta sessão (round-trip completo, duas vezes).

## Limitações conhecidas (declaradas, não escondidas)

- Nenhuma projeção cross-tenant no Hub (ADR-0061, addendum Fase 5) — decisão deliberada, provada por teste
  adversarial (`internal/hub/adapters/communities_isolation_test.go`).
- Sem tela administrativa dedicada no frontend para regras/sugestões — hoje só API; a árvore e o modal de
  criação de comunidade existem, revisão de regras/sugestões ainda não tem UI.
- Sem movimentação em lote com prévia (seção 7 do pacote).
- Geração de sugestões é só manual (clique de admin), em lote de até 50 grupos; sem execução periódica
  automática nem budget mensal em $ — o lote limitado já limita o custo estruturalmente.
- Sem verificação E2E num navegador real contra o stack completo nesta sessão (ver relatório final) — só
  UNIT/POSTGRES/HTTP/BUILD VERIFIED, nunca "pronto para produção" sem o gate visual do dono.
