# W5/W6: retirar o inbox legado do Hub em favor do Workspace único

## Estado (branch `simp/w5w6`, 2026-12-08)
- **Feito.** Passo 1: `GET /me/operations?include=waiting,limited` (`waiting` por operação delegada/limitada, projeção do Hub sob a RLS da
  pessoa e escopo de fila do contrato; `limited` = instância só pelo Hub sem `full_context`, omitida se a pessoa é membro dela; sem `include`
  a resposta é a de antes). Badge do menu, números das abas e do painel leem dali quando a rota existe (sem ela: probe do Hub, como antes).
  Passo 3 parcial: aba "Todas" e caixa agregada retiradas (`ConversationsEntry`, `HubInboxPage` só visão de uma instância, `CompanyFilter`
  removido); painel de operações recolhível (lembrado por aba do navegador, `sessionStorage`) e mostra a operação limitada (sem lista nem
  stream; abre a visão de texto).
- **Passo 2 (branch `simp/access-perms`, migration 000226, decisão do dono 2026-12-08).** O painel de Acessos grava chaves: "Só leitura" →
  preset `leitura`, "Ler e responder" → `atendimento` + `conversation.transfer` (semântica do legado; preset do hubctl inalterado), sempre ∩ teto do contrato (`provisioning.PanelModePresets`, `GrantSpec.ServingMode`;
  convite aplicado no 1º acesso idem). A 000226 dá às concessões vivas SEM chave exatamente o que o inbox legado já dava (tabela abaixo),
  dentro do teto, e as marca para revisão (`serving_review_pending` + `serving_review_withheld`, visíveis na matriz; "Manter como está" auditado ou
  "Liberar o modo completo"). Equivalência provada em Postgres real (seção "Passo 2: equivalência"). O inbox legado **continua** (outra fatia
  mexe no `ConversationsEntry`); ver "O que falta para remover o legado".

## Passo 2: o que o inbox legado realmente dava (concessão sem chaves)
Legado = `GET /hubs/{h}/inbox*`: lista `hub_inbox_items` (RLS `hub_reach`: concessão viva + contrato vivo + filas do contrato), abre e escreve
por `ResolveHubAccess`/`replying` (concessão + contrato + `queueAllowed` + `can_reply`). Nenhuma chave é olhada, exceto `group.read` e
`conversation.finalize` (via `delegated_permissions` = concessão ∩ teto).

| Capacidade | ler (`can_reply=false`) | responder (`can_reply=true`) | Workspace exige |
|---|---|---|---|
| Lista e abrir (privadas, filas do contrato) | sim | sim | `conversation.read` |
| Texto das mensagens (sem nota privada) | sim | sim | `conversation.read` |
| Nome do cliente | nome projetado (`customer_name`) | idem | `contact.read` (nome, telefone, ficha); sem ela o nome vem vazio |
| Anexos recebidos | não ("não exibido no Hub") | não | `media.read` |
| Ficha do contato / CRM / notas | não | não | `contact.read` / `account.read` / `contact.note` |
| Grupos de WhatsApp | só com `group.read` (concessão ∩ teto) | idem | `conversation.read` + `group.read` |
| Assumir, responder texto, enviar anexo | não | sim | `conversation.claim`, `conversation.reply` (+ `can_reply`) |
| Transferir a colega / devolver à fila | não | sim (quem detém) | `conversation.transfer` / `conversation.claim` (+ `can_reply`) |
| Finalizar | só com `conversation.finalize` | idem | `conversation.finalize` (+ `can_reply`) |
| Contato declarado interno | nunca (o projetor não projeta) | nunca | nunca (ver correção abaixo) |
| Filas | `all`/`legacy_all` = todas e sem fila; `listed` = só elas; `none` = nada | idem | idem (mesmas funções SQL) |

- Combinações: contrato inativo/vencido, concessão revogada/vencida, empresa ou hub suspensos = nada nos dois caminhos. O teto do contrato não
  limitava o legado (só `group.read`/`finalize`); no Workspace limita tudo (concessão ∩ teto).
- Concessões personalizadas (hubctl `serving grant --preset/--keys`): a 000226 não muda as chaves; se faltar `conversation.read`, só marca.
- **Backfill (equivalente provado):** ler → `{conversation.read}`; responder → `{conversation.read, conversation.claim, conversation.reply,
  conversation.transfer}`; ∩ teto; invariantes do `SetServing` (sem leitura → nada; sem assumir → sem responder/transferir). Retido e marcado:
  `media.read`, `contact.read` (recursos novos) e o que o teto não tem. Nada de membership, chave administrativa ou `legacy_all` novo.
- **Correção junto (000226):** o Workspace escondia conversas de contato interno lendo `contacts.kind` sob a RLS de quem pede; delegado sem chave
  de contato (exatamente o "ler" do backfill) não lê contatos e via essas conversas (lista, abrir, mensagens, stream). Agora os ids vêm de
  `tenant_internal_contact_ids(tenant)` (SECURITY DEFINER; só responde a quem age na empresa, é membro dela ou sistema).

## Passo 2: equivalência (Postgres real)
`internal/hub/adapters/legacy_transition_integration_test.go` (Workspace real, handlers reais, RLS, papel `omnira_app`):
- **Atende o que o legado atendia:** concessão "ler" migrada → operação aparece em `/me/operations`, lista, abre, mensagens; assumir, responder,
  anexo e ficha = 403. "responder" migrada → assume (200), responde (202), lista colegas e transfere (200); anexo recebido, ficha e finalizar = 403
  (o legado também não dava). Reexecutar o backfill = 0/0 (idempotente).
- **Não vê o que não deve:** empresa B (outro tenant, teto vazio) = nada e 404; fila fora do contrato `listed` = fora da lista; contrato `none` =
  nada; concessão revogada = 404; concessão vencida/revogada não é tocada pelo backfill; contato interno = fora da lista/abrir/mensagens para o
  delegado sem chave de contato (vermelho antes da correção: 4 asserções).
- `access_modes_integration_test.go`: modos gravam `leitura`/`atendimento`+transfer ∩ teto; escolha explícita igual às chaves do backfill sobrevive ao down (painel e "Manter"), concessão intocada volta a `{}`; arquivo e mensagens de contato interno = 404 mesmo com `media.read`; responder preserva chaves do hubctl, ler corta para leitura;
  renovar após revogar começa do preset; teto de B só com `conversation.read` → só essa chave e `ceiling_missing` no overview; "Manter" auditado,
  agente comum = 404; escolher modo responde à revisão.
- `scripts/test-migration-sequence.sh`: 000226 sobre dados (responder com teto amplo → 4 chaves legadas; ler com teto vazio → nada; ambos marcados);
  down devolve `'{}'`.
- Limite: provado em Postgres + HTTP de handler; nenhum E2E de navegador nem dado de produção (rodar a contagem antes).

## O que falta para remover o legado
1. Rodar `docs/ops/HUB-GRANTS-PROD-COUNT.sql` em produção (só leitura) e decidir os contratos cujo teto não tem `conversation.read`: para eles o
   backfill não dá nada e só o legado atende (subir o teto é `hubctl serving ceiling`, decisão de plataforma). Pendência do dono.
2. Aplicar a 000226; administradores respondem às revisões (ou não: o acesso mínimo já funciona no Workspace).
3. `hubctl grant add` ainda cria concessão sem chave (completar com `serving grant --preset`); remover o legado sem isso deixa quem foi
   liberado só pelo hubctl sem atendimento.
4. Grant só com `conversation.read` vê a lista com nome vazio (o legado mostrava o nome projetado): aceitar, ou o admin libera `contact.read`.
5. Passos 3–5 abaixo (front, Go, contador).

## Todas as operações (branch `simp/aggregate`, 2026-12-08)
- **Pedido do dono:** um agente que atende várias operações (ex.: dez provedores) vê numa lista só o que aguarda em todas, com rótulo da operação.
- **Decisão (a mais simples correta):** fan-out no **cliente**, que já era o contrato provado em W3/W4 (`workspace_fanout_integration_test`).
  `/inbox?visao=todas` (entrada "Todas as operações" no painel recolhível; aba "Todas" no celular) lê `/me/operations` e chama a **lista
  existente** de cada operação não limitada com o `X-Omnira-Acting-As` dela (`lib/workspaceAggregate.ts`), 50 por operação, e junta: quem
  espera há mais tempo primeiro, depois atividade recente; mesma conversa por duas operações (membro + delegado) aparece uma vez, na primeira.
  Sem endpoint nem migration nova; cada requisição é uma sessão de tenant (middleware + RLS + escopo de filas do contrato). Cache sob o prefixo
  da operação: o stream do painel atualiza e a perda de acesso apaga. Abrir uma linha = `openOperation` (troca W2, sem reload).
- **Filtros = filtros de visão da lista (nunca autorização):** operação (cliente), aguardando/em andamento (`waiting`), privadas/grupos
  (`conversation_kind=private|group`), agente (`assigned=me|none|<uuid>`), fila (`queue=mine` em todas; fila específica só com uma operação
  escolhida, pois filas são por operação), busca `q` (contato ou nome do grupo). Novos no servidor: `assigned=none|<uuid>`,
  `conversation_kind=private` e `queue_name`/`assigned_to_name` nas linhas da lista (OpenAPI atualizado).
- **Limites conhecidos:** primeira página (50) por operação; quando há mais, a tela diz em qual e leva à operação. Operação limitada (só texto
  pelo Hub) fica fora da lista, com link e contagem. Sem SSE agregado próprio (usa os streams do painel, até 3, + poll de 30 s).
- **Provas:** `internal/hub/adapters/workspace_aggregate_integration_test.go` (Postgres real: membro B, delegado A `listed` q1, C `none`,
  grant e membership revogados; todos os filtros; escrita fora do escopo negada); `internal/inbox/adapters/aggregate_filters_test.go`;
  Vitest `workspaceAggregate.test.tsx`; Playwright mock `workspace-ops.mock.spec.ts` (desktop e celular).
- **Custo medido** (`TestWorkspaceAggregateTenOperationsCost`, OMNIRA_RLS_BENCH=1; 10 operações = 5 próprias + 5 pelo Hub, 2000 conversas
  abertas cada; host com load 90–180 durante a medição): `/me/operations` p50 ≈ 114–126 ms; lista mais lenta p50 ≈ 105–133 ms
  (`waiting=true` e sem filtro), 559 ms com `conversation_kind=private&assigned=none`; soma sequencial das 10 listas p50 ≈ 0,76 s (1,84 s no
  filtro combinado). O navegador faz as 10 em paralelo. Medir de novo com o host ocioso antes de tirar conclusão do filtro combinado.

Levantamento somente-leitura em `b66dc376` (2026-12-08). Linhas de arquivo valem para esse commit.

## Premissas corrigidas
- Não existe rota web `/hubs/{hub}/inbox`. O legado no front é `HubInboxPage`, embutido por `ConversationsEntry.tsx` em três casos:
  um hub só sem abas (L188), aba "Todas" (L229) e instância alcançada só pelo Hub sem `full_context` (L234-244). No Go:
  `/api/v1/hubs/{hub_id}/inbox*` e `/events` (`httpserver/server.go:544-558`).
- O Workspace ainda usa `GET /hubs/{id}/inbox` (`include=company_counts`) para abas/badges (`ConversationsEntry.tsx:66-75`) e o contador
  do menu (`useHubWaiting.ts:29` → `Sidebar.tsx:40`). Essa rota só sai depois de um substituto.

## Paridade
| Capacidade | Paridade | Falta |
|---|---|---|
| Lista de conversas | sim | "Todas as operações" (fan-out no cliente, `simp/aggregate`) |
| Grupos, mensagens, envio, histórico, transferir, finalizar, demandas/tarefas, CRM/chamados, autorização delegada, mobile | sim | — |
| Mídia | Workspace melhor | — |
| Filtros | sim | operação, fila, agente, grupo/privada, aguardando no agregado |
| Operações | parcial | instância sem `full_context` não aparece em `/me/operations` (`operations.go:52`); só o legado a atende |
| Contadores | parcial | badge do menu e das abas vem do probe do Hub |
| Busca | sim | `q` em "Todas as operações" (por operação, primeira página) |
| SSE | parcial | sinal único de várias instâncias (só serve ao agregado) |
| Atalhos | parcial | "atendimentos abertos como abas" (`HubOpenTabs`) |

Decisão técnica (dono aprovou um Workspace com painel de operações recolhível): o painel de operações substitui o agregado "Todas" (o que
espera, por operação; a lista agregada voltou sem o Hub, ver "Todas as operações" acima). Abas de atendimentos abertos não migram agora (DEFER; reabrir se o uso real pedir).

## Endpoints
- Só do legado (removíveis): `GET /hubs/{h}/inbox/{item}`, `POST …/claim`, `POST …/messages`, `GET …/channel`, `POST|DELETE …/attachments`,
  `GET …/transfer-candidates`, `POST …/transfer`, `GET /hubs/{h}/events`.
- Ficam: `GET /hubs/{h}/inbox` (até o substituto do contador), `/hubs`, `/me/operations`, `/hubs/{h}/serve/{t}/…/media`, canais, console.
- Ficam no Go: `internal/hub/replying`, `hub_inbox_items` e `DelegatedWrites` (o Workspace delegado escreve por eles).

## Autorização duplicada
`queueAllowed` (`hub/application/authorization.go:141`) é chamado por `ResolveHubAccess`, que o Workspace também usa
(`replying/service.go:105` via `DelegatedWrites`). Tirar o legado não elimina essa duplicação: é um passo separado (passo 8).

## Plano (passos pequenos, reversíveis pelo Git)
1. Contador por operação servido por `/me/operations` (aditivo, teste A/B em Postgres real); `useHubWaiting` e as abas leem dali.
2. Instâncias sem `full_context`: FEITO na branch (`simp/access-perms`, 000226; ver "Passo 2"). Falta a contagem em produção
   (`docs/ops/HUB-GRANTS-PROD-COUNT.sql`) e as decisões de teto.
3. Front: `ConversationsEntry` deixa de renderizar `HubInboxPage`; remove `HubInboxPage`, `components/hub/{HubInboxList,HubItemView,
   HubInboxToolbar,HubContextPane,HubOpenTabs,CompanyFilter,TransferDialog}`, `useHubEvents`, `lib/hubTabs.ts`, `hubWriteAPI`; limpa
   `sessionStorage omnira.hub.tabs.*` e o cache `['hub-inbox', …]`; testes: saem `HubInboxPage`, `HubLayoutContract`, `HubContextPane`,
   `HubItemMedia`, `useHubEvents`; reescrever `ConversationsTabs`, `SidebarWaitingBadge`, `SessionEnd`, `e2e/hub.mock.spec.ts` (migrar
   L136 e L228), `e2e-real/hub.real.spec.ts`.
4. Go: desmontar `server.go:544,548-558`, handlers, `media_http.go:103-156`, `events.go`, testes `inbox_segments_`, `http_`, `events_`,
   `hub_load_`, `reply_race_` (ler `reply_`, `transfer_`, `rls_`, `admin_` antes: podem cobrir `replying`); OpenAPI. Gate completo.
5. Depois do passo 1 estável: remover `GET /hubs/{h}/inbox` (`ListInbox`, `companiesOf`) e os mocks nos specs.
6. (ADR à parte) `DelegatedWrites` confiando só em `lock_served_tenant` + RLS + `delegationHolds`, sem `queueAllowed`.

Links ativos (`/inbox?instancia=`, `/inbox?…&hub=`, `/inbox?conversation_id=`) já caem no Workspace; `/hub` → `/inbox` fica. O Go não gera
link de UI para o inbox do Hub (grep em `internal/`).
