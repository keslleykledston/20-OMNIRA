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
| Lista de conversas | parcial | visão agregada de várias instâncias ("Todas") |
| Grupos, mensagens, envio, histórico, transferir, finalizar, demandas/tarefas, CRM/chamados, autorização delegada, mobile | sim | — |
| Mídia | Workspace melhor | — |
| Filtros | parcial | filtro por empresa só no agregado |
| Operações | parcial | instância sem `full_context` não aparece em `/me/operations` (`operations.go:52`); só o legado a atende |
| Contadores | parcial | badge do menu e das abas vem do probe do Hub |
| Busca | parcial | busca agregada (fora do escopo §5.1) |
| SSE | parcial | sinal único de várias instâncias (só serve ao agregado) |
| Atalhos | parcial | "atendimentos abertos como abas" (`HubOpenTabs`) |

Decisão técnica (dono aprovou um Workspace com painel de operações recolhível): o painel de operações substitui o agregado "Todas" (o que
espera, por operação). Busca agregada e abas de atendimentos abertos não migram agora (DEFER; reabrir se o uso real pedir).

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
