# Handoff — simplificação e recuperação do produto

Atualizado 2026-12-08. Claude Code assumiu do Codex em 2026-12-07. Decisões, domínio e prioridades: [product/PRODUCT-RECOVERY.md](product/PRODUCT-RECOVERY.md).
Matriz/achados: [product/FEATURE-MATRIX.md](product/FEATURE-MATRIX.md). Benchmark: [product/MARKET-BENCHMARK.md](product/MARKET-BENCHMARK.md). Grupos: [adr/0061](adr/0061-groups-in-the-attendance-core.md). Versões anteriores deste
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
Na integradora, retirada do inbox legado do Hub continua dependente da prova de equivalência e decisões do dono. Estado atualizado dos gates e da revisão item 16 consta em “Retomada — leia primeiro”.

Migrations da rodada: 226 access, 227 device second factor (2FA), 228 ai-cost, 229 flow-http, 230 k3gcrm. 231–233 não usadas.

**Pedidos únicos ao dono**, sem duplicar nas seções seguintes, estão consolidados em “Retomada — leia primeiro”.

## Retomada — leia primeiro (atualizado 2026-12-08 23:21 America/Manaus)

- **Onde:** branch `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification`, HEAD inicial `5c750d3a`. Sem push, tag, merge na main, deploy ou ação em produção. Todas as fatias `simp/*` estão integradas.
- **Gate de integração:** o log `/data/cafegpt/tmp/claude-1000/s/206104445057/scratchpad/gate-final-integration2.txt` não tinha linha `INTEGRATION exit=N`. Não havia processo ativo visível; nova execução de `scripts/test-integration.sh` terminou antes dos pacotes: Docker negou `/var/run/docker.sock`. Gate BLOCKED, sem resultado de pacotes nesta retomada. A saída antiga relata 47 pacotes ok, uma correção em `ae2f9209` e instabilidade `jobsstream`; não substitui este gate final.
- **Gates executados:** `cd web && npx tsc --noEmit -p .` código 0; `npm run build` código 0 (warning de chunk >500 kB); `npx vitest run` terminou em 135 arquivos/1.463 testes, código 0, após excluir `e2e-journeys` em `web/vitest.config.ts`. Uma rodada intermediária teve 11 falhas; a repetição passou, causa não isolada. Playwright mock bloqueado por `listen EPERM 127.0.0.1:4174`. `scripts/test-migration-sequence.sh` e `docker run ... golang:1.25 go test ./...` bloqueados pelo acesso negado ao Docker socket.
- **Dependências:** symlink original `web/node_modules` apontava para si mesmo. `npm ci` falhou no instalador esbuild (`spawnSync ... EPERM`); `npm ci --ignore-scripts` instalou 383 pacotes. Depois dos comandos, diretório gerado removido e symlink rastreado restaurado. Nenhuma dependência gerada versionada.
- **Item 16 (revisão estática final):** inventário fonte de rotas literais, comparação estática com seis contratos e consumidores web, permissões, duplicações, UI/mock, migrations/legado, dependências e inconsistências documentais atualizado em `docs/product/FEATURE-MATRIX.md`. Nenhum código alterado; não rodei testes, Docker, rede ou instalação nesta rodada. Permanecem explicitamente NÃO VERIFICADOS: rotas compostas em runtime e seus consumidores externos, auditoria semântica de cada botão/página, grafo completo de dependências e uso/grants do Hub em produção. A matriz corrige o estado do antigo caminho de pedir OS externa conforme `270d53f5`; homologações WAHA/K3G reais seguem pendentes.
- **Git/commits:** alterações estão somente na worktree. Não foi possível gravar o índice/commit: `.git` comum fora da worktree está montado somente para leitura (`index.lock: Read-only file system`). Não contornar essa barreira. Nenhum commit criado nesta retomada.
- **Pedidos únicos ao dono:** (1) homologação real WAHA conforme `docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`; (2) token K3G CRM de escopo mínimo e empresa/chamado de teste para homologação; (3) executar somente-leitura `docs/ops/HUB-GRANTS-PROD-COUNT.sql` e `scripts/migration-lock-bench/prod-size-readonly.sql`; (4) decidir grants sem `conversation.read`, contratos `legacy_all`/sem filas e tetos que bloqueiam legado; (5) definir faixas privadas `OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW`/`OMNIRA_CRM_PRIVATE_ALLOW`, limite do nó HTTP, teto global e preços de modelos de IA; (6) autorizar 2FA administrativa (`OMNIRA_AUTH_ADMIN_MFA=enforce`) e restrição pública do console Keycloak; (7) ensaio 218/219 com backup real; (8) piloto de roteamento; (9) decidir destino de `service.request_external` e tabelas migration 000153 sem uso; (10) definir arquivo do host em `COMPOSE_FILE` antes de qualquer implantação. Nenhum item foi executado como ação de produção.
- **Próximos passos:** reexecutar gates Docker numa sessão com daemon acessível; repetir Vitest para confirmar estabilidade; rodar Playwright mock num ambiente que permita bind local; revisar manualmente rotas/consumidores, permissões e botões restantes; manter remoção do inbox Hub condicionada às decisões acima. Não reiniciar jornadas já concluídas; J22 segue classe 4/erro externo 405.
- **Leitura do workflow:** `AGENTS.md` existe e foi lido. `docs/AI_WORKFLOW.md`, citado nele, não existe nesta worktree.
- **Regras que seguem valendo:** sem push/tag/merge na main/deploy/mensagem real; nunca `gofmt -w` na árvore toda, `docker buildx history`, `pkill -f` nem `scripts/e2e-inbox.sh`; commits (quando Git metadata estiver gravável) terminam com `Co-Authored-By: Codex <noreply@openai.com>` e `Claude-Session: https://claude.ai/code/session_01G65B8dDepciDMPe1kkZ5sv`; sem `git stash`; português direto com acentos.
- **Achados antigos que seguem para triagem:** log de API `conn closed` pós-resposta; confirmar se ambiente real usa WAHA `gows-2026.8.2`; porta CRM privada restrita a 443/8443; teste `TestConcurrentHeartbeatAndCheckpoints_NoSpuriousErrors` instável sob carga; teste `hub_tasks_integration_test` compara contador de fake sem incremento.

## Pendências

- **Dono:** ver a lista única em “Retomada — leia primeiro”.
- Desempenho aberto (medido, não corrigido): sessões de serviço vistas pelo delegado custam ~5 ms/linha (`service_conversation_visible`, 000154); lista de 50 ok (281 ms), contagem total 12–14 s (nenhuma rota faz).
- Remoção final do inbox legado do Hub e da autorização Go duplicada (`queueAllowed`) depende do item (1) do dono.
- Escopo restante: gates bloqueados, auditoria manual remanescente e remoção do inbox legado do Hub após decisões do dono. Matriz/benchmark em `docs/product/FEATURE-MATRIX.md`.
- Chave de criptografia do Compose lab no histórico (plano em `DEPLOYMENT-NGINX.md` §8; produção a recusa por SHA-256): rotação só com plano de recriptografia e ordem do dono.
- Publicar a branch só após revisão de segredos e com destino autorizado pelo dono.
