# MAP — Inventário F0 (baseline e50f44bc)
Evidência: 3 explorações Haiku somente leitura; itens críticos conferidos pelo orquestrador (marcados ✔).
Legenda: EXISTENTE / ADAPTAR / NOVO / BLOQUEADO.

## P01 Lifecycle
- Grupo = conversa `conversation_kind='group'` + `wa_group_id` (mig 000212) — EXISTENTE.
- Sessão/protocolo NÃO é automático por mensagem de grupo (único INSERT `servicectx/adapters/postgres.go:243`; abertura manual, OpenOnClaim por flag, EnsureForFinalize) — EXISTENTE.
- Assumir/transferir/liberar/takeover: sem checagem de tipo no handler; só RLS `*_group_guard` + `group.read` — ADAPTAR (P01 exige política de domínio/API, inclusive headless).
- API externa `external/adapters/write_http.go` claim/transfer/finalize: sem menção a grupo ✔ — ADAPTAR (risco).
- Finalizar grupo: já distingue (sem contato/aviso) `attendance/application/service.go:248` — EXISTENTE.
- SLA de conversa (`routing/engine/sla.go`) sem filtro de grupo — ADAPTAR/verificar. Alerta de grupo separado (`worker/groupalert`) — EXISTENTE.
- Flag: env global `OMNIRA_GROUP_CONVERSATIONS_ENABLED`; flag POR TENANT para lifecycle — NOVO (entitlements `internal/entitlements`, mig 000100, sem rota/UI).
- Hub: group.read delegável (mig 000217) — EXISTENTE; doc HUB-DELEGATION-TABLE-MATRIX.md:72 desatualizado.

## P02/P03 Inbox
- Lista tenant `inbox/adapters/http.go:173-380`: ordem `COALESCE(lm.created_at,c.created_at) DESC, c.id DESC`, keyset, nota privada excluída ✔ — EXISTENTE.
- Filtro `conversation_kind` (private|group) — EXISTENTE; aba Todos/Individuais/Grupos na UI e janela 24h backend — NOVO/ADAPTAR.
- Sem projeção/índice de última mensagem; LATERAL usa `messages(tenant,conversation,created_at,id)` — ADAPTAR se EXPLAIN exigir.
- DIVERGÊNCIA confirmada ✔: `worker/hubprojector/projector.go:91-94` não exclui nota privada em `last_activity_at` (tenant exclui) — ADAPTAR (corrigir em F2). Projector off por padrão.
- Tempo real: pg_notify -> bridge -> NATS -> SSE; front invalida lista inteira a cada evento — EXISTENTE/ADAPTAR (preservar seleção/scroll, cancelar consultas antigas).

## P04 Leitura/pendências
- Sem cursor de leitura por agente — NOVO. `waiting_since` por conversa — EXISTENTE. Hub `unread_count` global — EXISTENTE (não por agente).
- Resposta pendente por assunto — NOVO.

## P05 UI
- ChatPane/ContextPane/GroupTicketPanel tratam grupo parcialmente (Assumir opcional, Finalizar presente) — ADAPTAR via capacidades do backend. Hub inbox sem segmento de grupo — ADAPTAR.

## P06 Assuntos/ocorrências/SLA
- `service_cases`/`service_tasks` (000152), `topic_threads`+`message_topic_links` (000063, intelligence) — EXISTENTE; sem vínculo entre os dois — ADAPTAR (decisão D3).
- SLA por demanda/calendário (calendar 000124) — NOVO.

## P07 ERP
- Adaptador K3G: listar/detalhe/criar/comentar/anexar/status, idempotência (000047/050/234), outcome_unknown + reconciliação — EXISTENTE.
- Vincular chamado ERP existente a assunto; editar campos ERP; `crm_url` sempre nil — ADAPTAR/NOVO. Preview padronizado — ADAPTAR.

## P08 Copiloto
- Debounce/MaxAge, watermark, jobs SKIP LOCKED, evidências por ID, orçamento por tenant — EXISTENTE (`intelligence/contextwindow`, `groupai`, `aiusage`). Multiassunto A/B e pendência >24h — ADAPTAR.

## P09 Comunidades
- `internal/communities`, mig 000208-210, flag `OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED`, UI — EXISTENTE na branch `feature/operational-communities` (ahead=0 de main; já em main), nunca implantado — ADAPTAR.

## P10 Segurança/rollout
- RLS grupo + Hub (000212/214/217/221/224) — EXISTENTE. Flags por tenant/instância — NOVO (só flags de plataforma singleton existem).

## Migrations previstas
000252 lifecycle/flags tenant; 000253 leitura por agente; 000254 pendências/assuntos; 000255+ conforme fase. Aditivas, com down seguro.

## Baseline de testes
CI e50f44bc verde. Falhas Playwright pré-existentes: 9 no main (copilot-visual, external-apps, http-destinations, hub.mock). Não rodar suíte completa local.
