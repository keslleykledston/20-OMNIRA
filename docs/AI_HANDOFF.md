# Handoff — simplificação e recuperação do produto

Atualizado 2026-12-08 (Claude Code assumiu do Codex em 2026-12-07). Decisões, domínio, matriz e plano: [product/PRODUCT-RECOVERY.md](product/PRODUCT-RECOVERY.md). Benchmark: [product/MARKET-BENCHMARK.md](product/MARKET-BENCHMARK.md). Handoffs anteriores no histórico Git.

## Onde está

- Branch integradora `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification` (não move entre discos; commits estão no `.git` principal). `origin/main` (`a6782bf3`) mesclado em `3c49dd8d`.
- Sub-branches de fatias (worktrees em `/data/cafegpt/tmp/`): `simp/ingest`, `simp/groupconv` e `simp/group-messages` (G2, migration 000210) integradas. Integrar só após revisão e testes em Postgres real.
- Patch da tentativa revertida de grupo×ocorrência: `/data/cafegpt/tmp/omnira-208-pg.patch` (não reaplicar: vazava por RLS de INSERT e sessão delegada).
- Nada foi implantado, enviado (push), etiquetado ou executado em produção.

## Decisão

B: refatoração incremental. Grupo vira conversa `kind='group'` (não pilha paralela). Workspace único = operação `(tenant, acting)` explícita por aba sobre a API `/tenants/{t}` + `X-Omnira-Acting-As`; pilha `/hubs/{hub}/inbox` sai após paridade.

## Feito e verificado (commits locais, sem push)

- W1 `0d21fe20` `GET /me/operations`; W2 `4e84a9d9`+`6b32be88` operação por aba e troca sem reload (flag `OMNIRA_WORKSPACE_OPS_ENABLED`). Postgres real (`TestMyOperations`), Vitest, Playwright `e2e/workspace-switch.mock.spec.ts` 3/3, revisão independente Claude sem CRITICAL/HIGH.
- G0 (merge `c93b2a46`, migration 000208): `reading_state`, captura de pendentes por empresa (`group_pending_capture`, off), WAHA privado 202 para `@lid` sem número e tipo não suportado.
- G1 (merge `738a5e73`, migration 000209, ADR-0061): conversa `kind='group'`, RLS RESTRICTIVE `group.read`, Hub bloqueado, guardas de automação/envio, `POST .../groups/{id}/attendance` (flag `OMNIRA_GROUP_CONVERSATIONS_ENABLED`, off); `72e2c698`/`493ac32f` DTO e botão "Abrir/Ver atendimento".
- `6afb5813` teste instável do webhook externo corrigido. Vitest completo 1358/1358.
- Meta: mensagem de grupo (`messages[].group_id`, Groups API) agora é reconhecida e descartada com métrica `omnira_meta_group_messages_skipped_total`, em vez de virar conversa 1:1 com o participante.
- Outbox em quarentena: métrica `omnira_outbox_quarantined_total`, log com id/motivo e alerta `OutboxQuarantined` (docs/ops/HUB-ALERTS.md).
- Gate de integração completo (Postgres real) na árvore `55f0d350` (após G2): 46/47 pacotes ok; a única falha, `platformrelease/agent` TestReconcile_HeartbeatKeepsLockAliveDuringLongObservation (tempo, pacote não tocado), passa 3/3 isolada. `hub/adapters` estoura 10 min só sob carga ~40 (`TIMEOUT=40m scripts/test-integration-one.sh`).
- Revisão Codex (2026-12-08, `3c49dd8d..55f0d350`): zero CRITICAL/HIGH; 1 MEDIUM (corrida exclusão × ingestão de grupo) e 3 LOW corrigidos em `05c6eb8c`. Codex não deu resultado por item para SSE, finalize de grupo, `/me/operations`, Meta e outbox.
- G2 (merge, migration 000210): mensagens de grupos `enabled` copiadas para `messages` com autor (flag de grupo), backfill de 200, finalizar grupo sem contato, RLS em `messages`/`message_media*`/`conversation_closures`, SSE e sinal do Hub sem eventos de grupo para quem não tem `group.read`. Com a flag ligada, a aba Grupos e a visão de IA de grupo perdem a mídia das mensagens copiadas até G3.
- CRM criação automática de contato (opt-in, ADR-0018): concorrência já serializada pelo upsert do contato (provado em `TestSimultaneousFirstMessagesCreateOneCRMContact`, Postgres real); falha/timeout na criação nunca repete a criação: uma busca por telefone reconcilia, senão segue sem vínculo (métrica `omnira_crm_contact_create_total{outcome}`), sem falhar a mensagem. O CRM não expõe chave de idempotência conhecida (código-fonte do CRM indisponível aqui).
- Migrations 208→210: `scripts/test-migration-sequence.sh` PASS (baseline 000207 com dados → upgrade, backfill de `reading_state` nos 4 casos, contagens preservadas, down da 209 recusado enquanto há histórico em qualquer tabela com FK para `conversations` — guarda pelo catálogo, achado MEDIUM do Codex —, volta ao baseline com schema idêntico e dados intactos, instalação limpa).
- Revisão Codex 2ª rodada (SSE, finalize, `/me/operations`, Meta, outbox): OK; único achado (MEDIUM, down 209) corrigido.
- Testes instáveis — causa raiz e correção (item 10 do dono): heartbeat do agente de release (margem de 53 ms no lease → 600 ms; 3/3 com GOMAXPROCS=1); eventos do Hub (sleep de 900 ms supondo recheck → espera por recheck completo contado); latência da API externa (plano sem estatísticas após carga em massa → ANALYZE; p95 225 ms → 21–32 ms); FlowEditor (espera de 6 s dentro de limite de 5 s → limite alinhado no arquivo).
- G2b (merge `simp/group-send`, migration 000212): responder ao grupo pelo composer pelo pipeline do 1:1 (WAHA `@g.us`, `reply_to`, anexos), eco do WAHA sem duplicar, mensagem do celular como "device", Cloud API `422 group_send_unsupported`. Postgres real + WAHA falso (httptest); sem WAHA real. Ver ADR-0061 "G2b".
- Agentes atendem grupos (merge `simp/agent-groups`, migration 000211, ADR-0061 "Agentes"): `tenant_agent` com `group.read`, mesmo escopo de fila/setor da conversa privada; arquivo da aba Grupos sem `group.manage` limitado pelo mesmo escopo; mídia do arquivo exige o grupo da URL e esconde pendente; Hub ainda fechado (G4).
- G4 grupos pelo Hub (branch `simp/g4-hub-groups`, migration 000214, ADR-0061 "G4 — grupos pelo Hub"): `group.read` no teto do contrato E na concessão, dentro das filas do contrato; `group.manage`/`group.ai.*` nunca delegáveis; projeção, SSE do Hub e da instância com o mesmo filtro; não implantado.
- Mock Playwright: 50/50 (merge `simp/e2e-mock`): 3 mocks fora do contrato, 5 specs desatualizados por mudança intencional de UI (commits citados nos specs). Bug achado: Conversas entra em laço de requisições quando `GET /tenants` falha.
- Revisão Codex de 000211/000212 (3ª rodada): zero CRITICAL/HIGH; 2 MEDIUM tratados em `06b4b719` (eco de arquivo durante a resposta do envio duplicava → trava por conversa nos dois lados, teste falha sem ela; ordem da reversão da 000212 documentada).
- Laço de requisições em Conversas quando `GET /tenants`/`/me/hubs` falha: corrigido em `1f7f22dd` (`retryOnMount: false`; teste falha sem a correção). Vitest 1366/1366.
- Demandas no grupo (merge `simp/group-demands`, item 9, sem migration): pessoa abre protocolo numa conversa de grupo e registra/acompanha/conclui várias tarefas e casos; empresa da sessão vem do vínculo do grupo (servidor); nenhum aviso ao grupo; Hub/fluxo/sistema recusados. Postgres real (`TestAnAgentTracksSeveralDemandsInAGroupConversation` e outros). UI: seção "Grupo" e "Demandas do grupo".
- Benchmark RLS (`d8e15a43`, `OMNIRA_RLS_BENCH=1`): 2 tenants × 20 mil conversas, 290 mil mensagens. Achados: lista do inbox p50 ≈ 5–6 s (lê todas as abertas antes de ordenar; desenho anterior à branch, a confirmar contra `origin/main`); contagem de sessões de serviço 2,9 s sob RLS contra 1 ms sem (guarda da 000209 avalia permissão antes do teste barato). Correção e baseline em andamento (`simp/rls-perf`).
- Revisão Codex das demandas: 2 MEDIUM corrigidos em `5a66d698` (empresa vinculada ao grupo prevalece; tarefa só pela ocorrência de grupo recusa contato; teste falha sem a correção).
- Desempenho RLS (merge `simp/rls-perf`, migration 000213, `docs/perf/RLS-BENCHMARK.md`): contagem de sessões de serviço 3425 ms → 50 ms (origin/main 49 ms) com `service_sessions.in_group_conversation` e `group_conversation_readable` em PL/pgSQL; lista do inbox com JIT desligado na transação: supervisor p50 ≈ 0,8 s (antes 4,7–5,9 s; origin/main 0,98–2,1 s). Codex: sem CRITICAL/HIGH/MEDIUM; LOW coberto por teste. Busca ILIKE (≈ 0,6 s) e o desenho da lista (lê todas as abertas) são anteriores à branch: proposta no documento.
- **Gate na árvore final `832f3e98` (2026-12-08):** integração completa em Postgres real 47/47; `scripts/test-migration-sequence.sh` 000207→000213 PASS; tsc limpo; Vitest 1370/1370; Playwright mock 50/50. Testes escritos antes da 000211 que supunham `tenant_agent` sem `group.read` foram ajustados para um papel próprio sem `group.*` e ganharam o caso positivo do agente.
- G3 parcial (merge `simp/g3-consolidate` + `b8536b22`): mídia e análise de imagem de mensagem de grupo em atendimento têm uma cópia só (a do inbox); aba Grupos e observador leem essa cópia; análise de imagem de grupo exige o consentimento do grupo (antes o do 1:1 bastava). Parar de gravar `wa_group_messages` para grupo ligado (passo 2 da ADR) adiado para G3b: 6 tabelas têm FK para ela e o evento de IA de grupo nasce dela. Codex: 1 MEDIUM (id do provedor repetido entre grupos da mesma linha) corrigido com teste que falha sem a correção.
- **Gate na árvore `b8536b22`:** integração completa 47/47.

- W3/W4 Workspace unificado (branch `simp/workspace-w3`, item 8 do dono, PRODUCT-RECOVERY §5.1): painel de operações na tela Conversas (não é workspace novo), fan-out no cliente pela rota existente com o acting de cada operação, streams existentes por operação (até 3) + poll 30 s, troca pelo mecanismo W2 com `?hub=` para membro+delegado do mesmo tenant. Flag `OMNIRA_WORKSPACE_OPS_ENABLED` (off = tela de hoje). Postgres real (fan-out, revogação), Vitest (corridas), Playwright mock 53/53. Sem endpoint novo.
- W3/W4 (merge `simp/workspace-w3` + `5491e596`, item 8): com `OMNIRA_WORKSPACE_OPS_ENABLED` e 2+ operações, painel de operações (uma seção por operação, contagem de espera, erro próprio, lista expansível) no lugar das abas em telas largas; fan-out no navegador pelas rotas existentes, uma operação por requisição/SSE (até 3 streams extras, resto por polling de 30 s); troca sem reload pelo mecanismo W2. Sem terceiro Workspace; pilha do Hub intacta (W5/W6). Codex: 1 MEDIUM (operação revogada ainda mostrava conversas em cache) e 1 LOW corrigidos com teste. Postgres real + Vitest 1381/1381 + Playwright mock 53/53. Pendente: confirmação do dono sobre a mudança em `docs/ux/HUB-LAYOUT-CONTRACT.md`; a 1440 px o painel de 248 px aperta a coluna de detalhes.
- **Gate na árvore `5491e596`:** integração completa 47/47.
- G4 (merge `simp/g4-hub-groups`, migration 000214, ADR-0061 "G4"): agente de Hub atende conversa de grupo só com `group.read` no teto do contrato E no grant vivo, dentro das filas do contrato (`service_scope.queue_ids`); fechado por padrão (nenhum contrato/grant existente ganha grupo; nenhum preset inclui `group.read`); `group.manage`/`group.ai.*` nunca delegáveis (hubctl recusa); responder, demandas e finalizar (com a chave de finalizar no contrato e no grant) pelo caminho humano do Hub; SSE do Hub e do tenant revalidam por ciclo. Codex: nenhum achado. Revisão Claude: 2 LOW corrigidos; abertos 1 MEDIUM (custo por linha agindo pelo Hub não medido) e 2 LOW (recibos de comando de sessão de grupo fora das filas legíveis pelo delegado, como já ocorre no privado; linha `wa_groups` inteira legível).
- **Gate na árvore `5a45193f`:** sequência de migrations 000207→000214 PASS; integração 47/47; tsc limpo; Playwright mock 53/53; Vitest 1380/1381 numa rodada (falha intermitente em `AdminConsole.test.tsx` "front door … Plataforma": 17/17 isolado 3×, suite completa passou em 7 de 8 rodadas, não reproduzida; hipótese não verificada: espera padrão de 1 s do Testing Library sob carga ~20–40 do host; não corrigida, porque aumentar timeout sem causa provada está proibido).

### Perguntas ao dono (G4)
1. Delegado pode concluir demanda (tarefa)? Hoje o banco (000152) só deixa membro ativo concluir tarefa, também no privado; ficou fechado.
2. Contrato sem lista de filas + `group.read` cobre todos os grupos da empresa? Hoje sim, como na conversa privada.
3. Nome do autor (participante) de mensagens de grupo deve aparecer para o delegado? Hoje pode vir vazio; não foi aberto.
4. Confirmar a alteração em `docs/ux/HUB-LAYOUT-CONTRACT.md` (painel de operações da W3).

## Pendências e riscos conhecidos

- Chave de criptografia do Compose lab exposta no histórico: rotação exige plano de recriptografia; não rotacionar produção sem ordem.
- Perdas silenciosas restantes: Meta ignora location/contacts/reactions com 200; lote Meta com vários números atribuído ao primeiro.
- Jornadas E2E reais (telefone, WAHA, ERP) não executadas; IXC sem validação real.

## Próximo passo executável

1. Validar com WAHA real num grupo de homologação (id do eco, `reply_to` em mídia, acks, envio pelo composer) — exige o dono e um ambiente de teste.
2. G3b: mover as FKs de `wa_group_messages` (jobs de inteligência, tópicos, sugestões do observador, mídia/análise de grupo, lotes de arquivo) para `messages` com script de contagem, e só então parar a dupla gravação.
3. W5/W6 retirada da pilha `/hubs/{hub}/inbox` (W3/W4 feitos sem `/me/inbox` nem SSE por usuário); G4 feito na branch `simp/g4-hub-groups` (falta merge).
4. Escopo original restante: autenticação, onboarding, automações, admin SaaS, instalação/atualização/recuperação.
5. Publicar a branch só com revisão de segredos e destino autorizado pelo dono.
