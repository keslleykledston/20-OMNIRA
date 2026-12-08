# W5/W6: retirar o inbox legado do Hub em favor do Workspace único

## Estado (branch `simp/w5w6`, 2026-12-08)
- **Feito.** Passo 1: `GET /me/operations?include=waiting,limited` (`waiting` por operação delegada/limitada, projeção do Hub sob a RLS da
  pessoa e escopo de fila do contrato; `limited` = instância só pelo Hub sem `full_context`, omitida se a pessoa é membro dela; sem `include`
  a resposta é a de antes). Badge do menu, números das abas e do painel leem dali quando a rota existe (sem ela: probe do Hub, como antes).
  Passo 3 parcial: aba "Todas" e caixa agregada retiradas (`ConversationsEntry`, `HubInboxPage` só visão de uma instância, `CompanyFilter`
  removido); painel de operações recolhível (lembrado por aba do navegador, `sessionStorage`) e mostra a operação limitada (sem lista nem
  stream; abre a visão de texto).
- **Mantido (ambiguidade de negócio, passo 2).** Instância alcançada pelo Hub sem `full_context` só tem a visão de texto do Hub. Isso não é
  só legado: o painel de Acessos (`access.Service.SetAccess`, modos ler/responder) grava `can_reply` e **nunca** chaves de atendimento
  (`permissions`); só o `omnira-hubctl` grava presets (todos com `conversation.read`). Retirar a visão de texto deixaria sem atendimento
  quem foi liberado pelo painel. Ficam: `HubInboxPage` (uma instância), `HubInboxList/HubItemView/HubInboxToolbar/HubContextPane/
  HubOpenTabs/TransferDialog`, `useHubEvents`, `lib/hubTabs.ts`, `hubWriteAPI` e no Go `GET /hubs/{h}/inbox` (`ListInbox`,
  `companiesOf`), as rotas de item, `media_http` (anexos/canal) e `events.go`. Caminho para fechar (decisão do dono): o painel passa a
  gravar presets (ler → `leitura`, responder → `atendimento`, dentro do teto do contrato) + backfill dos grants vivos sem chaves;
  depois disso os passos 3–5 abaixo removem o resto.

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
2. Instâncias sem `full_context`: contar grants ativos sem `conversation.read` em produção exige acesso de leitura à produção (pedir ao
   dono). Na branch: o Workspace passa a tratar essa instância como operação com acesso limitado, ou o preset é migrado.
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
