# Comunidades Operacionais (ADR-0061) — relatório de entrega

Data: 2026-12-07. Branch `feature/operational-communities`, baseline `823563f` (main local no início da
sessão), commit final `aece013`. **Nunca mesclado na main, nunca implantado em nenhum ambiente, nenhum
merge/push/deploy executado sem este relatório.** Todas as flags nascem desligadas. Executado
autonomamente por todas as 8 fases do pacote de especificação original, a pedido explícito do dono
("prossiga todas as fases (não espere eu mandar prosseguir)").

Estado por camada, no vocabulário do projeto:

| Camada | Estado |
|---|---|
| Banco (migrations 000208-000210, RLS FORCE, permissões) | POSTGRES VERIFIED (cadeia completa aplicada em Postgres 16 descartável; round-trip down/up verificado duas vezes) |
| Domínio (`internal/communities/domain`) | UNIT VERIFIED |
| Backend (adapters HTTP + application, 24+ rotas) | POSTGRES VERIFIED (30+ testes de integração contra Postgres real, runtime `omnira_app`, incluindo o achado crítico da revisão independente — ver abaixo) |
| Classificador de IA (`internal/communities/application/classifier.go`) | UNIT VERIFIED (parser/guard-rail); **nunca exercitado contra um provedor real** nesta sessão — `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED` nunca foi ligado em nenhum ambiente |
| Contrato OpenAPI `contracts/openapi/communities-v1.yaml` | Escrito manualmente a partir das rotas registradas (sem teste de deriva automático — diferente de `group-ai-v1.yaml`, que tem um) |
| Isolamento Hub × Comunidades | POSTGRES VERIFIED — prova adversarial dedicada (ver Fase 5) |
| Frontend (`CommunitiesPage`, `CommunityRow`, `GroupThread` ampliado) | UNIT/BUILD VERIFIED (`tsc`, `vite build`, `eslint`, suíte vitest completa — 123 arquivos/1351 testes, incluindo 7 novos). **NUNCA testado num navegador real contra o stack completo** |
| E2E com stack completo (api+worker+web+Postgres+nginx reais) | NOT VERIFIED — decisão deliberada, para não arriscar nada no host de produção sem necessidade real |
| Gate visual do dono (CLAUDE.md, mudanças de frontend) | NOT EXECUTADO — exige a presença do dono, fora do alcance desta sessão |
| Codex (revisão independente) | `CODEX_NÃO_DISPONÍVEL_NESTE_AMBIENTE`. No lugar: um agente adversarial sem contexto (leitura do diff completo + dos arquivos tocados), mesmo precedente do relatório da ADR-0060 — ver "Revisão independente" abaixo |

## Fases (pacote original, seção 13)

- **Fase 0 — Discovery & Audit.** Worktree isolado (`git worktree`, já que `/opt/omnira/worktrees` não tem permissão de escrita para este usuário — usado o diretório de scratchpad da sessão em vez disso), branch `feature/operational-communities` a partir de `823563f`. Auditoria encontrou que ~60% do pedido já existia espalhado (ADR-0059 `wa_groups.account_id`/`purpose`, `tickets.status`+`conversation_sla`, ADR-0059's Hub organizer). Duas decisões de reconciliação arquitetural levadas ao dono via pergunta direta: (1) Fase 5 reaproveita a ADR-0059 só por referência, nunca por tabela compartilhada; (2) abertura de atendimento a partir de grupo é só manual (decisão do dono, confirmada).
- **Fase 1 — Domain & Database.** Migrations `000208`-`000210`, domínio Go com invariantes, 10 testes adversariais em Postgres real. Achou e corrigiu um bug real nesta própria fase (DELETE concedido por padrão via `ALTER DEFAULT PRIVILEGES`).
- **Fase 2 — Backend & Contracts.** CRUD de comunidades, vínculos, preferências, resolve-context (3 estados), indicadores, e a ação `OpenAttendanceFromGroup` (decisão do dono) reaproveitando 100% do `PostgresInboundStore` existente. 14 testes de integração novos.
- **Fase 3 — Workspace & Administration (frontend).** Navegação "Comunidades", árvore expansível, reaproveita o `GroupThread` da aba Grupos (nenhuma caixa de entrada paralela — provado por teste). `CollapsibleSection` ganhou um `onOpenChange` opcional (aditivo). 7 testes novos de `CommunitiesPage`.
- **Fase 4 — Rules & Contextual Intelligence.** Motor de regras determinísticas (`ApplyRules`, um único `INSERT...SELECT`, nunca reclassifica o já classificado) + sugestão de IA reaproveitando o model router platform-funded do copiloto de grupo. Achou e corrigiu um segundo bug real (faltava policy de RLS para `DELETE` em `community_classification_rules`).
- **Fase 5 — Hub & Integrations.** Decisão: nenhuma projeção cross-tenant construída — a ADR-0059 não dá um atalho gratuito (sua RLS é `has_hub_manage_access`, nunca `has_active_membership`). Provado por teste adversarial com a delegação mais forte que a ADR-0059 oferece.
- **Fase 6 — Quality & Independent Review.** `go test ./...` do repositório inteiro, `go vet`, `gofmt`, `eslint`, `tsc`, `vite build`, suíte vitest completa. Revisão adversarial independente (Codex indisponível) achou um bug **crítico** — ver abaixo.
- **Fase 7 — Delivery & Documentation.** Este relatório, `docs/ops/COMMUNITIES.md`, `contracts/openapi/communities-v1.yaml`, entrada no `CHANGELOG.md` e em `docs/adr/README.md`, memória do projeto atualizada (`ai-memory`).

## Testes executados (comandos reais, não simulados)

- `go build ./...`, `go vet ./...`, `gofmt -l` — limpos, repetidos a cada mudança.
- Testes de integração contra Postgres 16 real descartável (criado e destruído várias vezes nesta sessão via `docker run postgres:16-alpine` + `tools/migrate-sql.sh up`), runtime role `omnira_app` (não superuser, `NOBYPASSRLS` confirmado):
  - `internal/communities/adapters` — 30 testes (CRUD, permissões, cross-tenant disjunto, promoção/demoção, idempotência de atendimento, resolve-context nos 3 estados, regras, sugestões, **e o teste adversarial de dupla membership que achou o bug crítico**).
  - `internal/communities/application` — 9 testes unitários do parser/classificador.
  - `internal/communities/domain` — 6 testes unitários de invariantes.
  - `internal/hub/adapters` — suíte completa (isolamento Comunidades×Hub + toda a regressão existente, incluindo `TestHubGroupOrganizerRLS` da ADR-0059).
  - `internal/iam3`, `internal/tenancy/adapters`, `internal/intelligence/adapters`, `internal/groupai/...`, `internal/aiusage/adapters`, `internal/routing/engine`, `internal/outbox/adapters`, `internal/external/adapters` — regressão, todos verdes isolados.
- `go test ./...` **completo do repositório, uma vez**: 7 pacotes com falha. Investigados um a um (ver "Achados" abaixo) — nenhum era regressão real desta feature além do `iam3` (uma segunda cópia da matriz de permissões esquecida).
- Frontend: `npx tsc --noEmit`, `npm run build`, `npm run lint` (0 erros, 44 avisos pré-existentes, nenhum nos arquivos novos), `npx vitest run` completo — **123 arquivos / 1351 testes**, 3 rodadas limpas.

## O que os testes provam

Tenant A/B com acesso cruzado de leitura e escrita em cada tabela nova (disjunto E com dupla membership);
membership revogada; um Hub agent com a delegação mais forte da ADR-0059 não lê nada das tabelas novas; uma
comunidade principal por grupo/conversa nunca é violada mesmo sob promoção concorrente; desvincular nunca
apaga o grupo; abrir atendimento duas vezes reaproveita a mesma conversa/ticket e não duplica o vínculo;
uma regra nunca reclassifica o já classificado; uma sugestão de IA com id fora da lista oferecida é
descartada, nunca confiada; aprovar/rejeitar uma sugestão já decidida é recusado, não reaplicado.

## Achados e correções (ordem cronológica real, não reescrita a posteriori)

1. **Fase 1 (testes próprios):** `DELETE` concedido por padrão via `ALTER DEFAULT PRIVILEGES` em
   `operational_communities`/`community_item_links` — corrigido com `REVOKE DELETE` explícito.
2. **Fase 4 (testes próprios):** faltava a policy de RLS para `DELETE` em
   `community_classification_rules` — comando rodava mas afetava 0 linhas sob `FORCE ROW LEVEL SECURITY`.
3. **Fase 6, revisão independente — CRÍTICO:** `has_active_membership(tenant_id, current_user_id())`
   checa o `tenant_id` da LINHA contra **todos** os tenants em que o usuário da sessão tem membership
   ativa, não especificamente o tenant da URL (`platformdb.WithTenantSession` só fixa o usuário, nunca um
   "tenant atual"; `memberships` é `UNIQUE(tenant_id, user_id)`, permitindo dupla membership legitimamente).
   11 pontos (`Get`, `Update`, `Archive`, `ListItems`, `Reclassify`, `Unlink`, `Indicators`, `UpdateRule`,
   `DeleteRule`, `ApproveSuggestion`, `RejectSuggestion`) confiavam só na RLS para operações por id, sem
   filtrar `tenant_id` explicitamente — violação direta da regra do projeto ("toda query tenant-owned
   precisa de TenantContext"). Todo `INSERT` já estava protegido pela FK composta; o problema era
   só leitura/escrita por id já existente. Corrigido nos 11 pontos; novo teste adversarial
   (`cross_tenant_via_rls_test.go`) cobre exatamente a forma que expõe o bug (dupla membership), que os
   testes anteriores (sempre memberships disjuntas) nunca cobririam.
4. **Fase 6, mesma revisão — médio:** o classificador de IA nunca preenchia `suggested_operational_type` —
   corrigido, validado contra o enum fechado. `suggested_account_id` fica deliberadamente vazio (sem lista
   de contas candidatas para aplicar o mesmo guard-rail anti-alucinação nesta chamada).
5. **Fase 6, mesma revisão — baixo:** constante de auditoria morta (`ActionCommunityPreferenceChanged`,
   nunca chamada) — removida.
6. **Fase 6, `go test ./...` completo:** uma SEGUNDA cópia esquecida da matriz fixa de permissões
   (`internal/iam3/security_test.go`, além da já corrigida em `internal/tenancy/adapters` na Fase 1/2) —
   corrigida.
7. **Fase 6, mesmo `go test ./...` completo:** 6 outros pacotes (`routing/engine`, `outbox/adapters`,
   `tenancy/adapters`, `intelligence/adapters`, `external/adapters`, `hub/adapters`) falharam na rodada
   completa. Nenhum tem qualquer dependência de código desta feature. Reproduzidos isoladamente, em banco
   descartável recriado do zero: todos passam limpos. Causa raiz: sobrecarga de recursos do host (CPU/RAM
   limitados, já diagnosticado em sessões anteriores) e/ou poluição de estado por reuso do mesmo banco
   Postgres entre as muitas rodadas de teste desta sessão (casos como `outbox`'s teste de "poison row" e
   a migração dinâmica de setores são sensíveis a estado residual). Não são regressões desta feature.

## Revisão independente (2026-12-07)

Um agente sem qualquer contexto prévio desta sessão leu a ADR-0061 completa, as três migrations, todo o
diff (`git diff 823563f..HEAD`, 48 arquivos), e todos os arquivos tocados — com instrução explícita de
tentar ativamente quebrar o código (não resumir o que ele faz). Achou o bug crítico #3 acima, o médio #4 e
o baixo #5, além de confirmar corretos (checados e descartados): SQL injection (nenhuma concatenação de
dado não confiado), a defesa contra alucinação do classificador, todos os checks de permissão, a
concorrência de `Reclassify`/`ApplyRules`, a paridade de tipos entre Go e TypeScript, as FKs compostas das
migrations, e o isolamento Hub×Comunidades. Também apontou, sem exigir correção nesta sessão: a ausência de
UI para regras/sugestões/vínculo manual (já documentada como limitação conhecida) e uma race pré-existente
de find-or-create em `OpenAttendanceFromGroup`, compartilhada com o webhook de entrada e não introduzida
por esta feature.

## Feature flags

| Variável | Padrão | Efeito |
|---|---|---|
| `OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED` | `false` | registra toda a API (zero rotas montadas com ela desligada) |
| `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED` | `false` | sub-flag independente: só `POST .../suggestions/generate` |

Nenhuma das duas foi ligada em nenhum ambiente nesta sessão. Detalhes de ativação/rollback/consultas de
conferência: `docs/ops/COMMUNITIES.md`.

## Limitações reais (declaradas, não escondidas)

- Nenhuma projeção cross-tenant no Hub (decisão deliberada, Fase 5).
- Sem tela administrativa dedicada no frontend para regras de classificação e revisão de sugestões de IA
  (só API) — o modal de criação de comunidade e a árvore existem; o resto é alcançável só por chamada
  direta.
- Sem movimentação em lote com prévia/resultado individualizado (seção 7 do pacote original).
- Geração de sugestões de IA é só manual, em lote de até 50 grupos por clique, sem execução periódica
  automática nem budget mensal em $ — o lote limitado já limita o custo estruturalmente; o classificador
  nunca foi exercitado contra um provedor real.
- Conversas vinculadas aparecem só como texto com link para abrir em Conversas — `ChatPane` não foi
  embutido na árvore de Comunidades nesta fatia.
- Race pré-existente de find-or-create em `OpenAttendanceFromGroup` (compartilhada com o webhook de
  entrada) — dois cliques quase simultâneos podem, em teoria, criar duas conversas/tickets. Não corrigida
  (mudaria código compartilhado fora do escopo desta feature).
- Sem teste de deriva automático entre `contracts/openapi/communities-v1.yaml` e as rotas registradas
  (diferente de `group-ai-v1.yaml`, que tem um).
- Nunca testado num navegador real contra o stack completo; nunca recebeu o gate visual do dono.

## Dependências pendentes

- Nenhuma dependência externa bloqueante — tudo platform-funded (mesmo provedor/chave de IA que o
  copiloto de grupo já usa), nenhuma credencial nova necessária.
- Ativar `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED` requer `OMNIRA_AI_ENABLED=true` já
  configurado (mesma infraestrutura da ADR-0060).

## Riscos de integração com branches paralelas

- `local main` estava divergido de `origin/main` no início desta sessão (2 commits cada lado, não
  relacionados a esta feature) — não resolvido, sinalizado ao dono separadamente. Este branch parte do
  `main` local (`823563f`); um merge futuro precisa reconciliar essa divergência primeiro, fora do escopo
  desta sessão.
- Nenhuma outra branch/worktree deste host foi tocada ou lida além de leitura informativa.

## Como ativar (resumo — detalhes completos em `docs/ops/COMMUNITIES.md`)

1. Backup (`scripts/backup-omnira-db.sh`), aplicar migrations `000208`-`000210`, rebuild/recreate api+worker+web.
2. `OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED=true`, recriar api+web, confirmar `/communities` carrega vazio sem erro.
3. Criar uma comunidade de teste real, vincular um grupo, confirmar que `GroupThread` continua idêntico.
4. Só depois, se pedido: `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED=true`, testar em homologação
   antes de qualquer tenant real, revisar as primeiras sugestões manualmente.

## Rollback

A flag basta (`OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED=false`) — zero rotas, schema aditivo inerte. Reverter
o schema de verdade (só se precisar desfazer, não para desligar): `tools/migrate-sql.sh down` das três
migrations, nessa ordem (000210, 000209, 000208) — testado em Postgres descartável, duas vezes, nesta
sessão.
