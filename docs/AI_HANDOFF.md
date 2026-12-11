# Handoff — simplificação e recuperação do produto

Atualizado 2026-12-08. Claude Code assumiu do Codex em 2026-12-07. Decisões, domínio e prioridades: [product/PRODUCT-RECOVERY.md](product/PRODUCT-RECOVERY.md).
Matriz/achados: [product/FEATURE-MATRIX.md](product/FEATURE-MATRIX.md). Benchmark: [product/MARKET-BENCHMARK.md](product/MARKET-BENCHMARK.md). Grupos: [adr/0061](adr/0062-groups-in-the-attendance-core.md). Versões anteriores deste
arquivo estão no histórico Git (mais detalhe por fatia).

## Onde está

- Branch integradora `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification` (commits no `.git` principal).
  Fatias em `simp/*` (worktrees `/data/cafegpt/tmp/wt-simp-*`), integradas por merge `--no-ff` após revisão Codex e testes em Postgres real.
- Nada implantado, enviado (push), etiquetado, mesclado na main ou executado em produção. Flags novas desligadas por padrão.
- **Último gate (árvore `ab40a4cf`):** `scripts/test-migration-sequence.sh` 000207→000228 PASS (upgrade com dados, downs guardados, instalação
  limpa); `scripts/test-integration.sh` 49/49; tsc limpo; Vitest 1433/1433; Playwright mock 58/58. A 000223 não existe (reservada, não usada).

## Feito (resumo por fatia; detalhe no ADR/docs citados)

| Fatia | Migrations | Onde ler |
|---|---|---|
| Ingestão (pending/enabled/excluded), grupo = conversa, mensagens de grupo no inbox, envio ao grupo (WAHA; Meta 422) | 208–210, 212 | ADR-0062 G0–G2b |
| `tenant_agent` com `group.read` (decisão do dono) | 211 | ADR-0062 "Agentes" |
| Demandas no grupo (várias por grupo, manuais) | — | ADR-0062 "Demandas" |
| Custo RLS (sessões 3,4 s → 50 ms; JIT off na lista) | 213 | `perf/RLS-BENCHMARK.md` |
| Grupos pelo Hub (`group.read` no contrato E no grant) | 214 | ADR-0062 G4 |
| Recibos de comando só do que o delegado vê; projeção de `wa_groups`; escopo de filas explícito `all`/`listed`/`none` (`legacy_all` marcado para revisão) | 215–216 | ADR-0062 "Escopo do Hub"; `ops/HUB-OPERATOR-GUIDE.md` |
| Delegado do Hub conclui tarefas no escopo; autor de mensagem de grupo para o delegado (telefone mascarado) | 217–218 | ADR-0062 "Tarefas e autor" |
| G3b: mensagem de grupo em atendimento só em `messages`; `wa_group_messages` = captura; view `group_message_log`; ids externos estáveis; "Apagar histórico" por marca | 219 | ADR-0062 G3b |
| Workspace único: operação por aba, troca sem reload, painel de operações recolhível, contador por operação em `/me/operations`, aba agregada "Todas" retirada | — | `product/W5-W6-PARITY.md` |
| Onboarding: checklist "Pronto para atender?"; aba Auditoria; API de auditoria sem metadata crua (vazamento de PII corrigido) | — | `product/AUDIT-AUTH-ONBOARDING-ADMIN.md` |
| Auth: primeiro admin sempre por convite (um por empresa); desligar/reativar pessoa da plataforma; senha só no Keycloak | 222 | ADR-0038 adendo |
| Desempenho do Hub delegado: guardas de grupo calculam o conjunto uma vez por comando (lista do delegado com grupos 45,6 s → 0,38 s p50) | 221 | `perf/RLS-BENCHMARK.md` "Hub delegado" |
| Chamado ERP preso: ação auditada de reconciliação (existe, com leitura obrigatória no ERP; ou não criado), nota obrigatória, métricas e alertas | 223 | ADR-0013 adendo; `ops/TICKET-RECONCILIATION.md` |
| Sem perda silenciosa: localização, contato, enquete e desconhecido viram mensagem visível (Meta e WAHA, privado e grupo); `@lid` entra se já ligado | 224 | `ops/RUNBOOK-INBOX-WAHA.md`, `ops/META.md` |
| Respostas rápidas ("/" no composer, gestão em Configurações, escopo de fila/setor/contrato) | 225 | CHANGELOG |
| IXC listado como indisponível; contratos todos validados (YAML quebrado corrigido); binários e arquivos espúrios fora do git | — | `product/AUDIT-CRM-AUTOMATION-INSTALL-API.md` |
| Testes instáveis com causa provada (heartbeat, eventos do Hub, latência externa, FlowEditor, AdminConsole) | — | commits `test(...)` |
| Homologação WAHA preparada (não executada) | — | `ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md` |

Revisão Codex em todas as fatias; nenhum CRITICAL/HIGH aberto. Riscos aceitos e documentados: índice da 000221 e locks da 000222 bloqueiam
escrita durante o build (medir tabelas e usar janela de manutenção); oráculo por tempo do convite de primeiro admin (só o operador de
plataforma aciona).

## Decisões do dono (2026-12-08)

Delegado conclui tarefas; escopo de filas explícito (contratos antigos preservados e sinalizados); delegado vê autor da mensagem de grupo
(mínimo); um Workspace operacional com painel recolhível; recibos fora do escopo = falha; G3b e W5/W6 autorizados.

**2026-12-08 (2ª rodada):** CRM P0 = **K3G CRM**; IXC e demais ERPs = P2 (roadmap, não bloqueiam o piloto). Prioridades P0/P1/P2 em
`product/PRODUCT-RECOVERY.md` §4. Autorizados: transição das concessões da tela de Acessos (sem ampliar; acesso novo vai para revisão),
revisão dos contratos `legacy_all` na gestão existente, preparação WAHA (sem execução real), 2FA/Keycloak só em ambiente isolado, leitura
agregada em produção só com papel somente leitura (não existe: SQL preparado para o administrador), OS externa → chamados, nó HTTP, retirada
do roteamento antigo após paridade, Compose de produção, teto de custo de IA, visão agregada no Workspace, 22 jornadas executadas.

## Rodada 2 — estado das fatias (atualizado 2026-12-09)

**Mescladas na integradora** (cada uma com Codex até sem bloqueio, ou verificação do orquestrador lendo o diff; `CODEX_PLUGIN_NOT_EXECUTED` só nas rodadas finais pequenas de waha-prep, ai-cost e k3gcrm):
`ixc` (P2), `aggregate` (Todas as operações), `routing` (motor único, flags `OMNIRA_ROUTING_ENGINE_*` removidas), `mig-locks` (medição 218/219 e janela, só docs/scripts), `flow-http` (mig 229, flag OFF), `waha-prep` (preparação; homologação real NÃO executada), `access-perms` (mig 226), `k3gcrm` (P0; mig 230; poller de status OFF), `ai-cost` (mig 228), `keycloak-2fa` (mig 227; produção NÃO alterada).
Validado na árvore integrada após cada merge: `go build`, `go vet ./...`, testes unitários dos pacotes tocados, `tsc` e `scripts/test-migration-sequence.sh` 207→230 (PASS).

**Também mescladas:** `journeys` (J00–J21 passaram; J22 = classe 4: imagem WAHA fixada recusada pelo WhatsApp, `Client outdated (405)`) e `compose-prod` (Codex rodada 2; clean room de produção PASS).
Na integradora, retirada do inbox legado do Hub continua dependente da prova de equivalência e decisões do dono. Estado atualizado dos gates e da revisão item 16 consta em “Retomada — leia primeiro”.

Migrations da rodada (numeração ORIGINAL da linhagem do Copilot; na árvore integrada, CP.01, tudo a partir de 208 foi renumerado +3): 226 access, 227 device second factor (2FA), 228 ai-cost, 229 flow-http, 230 k3gcrm — hoje 229, 230, 231, 232, 233.

**Pedidos únicos ao dono**, sem duplicar nas seções seguintes, estão consolidados em “Retomada — leia primeiro”.

## RC1 — estado após a integração bidirecional K3G CRM (atualizado 2026-12-09) — LEIA ANTES DA "Retomada" abaixo

Esta seção **substitui** as linhas "K3G CRM", "Seleção de empresa" e "Novos itens do dono" da Retomada onde divergirem. Tudo abaixo: sem push, tag, merge na main, deploy ou produção. Evidência persistente: `/data/cafegpt/tmp/omnira-evidence/` (`rc1-txgate/proofs.txt`, `crm-contract/`). Lista única do dono: [ops/RC1-HOMOLOGATION.md](ops/RC1-HOMOLOGATION.md). Verificação da API externa, matriz Chatwoot e pedido ao CRM: [product/K3G-CRM-BIDIRECIONAL.md](product/K3G-CRM-BIDIRECIONAL.md), [ops/crm-handoff/PEDIDO-CRM-TIMELINE-ANEXOS-TOKEN.md](ops/crm-handoff/PEDIDO-CRM-TIMELINE-ANEXOS-TOKEN.md).

| Fatia (branch `simp/*`, mesclada) | Estado | Rótulo |
|---|---|---|
| Resposta de escrita só após commit confirmado (`ResponseGate`, commit/rollback com contexto destacado, 15 s; panic depois de responder → 500) | feito, 6 provas em Postgres real | POSTGRES VERIFIED |
| Empresa fora dos vínculos do contato; grupo mantém empresa padrão; Hub sem `group.read` não altera empresa de grupo (falha fechada) | feito | POSTGRES + J23 navegador (WAHA simulado) |
| Padrões seguros: IA paga bloqueada sem teto global e preço (`OMNIRA_AI_REQUIRE_BUDGET=true`); nó HTTP fechado por padrão; 2FA/nginx do Keycloak em Keycloak descartável; poller com 3 provas | feito | REAL (Keycloak descartável) / FIXTURE (CRM) |
| Nota no chamado do CRM (`POST …/timeline`, contrato oficial) — migration 000234 | feito | FIXTURE |
| Follow-up com anexos (`POST …/attachments` + `followupId`; estados por arquivo; quarentena recusada) — migration 000235 | feito | FIXTURE |
| Reconciliação de nota/follow-up incerto lendo `GET …/timeline` (nunca reenvia sozinho) | feito | FIXTURE |
| API externa (ADR-0050..0053), titularidade, headless | verificada na branch atual; ver K3G-CRM-BIDIRECIONAL.md | SIMULADO (Postgres; sem WAHA/Meta/CRM reais) |

**Regressão final direcionada: commit `8921641d`** (build/vet, integração `channels`+`inbox`, `tsc`, Vitest do inbox, jornadas 22/22 incl. J23; `rc1-final-8921641d/`). Dev local em `omnira.devops` (`ops/DEV-DEVOPS.md`). Anterior: `c4b6f8f4` (integração de 9 pacotes, Vitest 173, tsc, migrations 207→233, jornadas 22/22 incl. J23) em `rc1-final-c4b6f8f4/`. Decisões finais do dono (2026-12-09) e o que falta: `ops/RC1-HOMOLOGATION.md`. Ambiente isolado: `ops/HOMOLOGATION-ENV.md` (`scripts/homologation/`). **Gate completo anterior:** commit `58dab29e` (harness J23 corrigido em `1fa85d77`), evidência em `/data/cafegpt/tmp/omnira-evidence/rc1-gate-58dab29e/` (build/vet, migrations 207→232, integração completa, tsc, Vitest 1.514, jornadas 22/22, J22 41/41). Bundle da branch: `/data/cafegpt/tmp/omnira-evidence/rc1-bundle/`. Detalhe e incidentes de infraestrutura: `ops/RC1-HOMOLOGATION.md` §0.

Fatos importantes: (1) o contrato REAL da nota interna externa é `POST /external/conversations/{id}/notes {text}` e do template `{id, params}`; o relatório de outubro que o CRM recebeu descreve outra forma (`/messages` + `visibility`), logo o CRM precisa ser corrigido (está no pedido ao CRM) — decisão do dono: manter o endpoint ou aceitar alias. (2) Paridade de grupos pela API externa: leitura sim, escrita AUSENTE por desenho; não declarar bidirecional. (3) `POST /external/conversations` reaproveita conversa por telefone sem a regra de visibilidade de fila/contato interno/spam (QUEBRADO menor, aberto, teste documenta). (4) Credencial do CRM = chave de API opaca (Bearer); permissões dela sobre timeline/attachments NÃO provadas. (5) SSE e mídia externa não seguram transação; mídia do inbox/grupos >4 MiB transmite dentro da sessão limitada pelo `WriteTimeout` de 15 s (sem `statement_timeout` no repositório). (6) Migrations em uso: até 000235.

## Copilot — consolidação e prontidão operacional (CP.01–CP.07, 2026-12-09/10) — LEIA ANTES DAS SEÇÕES DO COPILOT ACIMA

- Branch integradora `integ/omnira-copilot-ops-readiness` (worktree `/data/cafegpt/tmp/wt-copilot-ops`; base `integ/omnira-copilot-consolidation` em `/data/cafegpt/tmp/wt-copilot-integ`). Nada mesclado na main, enviado, etiquetado ou implantado. Todas as chaves do Copilot/retenção **desligadas**.
- Documento mestre (matrizes, medições, ativação, rollback, GO/NO-GO): [product/COPILOT-HOMOLOGATION.md](product/COPILOT-HOMOLOGATION.md). Evidência fora do Git: `/data/cafegpt/tmp/omnira-evidence/copilot/` (cp01 gates, cp05 jornadas/capturas, cp06 capacidade, codex/).
- Chaves: `OMNIRA_COPILOT_WORKSPACE_ENABLED`, `OMNIRA_COPILOT_DELEGATED_ENABLED`, `OMNIRA_COPILOT_MEDIA_ENABLED`, `OMNIRA_COPILOT_CRM_CONCURRENCY` (padrão 2), `OMNIRA_RETENTION_EXECUTE_ENABLED`, `OMNIRA_RETENTION_MEDIA_FROM_POLICY`; web: `omnira.copilot.panel`, `omnira.copilot.delegated`.
- Migrations do Copilot: 237 workspace, 238 `copilot.use`, 239 retenção, 240 varreduras de mídia por política, 241 acesso delegado. Sem número duplicado em 208–241.
- Jornadas de navegador: `scripts/e2e-journeys.sh --copilot` (CJ00–CJ20; `--keep --no-rollback` deixa a stack para depurar; recusa alvo que não seja loopback + marcador `jrn-<pid>`). Capacidade: `COPILOT_CAPACITY=1 … -g CP06` contra stack `--keep` com a API reiniciada com `pool_max_conns`.
- Achados reais desta rodada (todos com teste): chave de mídia nunca lida do ambiente; empresa nomeada por id de conta (o que o painel manda) era recusada pelo navegador de chamados; resposta >15 s cortada pelo `WriteTimeout`; operações presas ao CRM esgotam o pool (teto por processo); varredura de mídia ignorava retenção legal criada durante a execução.
- Armadilhas: `pkill -f` com o padrão na própria linha mata o shell (usar `ps|grep -E "[x]…"|kill`); `&` sem aspas num arquivo `source`d manda o comando para background; o painel pede `window.confirm` na confirmação (o teste precisa aceitar o diálogo); `tenant_agent` não tem `ticket.read` (a aba Chamados diz "Sem autorização"; a leitura pelo Copiloto usa `ticket.read` OU `ticket.create`); sessão do Copiloto é por (usuário, conversa, **empresa**): leituras de sessão no teste precisam de `?company_id=`.
- Pendências externas: WhatsApp real, Gemini real no laço do navegador, credencial mínima do CRM, decisão 60×180 dias de mídia, `proxy_read_timeout` ≥ 120 s no Nginx, 2 réplicas/SIGTERM não medidos.

### CP.08 — fechamento (2026-12-10) — leia a seção 13 de [product/COPILOT-HOMOLOGATION.md](product/COPILOT-HOMOLOGATION.md)
- Mesma branch `integ/omnira-copilot-ops-readiness`; nada enviado/mesclado/etiquetado/implantado. `ce9c8b02` é ancestral; 7 remoções deliberadas listadas (13.1). Migrations até **242** (prazo de mídia explícito).
- Novo: leituras do CRM do assistente soltam a conexão (`ListShort/DetailShort`); teto de resposta 120 s (`OMNIRA_COPILOT_ASK_TIMEOUT_SECONDS`) + proxy 150 s só nas 2 rotas (`deploy/nginx/omnira-copilot-timeouts.conf`, `scripts/test-web-nginx-copilot-timeout.sh`); limites de mídia `OMNIRA_COPILOT_MEDIA_*`; retenção de mídia por organização (60 dias legados, 180 da K3G só explícito); painel do Copiloto na caixa/lista unificada do Hub; preset `copiloto` ganhou `service.read`.
- Provado: 24 jornadas de navegador (CJ00–CJ23), 9 casos de 2 réplicas (`scripts/e2e-replica.sh`, `cp08-replicas.spec.ts`: SIGTERM nunca repete escrita externa; 20/min é POR PROCESSO), nginx. Preparado e NÃO executado: Gemini real (`--real-gemini`), CRM real, WhatsApp real (`docs/ops/COPILOT-WHATSAPP-HOMOLOGATION.md`).
- Limitação a decidir: agente do Hub não assume pela lista "Todas as operações" (`assign` não delegável); lá a escrita é recusada. Lista única de dependências do dono: 13.11.
- Armadilhas do harness: rodar CJ21/CJ23 isoladas contra stack `--keep` já usada dá falso erro (sessões/estado acumulados): sempre rodada completa; os screenshots `test-failed-N` acumulam páginas de testes anteriores; `codex-companion status` só funciona com cwd na worktree; reruns do gate: um pacote de temporização (`platformrelease/agent`) falha sob carga e passa isolado.

### CP.09 — experiência de produto e fechamento (2026-12-10) — leia a seção 14 de [product/COPILOT-HOMOLOGATION.md](product/COPILOT-HOMOLOGATION.md)
- Branch `feat/omnira-copilot-product-experience` (worktree `/data/cafegpt/tmp/wt-copilot-px`; UI do Codex em `feat/omnira-copilot-px-ui`, já mesclada). Migrations até **244**. Nada enviado/mesclado/etiquetado/implantado.
- Novo: sidebar não modal; claim do Hub pela lista unificada (o "assign não delegável" do CP.08 estava ERRADO: faltava `conversation.claim`); revogação por `pg_notify`+LISTEN (≈0,3 s); `focus_message_ids`; `error_code`; blocos estruturados do servidor; backup sem podar legal hold; docs do provedor Gemini.
- Provado: CJ00–CJ28 + R1–R9 PASS no gate; capturas reais em 4 viewports. Revisão independente do Codex: 1 HIGH (backup×hold) corrigido com teste.
- **Encerramento do ciclo CP.09 (2026-12-10, aprovado pelo dono; NÃO iniciar CP.10, nada de novas funções):** leia `docs/product/COPILOT-HOMOLOGATION.md` seções 14.7, 14.11, 14.13–14.16 e `docs/ops/COPILOT-RELEASE-CANDIDATE.md` (candidato, migrations 208–244, flags, instalação/atualização/rollback, Nginx, dimensionamento PG, **procedimento de homologação real**, GO/NO-GO). Estado: Implementado + Testado + Homologado em laboratório (simuladores). **Não** homologado com fornecedor real; **não** aprovado visualmente (Graphite Teal aplicado; galeria em `omnira-evidence/copilot/cp09/captures-final/galeria/`); **não** liberado em piloto/produção.
- **Legal hold × backup de mídia:** proteção **integral NÃO garantida** (resíduo de ms, não aceito pelo dono) ⇒ **`MEDIA_BACKUP_PRUNE` desligado por padrão**: nada é removido de nenhuma cópia, o backup operacional segue, crescimento em `backups/omnira_media/storage-growth.tsv`. A serialização por lock de retenção continua no script (testes PG reais 43/43 + 67/67).
- **Intermitentes sem causa comprovada (14.16):** R9 (idle-in-transaction de uma sessão de 196 s da pilha principal lendo `channel_credentials`; falhou em 2 de 3 sequências completas, passa isolado) e CJ27 (painel fechou em 14,9 s pelo polling em vez do sinal; 1 de 3), e `TestLockAcrossTwoProcesses` (`platformrelease/agent`, módulo não tocado; **gate unitário NÃO integralmente aprovado**). Harness agora marca conexões com `application_name`. Se R9 for provado defeito de produto: **corrigir antes de produção**.
- **Git:** branch `feat/omnira-copilot-product-experience` preservada; integrada **localmente** por fast-forward em `integ/omnira-copilot-ops-readiness`. **Sem push, merge na main, tag ou deploy.** Gate completo no tip `b93ef6b2`; commits posteriores só mudam scripts de backup/harness/testes direcionados/docs (código Go e `web/src` idênticos).
- Armadilhas: capturas/jornadas repetidas numa stack `--keep` acumulam estado (use `release` / stack nova); `Edit` de `web/src` só em UMA worktree por vez (Codex × Claude); `ctl('/crm/ticket')` com `status` numérico quebra a lista do CRM ("CRM indisponível"); nunca `pkill -f` com padrão na própria linha.

## OMNIRA Copilot Workspace (branch `feat/omnira-copilot-workspace`, 2026-12-09) — NÃO mesclado, NÃO enviado, NÃO implantado

Painel direito do Workspace virou "OMNIRA Copilot" (Contexto | Chamados | Copiloto) atrás de flag; assistente privado do agente com ferramentas de leitura e **propostas** que só viram escrita com confirmação humana. Estado, ativação/desativação, riscos e a revisão independente: `docs/product/COPILOT-WORKSPACE-STATUS.md`. Contratos: `…-API-CONTRACT.md` (com apêndice do que ficou) e `…-VISUAL-CONTRACT.md`.

- Backend: `internal/copilot/{domain,application,adapters}`, migrations 237 (tabelas privadas por RLS) e 238 (`copilot.use`), porta de chat + Gemini (`internal/ai`), navegador de chamados (`internal/tickets/application/crm_browse.go`). Flag `OMNIRA_COPILOT_WORKSPACE_ENABLED` (padrão false). Frontend: `web/src/components/copilot/`, flag `omnira.copilot.panel` (localStorage) ou `VITE_COPILOT_PANEL=1`.
- Provado: Postgres real (privacidade, replay, hash, permissão, execução única, chamado ativo, empresa), Vitest 1525, Playwright com API mockada (4 resoluções + celular), capturas em `/data/cafegpt/tmp/omnira-evidence/copilot/screens-after/`.
- **Não provado:** chamada real ao Gemini; escrita real no CRM pelo executor (só CRM de fixture); imagem/PDF/vídeo inline; áudio além do pipeline existente. Codex não rodou (`CODEX_PLUGIN_NOT_EXECUTED`).
- Armadilhas: os serviços de nota/follow-up/status agem só no chamado **ativo** da conversa (nunca aceite um id do cliente sem `ExpectedExternalTicketID`); `ReleaseSession` já é chamado em `prep` (não use o querier da request depois); proposta `executing` antiga vira `uncertain`, nunca reexecutar; rotas do Copiloto e do navegador **não** são delegáveis (a lista revisada `delegable_routes_test.go` as exclui).

**Homologação controlada 2026-12-09 (ainda NÃO mesclado/enviado/implantado, sem tag):** Gemini real (sintético, ≈ US$ 0,013) e CRM real (2 notas privadas, chamado 28677 da K3G Solutions) provados; política de retenção por tenant (migration 239, `docs/product/COPILOT-RETENTION-POLICY.md`, apagamento automático DESLIGADO; só relatório para histórico/mídia/resumos/auditoria); Codex real rodou (HIGH de concorrência hold×apagamento e MEDIUM do corpo Gemini, ambos corrigidos com teste); screenshots reais em `/data/cafegpt/tmp/omnira-evidence/copilot/screens-after-hml/`. Detalhes e riscos residuais: `COPILOT-WORKSPACE-STATUS.md` (seções "Rodada 2" e "Homologação controlada"). Em aberto (dono): aprovar valores de retenção/política de privacidade; chave de serviço do CRM dedicada e mínima; ligar (ou não) a varredura de mídia de 60 dias à política (180); merge.
- Armadilhas novas: os testes `*_live_*` só rodam com variáveis `OMNIRA_GEMINI_HML_*` / `OMNIRA_CRM_HML_*` (nunca coloque valor de chave em arquivo versionado nem em `sed`); `retention_copilot_purge` e criação de hold se serializam por lock consultivo (não remova o gatilho); a página de configurações é `/settings/general`; o Vite em :3000 deste host pode ser outro serviço — use `PLAYWRIGHT_BASE_URL` com `vite preview` próprio.

## Retomada — leia primeiro (atualizado 2026-12-09, árvore testada `3d46badb`)

- **Onde:** branch `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification`. Sem push, tag, merge na main, deploy ou ação em produção. Todas as fatias estão mescladas (incl. `simp/company-context` e `simp/legacy-inbox-transition`).
- **Evidência persistente (não depender de /tmp nem do scratchpad):** `/data/cafegpt/tmp/omnira-evidence/final-3d46badb/` (integration, migrations, tsc, vitest, playwright-mock, build-vet, journeys, j22-rerun) e `j22-run1*`/`j22-run2*` na pasta pai.
- **Gate final no commit `3d46badb` (execução real, nesta máquina):** integração Go/Postgres/NATS `exit=0` (49 pacotes) · migrations 207→230 PASS · `tsc` PASS · Vitest 137 arquivos/1.478 testes PASS · Playwright mock PASS (UI com mocks; não é integração real) · `go build ./... && go vet ./...` PASS · jornadas J00–J21 **22/22 PASS** (WAHA/CRM/antivírus **simulados**) · **J22** (instalação isolada, compose): falhou UMA vez dentro do harness com a máquina em load ~54 (log perdido com o diretório temporário — causa NÃO provada) e **passou sozinha, 41/41** (`j22-rerun.log`). O harness agora preserva o log da J22 (`E2E_KEEP_LOGS`, padrão /tmp). Rodar o gate dentro do `run.sh` da pasta de evidência.
- **J22, causa do erro antigo (provada):** imagem WAHA `gows-2026.8.2` → log do próprio WAHA `Client outdated (405)`; com `gows-2026.11.1` a J22 passa 41/41 incluindo o QR real. Padrão do compose/scripts agora `${WAHA_IMAGE:-devlikeapro/waha:gows-2026.11.1}`. A imagem em PRODUÇÃO não foi verificada nem alterada.
- **Vitest, 11 falhas intermediárias (Codex, 2026-12-08):** não reproduzidas (2 execuções limpas depois); causa NÃO isolada; hipótese: execução durante a troca do `web/node_modules`. Tratar como instabilidade não explicada, monitorar.
- **Seleção de empresa cliente (P0 K3G):** feita (cenários A–G), regras e limitações em `docs/product/PRODUCT-RECOVERY.md`. Validada com Postgres real (servicectx + hub) e Vitest; NÃO há E2E de navegador real dessa tela.
- **K3G CRM:** caminho de chamado = `tickets/application/create_external_ticket` → conector `k3g_ticketing` (`/api/support/tickets`) → painel de chamados; testado só contra CRM **simulado** (J09/J10/J16). Lacuna: registrar informação em chamado existente (`POST /api/support/tickets/{id}/timeline`): o corpo não está documentado no OpenAPI do CRM e o código-fonte do CRM não foi achado em disco; instrução ao CRM: documentar o corpo do `timeline` (e idempotência). Não implementado de propósito.
- **Inbox legado do Hub:** transição pronta e reversível (métrica `omnira_hub_legacy_inbox_requests_total`, flag `OMNIRA_HUB_LEGACY_INBOX_ENABLED`, matriz em `docs/product/W5-W6-PARITY.md`); NADA removido. Remoção depende das decisões do dono.
- **Codex:** esta sessão o usou só para análise estática (não roda docker/bind e não consegue commitar). Resultados dele são "análise estática". Job órfão `task-mxfjrha8` cancelado (pid morto) com autorização do dono.
- **Regras que seguem:** sem push/tag/merge/deploy/WhatsApp real; nunca `gofmt -w` na árvore toda; nunca `docker buildx history`; nunca `pkill -f`; agentes não usam `git stash`; harness das jornadas exige a porta 127.0.0.1:8443 livre; `web/node_modules` é link local ignorado pelo git (não versionar).
- **Pedidos únicos ao dono:** (1) homologação real WAHA conforme `docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`; (2) token K3G CRM de escopo mínimo e empresa/chamado de teste para homologação; (3) executar somente-leitura `docs/ops/HUB-GRANTS-PROD-COUNT.sql` e `scripts/migration-lock-bench/prod-size-readonly.sql`; (4) decidir grants sem `conversation.read`, contratos `legacy_all`/sem filas e tetos que bloqueiam legado; (5) definir faixas privadas `OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW`/`OMNIRA_CRM_PRIVATE_ALLOW`, limite do nó HTTP, teto global e preços de modelos de IA; (6) autorizar 2FA administrativa (`OMNIRA_AUTH_ADMIN_MFA=enforce`) e restrição pública do console Keycloak; (7) ensaio 218/219 com backup real; (8) piloto de roteamento; (9) decidir destino de `service.request_external` e tabelas migration 000153 sem uso; (10) definir arquivo do host em `COMPOSE_FILE` antes de qualquer implantação. Nenhum item foi executado como ação de produção.
- **Novos itens do dono desta rodada:** (a) confirmar a imagem WAHA em produção (`gows-2026.8.2` é recusada pelo WhatsApp) e autorizar a troca em homologação; (b) pedir ao time do CRM a documentação do corpo de `POST /api/support/tickets/{id}/timeline`; (c) decidir se um contato com vínculos pode ser atendido para uma empresa fora deles (hoje recusado); (d) decidir o desligamento do inbox legado (`OMNIRA_HUB_LEGACY_INBOX_ENABLED=false`) em homologação depois de ver a métrica e os grants marcados.

## Pendências

- **Dono:** ver a lista única em “Retomada — leia primeiro”.
- Desempenho aberto (medido, não corrigido): sessões de serviço vistas pelo delegado custam ~5 ms/linha (`service_conversation_visible`, 000154); lista de 50 ok (281 ms), contagem total 12–14 s (nenhuma rota faz).
- Remoção final do inbox legado do Hub e da autorização Go duplicada (`queueAllowed`) depende do item (1) do dono.
- Escopo restante: gates bloqueados, auditoria manual remanescente e remoção do inbox legado do Hub após decisões do dono. Matriz/benchmark em `docs/product/FEATURE-MATRIX.md`.
- Chave de criptografia do Compose lab no histórico (plano em `DEPLOYMENT-NGINX.md` §8; produção a recusa por SHA-256): rotação só com plano de recriptografia e ordem do dono.
- Publicar a branch só após revisão de segredos e com destino autorizado pelo dono.
- **Homologação operacional (2026-12-10):** ver `docs/product/COPILOT-HOMOLOGATION.md` §15. hml simulado no ar (stack do harness, acesso em `/data/cafegpt/omnira-hml/lab-sim/access.txt`); hml real só com credenciais. R9 = defeito de produto, só `/crm/companies` corrigida (outras rotas listadas, não alteradas); CJ27 = causa não provada, correções propostas não aplicadas; implantar migration 239 só com o script de backup novo (poda desligada).
- **Estabilização operacional pré-piloto (2026-12-11):** `docs/product/COPILOT-HOMOLOGATION.md` §16. Branch `fix/omnira-operational-readiness` (base `c3c4d79a`). R9 corrigido em todas as rotas HTTP de chamada externa (contrato A curta → B sem conexão → C curta; escritas externas gravam o resultado em sessão de sistema do tenant da tentativa; `tenancyadapters.ShortSession`, `ticketsapplication.SettleRunner`, variantes `...Short`); CJ27 corrigido (`evidence-cj27.md`); portão de legal hold no processo de atualização (`apps/updatectl/mediagate`, `scripts/backup-media-prereq-check.sh`); `idle_in_transaction_session_timeout=60s` só na URL da API de homologação. Não alterado: entrega de saída do worker (precisa migration+ADR), upload de anexo, `copilot_proposals`. Nada enviado, etiquetado ou implantado; integrações reais aguardam credenciais e a autorização do orçamento do Gemini.
- **Homologação com Gemini real (2026-12-11, Free Tier, dados sintéticos) — ENCERRADA:** leia `docs/product/COPILOT-HOMOLOGATION.md` §17 e **§17.8** (rodada final). Candidato congelado `2f7cd248` (+ commit de documentação): **23/23 numa só rodada** na mesma árvore (`scripts/hml-gemini-real.sh`, spec `web/e2e-copilot/hml-gemini-real.spec.ts`, assets `scripts/hml-gemini-assets.sh`), `gemini-3.5-flash-lite`. Custo: cobrado US$ 0; equivalente pago da rodada final US$ 0,057 (≈ US$ 0,0025 por EXECUÇÃO de jornada, 23 execuções; ≈ US$ 0,0023 por pergunta com modelo), acumulado < US$ 0,16. A chave do LAB é a MESMA da produção e é Free Tier; produção já mandou conteúdo real (856 chamadas pela chave da plataforma + ≈ 2 830 pela chave do próprio tenant, K3G_Grupos): NÃO use dados reais até haver projeto pago/chave PROD separada (`docs/ops/GEMINI-FREE-TIER-OCCURRENCE-2026-12-11.md`; suspensão mínima proposta e NÃO aplicada). Corrigido nesta etapa: HTTP 500 com acesso revogado em voo (agora 404 de inacessível, nada gravado nem entregue, regressão em PostgreSQL real), concisão, comparação de dBm determinística, marcadores `[[ref:…]]` de qualquer forma, guarda de chave duplicada (`aiKeyAmbiguity`). Codex: 4 rodadas só do diff pós-`47b5de25`, sem CRITICAL; residual aceito: membro direto que perde só `copilot.use` nos ms finais pode receber UMA resposta em curso. Fast-forward para `integ/omnira-copilot-ops-readiness` PREPARADO, NÃO executado; sem push/main/tag/deploy. Próximo: homologar CRM/WhatsApp reais e piloto controlado K3G. Armadilhas: o harness aceita `E2E_CRM_HOST=127.0.0.2` para duas stacks; o simulador (`fake-providers.mjs`) pode sobrar vivo (confira `ss -ltnp | grep :8443` e mate só o processo de `wt-*`); o pool de redes do Docker pode estar esgotado (`E2E_DOCKER_SUBNET`).
