# Handoff — simplificação e recuperação do produto

Atualizado 2026-12-08. Claude Code assumiu do Codex em 2026-12-07. Decisões, domínio, matriz e plano: [product/PRODUCT-RECOVERY.md](product/PRODUCT-RECOVERY.md).
Benchmark: [product/MARKET-BENCHMARK.md](product/MARKET-BENCHMARK.md). Grupos: [adr/0061](adr/0061-groups-in-the-attendance-core.md). Versões anteriores deste
arquivo estão no histórico Git (mais detalhe por fatia).

## Onde está

- Branch integradora `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification` (commits no `.git` principal).
  Fatias em `simp/*` (worktrees `/data/cafegpt/tmp/wt-simp-*`), integradas por merge `--no-ff` após revisão Codex e testes em Postgres real.
- Nada implantado, enviado (push), etiquetado, mesclado na main ou executado em produção. Flags novas desligadas por padrão.
- **Último gate (árvore `ab40a4cf`):** `scripts/test-migration-sequence.sh` 000207→000225 PASS (upgrade com dados, downs guardados, instalação
  limpa); `scripts/test-integration.sh` 49/49; tsc limpo; Vitest 1433/1433; Playwright mock 58/58. A 000220 não existe (reservada, não usada).

## Feito (resumo por fatia; detalhe no ADR/docs citados)

| Fatia | Migrations | Onde ler |
|---|---|---|
| Ingestão (pending/enabled/excluded), grupo = conversa, mensagens de grupo no inbox, envio ao grupo (WAHA; Meta 422) | 208–210, 212 | ADR-0061 G0–G2b |
| `tenant_agent` com `group.read` (decisão do dono) | 211 | ADR-0061 "Agentes" |
| Demandas no grupo (várias por grupo, manuais) | — | ADR-0061 "Demandas" |
| Custo RLS (sessões 3,4 s → 50 ms; JIT off na lista) | 213 | `perf/RLS-BENCHMARK.md` |
| Grupos pelo Hub (`group.read` no contrato E no grant) | 214 | ADR-0061 G4 |
| Recibos de comando só do que o delegado vê; projeção de `wa_groups`; escopo de filas explícito `all`/`listed`/`none` (`legacy_all` marcado para revisão) | 215–216 | ADR-0061 "Escopo do Hub"; `ops/HUB-OPERATOR-GUIDE.md` |
| Delegado do Hub conclui tarefas no escopo; autor de mensagem de grupo para o delegado (telefone mascarado) | 217–218 | ADR-0061 "Tarefas e autor" |
| G3b: mensagem de grupo em atendimento só em `messages`; `wa_group_messages` = captura; view `group_message_log`; ids externos estáveis; "Apagar histórico" por marca | 219 | ADR-0061 G3b |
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

Revisão Codex em todas as fatias; nenhum CRITICAL/HIGH aberto. Riscos aceitos e documentados: índice da 000218 e locks da 000219 bloqueiam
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
Pendente na integradora: retirar o inbox legado do Hub só depois da prova de equivalência e das decisões do dono abaixo; gate final completo (`scripts/test-integration.sh`, Vitest, Playwright mock, `scripts/e2e-journeys.sh`) na árvore final; revisão item 16 (matriz e benchmark).

Migrations da rodada: 226 access, 227 device second factor (2FA), 228 ai-cost, 229 flow-http, 230 k3gcrm. 231–233 não usadas.

**Dono (decisões e autorizações):** limite global e preços de modelos de IA; faixas privadas por empresa (`OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW`, `OMNIRA_CRM_PRIVATE_ALLOW`) e limite do nó HTTP; homologação K3G CRM (token de teste com escopo mínimo, empresa/chamado de teste); pedido único WAHA (doc `GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`); rodar `docs/ops/HUB-GRANTS-PROD-COUNT.sql` e `scripts/migration-lock-bench/prod-size-readonly.sql` em produção (somente leitura); ensaio de 218/219 com backup real; piloto do roteamento; ligar `OMNIRA_AUTH_ADMIN_MFA=enforce` e restringir o console do Keycloak (só com autorização); contratos do Hub criados sem filas não cobrem nenhuma; destino de `service.request_external` e tabelas 000153 sem uso.

## Retomada — leia primeiro (atualizado 2026-12-09 22:50)

- **Onde:** branch `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification` (se `/tmp` sumir, o branch está no repositório principal). Sem push, sem tag, sem deploy, produção intocada. Todas as fatias `simp/*` estão mescladas (worktrees `/data/cafegpt/tmp/wt-simp-*` podem ser removidas depois).
- **Último commit relevante:** `ae2f9209` (filtro "sem responsável" respeita controle externo, ADR-0048). Gate de integração rodou na árvore final: 47 pacotes ok; 2 falhas, uma corrigida em `ae2f9209` (regressão minha), outra instável sob carga (`jobsstream`, passa sozinha).
- **Gate final EM ANDAMENTO:** `scripts/test-integration.sh` relançado no commit `ae2f9209`; saída em `/data/cafegpt/tmp/claude-1000/s/206104445057/scratchpad/gate-final-integration2.txt` (última linha `INTEGRATION exit=N`). Se esse arquivo não existir ou não tiver a última linha, rode de novo (sem argumentos; nunca `scripts/e2e-inbox.sh`).
- **Falta do gate:** `tsc` (`cd web && npx tsc --noEmit`), Vitest, Playwright mock, `scripts/test-migration-sequence.sh` (último PASS 207→230 antes do merge de compose-prod; refazer), `scripts/e2e-journeys.sh` na árvore final.
- **Falta da missão:** item 16 (matriz de funcionalidades + benchmark de concorrentes; achar UIs falsas, endpoints órfãos, botões mortos, APIs duplicadas, permissões contraditórias, docs inconsistentes; prioridade: o que bloqueia a operação diária da K3G); atualizar `docs/product/PRODUCT-RECOVERY.md` e a memória do projeto; consolidar a lista de pedidos ao dono; retirar o inbox legado do Hub só depois das decisões do dono (Acessos).
- **Codex:** disponível nesta sessão via `subagent_type codex:codex-rescue` (somente leitura; espere com `scratchpad/waitcodex.sh <job> <dir-do-registro>`). O dono pediu "prossiga com o codex … médio" (provável: revisão Codex com esforço médio da árvore integrada); a interpretação não foi confirmada — a chamada ao companion foi interrompida pelo usuário. Se não houver Codex: registrar `CODEX_PLUGIN_NOT_EXECUTED`, não declarar "zero HIGH".
- **Regras que seguem valendo:** sem push/tag/merge na main/deploy/mensagem a cliente real; nunca `gofmt -w` na árvore toda (há arquivos antigos fora do gofmt); nunca `docker buildx history`; nunca `pkill -f`; commits terminam com Co-Authored-By + Claude-Session; subagentes não usam `git stash`; português com acentos, modo direto.
- **Achados abertos fora das fatias:** log da API "erro pós-resposta ao commitar sessão: conn closed" (provável cancelamento de SSE, não investigado); WAHA `gows-2026.8.2` recusado pelo WhatsApp (405) — ver se produção usa a mesma tag; porta do CRM restrita a 443/8443 também para destino privado; `TestConcurrentHeartbeatAndCheckpoints_NoSpuriousErrors` (agent) instável sob carga; `hub_tasks_integration_test` compara contador do fake que nada incrementa desde a remoção do pedido de OS.

## Pendências

- **Dono:** (1) instâncias atendidas pelo Hub sem `conversation.read` (liberadas pela tela de Acessos, que grava só `can_reply`) ainda usam a
  visão de texto legada; retirar exige dar presets `leitura`/`atendimento` a grants existentes, o que amplia acesso — decidir. (2) Revisar
  contratos marcados `legacy_all`. (3) Homologação WAHA (pedido único no doc). (4) 2FA para administradores e bloquear console do Keycloak no
  nginx público (configuração em produção). (5) Leitura em produção para contar grants sem `conversation.read`.
- Desempenho aberto (medido, não corrigido): sessões de serviço vistas pelo delegado custam ~5 ms/linha (`service_conversation_visible`, 000154); lista de 50 ok (281 ms), contagem total 12–14 s (nenhuma rota faz).
- Remoção final do inbox legado do Hub e da autorização Go duplicada (`queueAllowed`) depende do item (1) do dono.
- Escopo restante da missão: ver "Rodada 2" acima. `docker-compose.prod.yml` (mock) foi removido: um compose e um `.env` por ambiente, `scripts/production-preflight.sh`; `docs/architecture/DEPLOYMENT-NGINX.md` §5.1 (arquivo do host em `COMPOSE_FILE`) pendente do dono antes de qualquer deploy desta branch. Falta: gate final, matriz/benchmark (item 16), remoção do inbox legado do Hub após decisões do dono.
- Chave de criptografia do Compose lab no histórico (plano em `DEPLOYMENT-NGINX.md` §8; produção a recusa por SHA-256): rotação só com plano de recriptografia e ordem do dono.
- Publicar a branch só após revisão de segredos e com destino autorizado pelo dono.
