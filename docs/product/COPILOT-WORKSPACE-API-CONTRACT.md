# OMNIRA Copilot — contrato de API frontend/backend (v1, 2026-12-09)

Prefixo `/api/v1/tenants/{tenant_id}`. Autorização no servidor (nunca no frontend/prompt): permissão, escopo de fila, grant Hub (rotas Delegable), RLS. `tenant_id`/`company_id` do corpo NUNCA autorizam nada: o servidor revalida que a empresa pertence à conversa (identificada, candidata ou autorizada ao agente).
Flag do frontend: `localStorage['omnira.copilot.panel']==='1'` ou `VITE_COPILOT_PANEL=1`; ausente = painel antigo (`ContextPane`).
Estados de erro comuns: 401, 403, 404 (uniforme), 409 (contexto mudou), 429, 503. Corpo `{error, code}`.

## 1. Chamados da empresa (CRM) — Claude implementa (backend), Codex consome
`GET /conversations/{c}/crm/tickets?company_id=&scope=active|history|all&page=1&page_size=20&q=`
- `scope`: active = status CRM 1-4; history = 5-6; all = ambos. `q`: filtra por número/título **dentro da página lida** (o CRM não tem busca por texto) e a resposta diz `q_scope:"page"`.
- Permissão `ticket.read`. `company_id` vazio = empresa do atendimento.
```json
{ "state":"ok|crm_unavailable|credential_invalid|unauthorized|not_configured",
  "company": {"id":"...","name":"..."},
  "items":[{"external_id":"28677","number":"28677","title":"...","status_code":"1","status_label":"Novo","assignee":"nome|null","updated_at":"RFC3339|null","linked":true,"active":true}],
  "page":1,"page_size":20,"has_more":false,"total":3,"q_scope":"page",
  "fetched_at":"RFC3339","stale":false }
```
`linked` = chamado ligado a esta conversa (projeção local). Ordenação: `updated_at` desc.

`GET /conversations/{c}/crm/tickets/{external_id}?company_id=`
```json
{ "state":"ok|...", "ticket":{"external_id":"","number":"","title":"","status_code":"","status_label":"","company":{"id":"","name":""},"assignee":null,"description":"","created_at":"","updated_at":"","linked":true,"crm_url":"https://…|null"},
  "timeline":[{"id":"","event_id":"","type":"ticket.created|ticket.status_changed|ITILFollowup","author":"","date":"","content":"","is_private":true,"attachments":[{"id":"","name":"","mime":"","size":0}]}],
  "capabilities":{"add_note":true,"add_followup":true,"attach":true,"change_status":true,"link":true},
  "fetched_at":"" }
```
Escrita sobre o chamado selecionado (não só o da conversa): reutilizar as rotas existentes `POST /conversations/{c}/ticket/{note,followup,status}` com `external_ticket_id` opcional; o servidor só aceita chamado da MESMA empresa da conversa. `POST /conversations/{c}/crm/tickets/{external_id}/link` vincula chamado existente (confirmação humana no frontend). Sem idempotência no CRM: `client_request_id` obrigatório nas escritas; resultado incerto => estado `uncertain` + reconciliação existente.
`GET /conversations/{c}/crm/context` (existente) continua servindo "chamados relacionados" da aba Contexto.

## 2. Estado de roteamento — Claude
`GET /inbox/conversations/{c}/routing` passa a devolver `engine.state` coerente (`assigned` quando a conversa está aberta e com responsável). Frontend deixa de precisar de `ownedStale` (manter até o backend estar implantado).

## 3. Copiloto (chat privado do agente) — Claude
`GET  /conversations/{c}/copilot/status` -> `{"state":"ok|disabled|no_budget|unavailable|not_permitted","modalities":["text","image","pdf","audio_transcript"],"video_on_demand":false}`
`GET  /conversations/{c}/copilot/session` -> `{"session_id":"","company_id":"","messages":[Msg],"proposals":[Proposal]}` (por agente + conversa; nunca de outro agente)
`DELETE /conversations/{c}/copilot/session` limpa a sessão do agente.
`POST /conversations/{c}/copilot/messages` `{"session_id":"?","text":"","company_id":"?","client_request_id":"uuid","attach_message_ids":["?"]}`
-> `200 {"message":Msg,"proposals":[Proposal],"state":"ok"}` | `409 {"code":"context_changed"}` | `503 {"code":"ai_unavailable|no_budget|disabled"}`. Cancelamento = abortar a requisição. O frontend descarta qualquer resposta cujo `conversation_id|company_id|session_id` não seja o atual.
```json
Msg = {"id":"","role":"user|assistant","text":"","created_at":"",
  "sources":[{"kind":"message|ticket|summary|topic|media","ref":"id","label":"Chamado #28677","consulted_at":"","trust":"proven|reported|inference|suggestion|unavailable"}],
  "uncertainty":"none|partial|insufficient"}
Proposal = {"id":"","kind":"reply_draft|internal_note|new_demand|new_ticket|ticket_followup|ticket_status|link_ticket",
  "state":"proposed|confirmed|executing|done|cancelled|expired|uncertain|failed",
  "company":{"id":"","name":""},"summary":"","payload":{...por kind...},"payload_hash":"sha256","attachments":[{"message_id":"","name":""}],"visibility":"private|public|null","expires_at":""}
```
`POST /conversations/{c}/copilot/proposals/{id}/edit` `{payload}` (recalcula `payload_hash`); `.../confirm` `{payload_hash,client_request_id}` (servidor revalida permissão, grant, empresa, estado do recurso e hash; 409 se mudou); `.../cancel`. `reply_draft` não executa nada no servidor: o frontend copia ao compositor (pede confirmação se houver rascunho).

## 4. Contexto — frontend compõe o que existe
Reusar: `context-view`, `topics`, `crm/context`, `service-session`, `routing`, `ai/summary`. Nada novo no backend para a aba Contexto, exceto o item 2.

## Regras de teste do frontend
Dados sintéticos rotulados; sem mock como implementação final; Vitest com axios mockado segue o padrão existente; validação visual em navegador via Playwright contra o stack de homologação/dev (`scripts/e2e-journeys.sh` / `docs/ops/DEV-DEVOPS.md`).


## Apêndice — como ficou implementado (vale sobre o texto acima onde divergir)

- `Proposal` usa `company_id` (string), não `company{id,name}`; `payload` é o conteúdo exato e `summary` é um TÍTULO montado pelo servidor a partir dele. `attachments` e `visibility` são opcionais (`visibility` só em follow-up).
- `GET …/copilot/session?company_id=` devolve só as mensagens/propostas daquela empresa e ecoa `company_id`. `POST …/copilot/messages` devolve `{state, session_id, conversation_id, company_id, message, proposals, replayed}`.
- `edit` e `confirm` respondem `{proposal}`; `cancel` responde 204. `confirm` recebe `{payload_hash, client_request_id (≥8), company_id}`. Erros: 403 `not_permitted`, 503 `busy` (capacidade), 409 `context_changed|proposal_state`, 429 `rate_limited|busy`, 501 `not_enabled`, 503 `disabled|no_budget|ai_unavailable`.
- `GET …/crm/tickets/{id}`: `capabilities.add_note|add_followup|attach|change_status` só são `true` para o **chamado ativo** do atendimento; `link` é sempre `false`; `timeline_state` = `ok|partial|unavailable`.
- **Delegação (CP.03, migration 241):** as rotas do Copiloto **são delegáveis** (`Delegable(copilot.use, …)`): o agente do Hub usa o mesmo Copiloto com `X-Omnira-Acting-As: hub:<id>`, desde que o contrato/grant tenham `copilot.use` e a chave `OMNIRA_COPILOT_DELEGATED_ENABLED` esteja ligada. O navegador de chamados (`crm/tickets`) segue a regra de `ticket.read`/`ticket.create`.
- Estado `copilot/status`: `ok|disabled|unavailable` (`no_budget` aparece como 503 na pergunta). `modalities` = `["text"]`, e `["text","image","document","audio","video"]` só quando a mídia sob demanda (`OMNIRA_COPILOT_MEDIA_ENABLED`) está ligada **e** o leitor de mídia abriu; `video_on_demand` é sempre `false`.
- `company_id` (em `session`, `messages`, `confirm` e nas rotas `crm/tickets`) aceita o **id da conta OMNIRA** (o que o painel envia: `customer_id` do atendimento) ou o id externo do CRM; precisa ser candidata **desta** conversa; valor que designa duas empresas diferentes é recusado (`context_changed`/`403`).
- Capacidade: `confirm` sem vaga no limite de CRM do processo responde `503 {"code":"busy"}` + `Retry-After`, e a proposta continua `proposed`. `messages` e `confirm` podem levar mais de 15 s (prazo de escrita próprio de 4 min): o proxy precisa de `proxy_read_timeout` ≥ 120 s.
- Ferramentas do modelo: `get_conversation_info`, `get_recent_messages`, `search_messages`, `get_media_analysis`, `inspect_media` (só com a chave de mídia), `list_company_tickets`, `get_ticket` (`external_ticket_id`), `propose_*`.

## Apêndice CP.09 (2026-12-10) — o que mudou no contrato
- `POST …/copilot/messages` aceita `focus_message_ids: ["uuid", …]` (≤ 3; UUID inválido ou > 3 ⇒ 400 `bad_request`; mensagem de outra conversa ⇒ recusada por `inspect_media` sem enviar bytes). Com a mídia desligada, `focus_message_ids` ⇒ **422 `media_disabled`** antes de qualquer chamada ao modelo. `attach_message_ids` continua recusado (`attachments_not_supported_yet`). Os bytes só saem pela ferramenta `inspect_media`; o turno apenas cita os ids.
- Resposta da pergunta e `GET …/copilot/session`: cada mensagem do assistente traz `blocks` (validados no servidor; tipos `ticket`, `ticket_list`, `media_analysis`; montados só de resultado de ferramenta; ≤ 12 por resposta). O front ignora tipo desconhecido.
- `Proposal.error_code` (conjunto fechado: `not_permitted`, `not_assigned`, `ticket_not_active`, `ticket_not_found`, `company_mismatch`, `crm_unavailable`, `crm_rejected`, `invalid`, `uncertain`, `failed`); `error` continua texto para humanos.
- Pergunta cujo acesso é **revogado durante o preparo** responde **404** (a mesma recusa do estranho), não 500.
- `GET /hubs/{hub}/events` emite `event: access` (sem conteúdo) quando o acesso de qualquer agente do Hub muda; o cliente trata como "reautorize já" e mantém o polling como contingência. Nenhum endpoint novo foi criado além dessa mudança de evento (migration 243).
- `POST …/inbox/conversations/{id}/assign` é delegável com `conversation.claim` (agente do Hub assume pela lista unificada); dois claims simultâneos ⇒ um 200 e um 409.
- Migrations: **243** (`pg_notify` de acesso do Hub), **244** (`copilot_messages.blocks JSONB`, ≤ 16 KB). Ambas reversíveis.
