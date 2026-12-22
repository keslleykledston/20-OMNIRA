# K3G CRM — integração P0

Decisão do dono (2026-12-08): o **K3G CRM é a integração P0**; IXC, SGP e demais são P2. O núcleo do OMNIRA não depende estruturalmente do K3G:
os contratos internos são neutros (`connectors.TicketingConnector`, `TicketLister`, `ports.CompanyDirectory`) e tudo que é K3G fica no adaptador
(`internal/tool/connectors/k3g_ticketing.go`, `k3gcrm.go`) e no resolvedor de runtime (`internal/tickets/adapters/k3g_runtime_resolver.go`).

Este documento substitui, para o K3G, `docs/service-context/16-erp-provider-contract.md` e `17-erp-provider-request.md` (pedido de "Ordem de
Serviço" que nunca foi ligado; ver §6). Complementa a ADR-0013 (ERP autoritativo + projeção local) e `INTEGRATION_CONVERGENCE.md`.

Vocabulário de evidência: IMPLEMENTED · NOT WIRED · UNIT VERIFIED · POSTGRES VERIFIED · HTTP VERIFIED · FIXTURE (contrato com servidor falso) ·
VERIFIED LIVE (já observado contra o CRM real, em rodada anterior documentada) · NOT VERIFIED · BLOCKED_EXTERNAL.
**Nenhum item desta fatia chamou o CRM real.** Tudo marcado FIXTURE é teste de contrato, nunca "integração validada".

## 1. Fonte do contrato

- Contrato oficial: OpenAPI 3.1 "K3G CRM API" **v1.61.1**, 370 caminhos, `GET https://api.k3gsolutions.com.br/openapi.json`, sha256
  `54d767f623d85e98a9292a6159c4fb23b8736a27cd5f5fc394da321ff061537b` (baixado pelo coordenador em 2026-12-08; nenhum teste o busca).
- Cópia de referência de terceiro, **só o subconjunto usado**, com versão e sha: `docs/architecture/k3g-crm-openapi-subset.json`.
- **Limite do contrato**: o spec é um inventário de caminhos e métodos. Corpos de requisição e resposta são `JsonValue` sem tipo ("pendente tipagem
  Zod") e **nenhum parâmetro de query é declarado**. Formatos de corpo e filtros vêm, portanto, da descoberta ao vivo de PRODUCT.6-C1/6-H1
  (ADR-0013), não do spec.

### 1.1 Endpoints usados pelo OMNIRA × spec v1.61.1

| Uso no OMNIRA | Método e caminho | No spec | Formato | Evidência do formato |
|---|---|---|---|---|
| teste de conexão (`k3gcrm.go`) | `GET /api/users?page=1&pageSize=1` | sim (GET, POST) | corpo `JsonValue` | VERIFIED LIVE (conexão de produção ativa) |
| diretório de empresas | `GET /api/companies` | sim | `{companies:[{id,name,cnpj?,isActive}]}` | VERIFIED LIVE (`K3GCompanyDirectory` em produção) |
| contato por telefone/empresa | `GET /api/crm/contacts?phone=&companyId=` | sim (query não declarada) | — | VERIFIED LIVE no fluxo de contatos (não usado pela identificação desta fatia) |
| criar contato / atividade | `POST /api/crm/contacts`, `POST /api/crm/activities` | sim | — | uso existente, fora desta fatia |
| abrir chamado | `POST /api/support/tickets` `{companyId,name,content}` | sim | `{ok,source,ticket:{id,statusId,status,statusLabel}}` | VERIFIED LIVE (PRODUCT.6-C1, chamado 28180) |
| ler chamado | `GET /api/support/tickets/{id}` | sim (GET, DELETE) | `{ticket:{...}}` | VERIFIED LIVE |
| mudar status | `PUT /api/support/tickets/{id}/status` `{status:int}` | sim | — | VERIFIED LIVE (6-H1) |
| **listar chamados da empresa** (novo) | `GET /api/support/tickets?companyId=&status=&page=&pageSize=` | caminho sim, query **não declarada** | paginação `page/pageSize/total/totalPages` VERIFIED LIVE; **chave do array `tickets` e campo `name` NOT VERIFIED** | FIXTURE |
| leitura da timeline (conferir follow-up incerto) | `GET /api/support/tickets/{id}/timeline` | sim | itens `id,eventId,author,date,type,content,isPrivate,attachments`; **envelope da lista e chaves de `attachments[]` NOT VERIFIED** | itens VERIFIED LIVE (2 entradas no 28180); consumido por `GetTicketTimeline` (FIXTURE; falha fechada em formato desconhecido; roteiro H0–H6 em `docs/ops/K3G-CRM-HOMOLOGATION.md` §6.1) |

**Divergências registradas:** nenhum caminho usado falta no spec. Divergência de **formato**: o spec não descreve os corpos nem a query. Filtros
`statusId`, `updatedAfter`, `updated_after` são aceitos sem erro mas **não filtram** (ADR-0013), e por isso não são usados. `/api/companies` e
`/api/support/companies` são entidades distintas sem prova de equivalência de ids; usamos só `/api/companies`.

### 1.2 Webhooks

O spec **não tem** assinatura de webhook de saída do CRM. O único caminho com "webhook" é `/api/services/k3g-cloud-backup/webhook`, de entrada e sem
relação com chamados. Portanto **eventos = polling** (§4.4), e um webhook é pedido à equipe do CRM (§7).

## 2. Fonte de verdade por informação

| Informação | Fonte de verdade | O que o OMNIRA guarda | Status |
|---|---|---|---|
| Empresa (cliente) e seu id | CRM (`/api/companies`) | `customer_accounts` + `account_external_links(provider, connection_id, external_company_id)` | VERIFIED LIVE (diretório); vínculo IMPLEMENTED |
| Qual empresa é a deste **grupo** | **OMNIRA** (decisão do operador): `wa_groups.account_id` + `wa_group_additional_accounts` → link da conexão | — | POSTGRES VERIFIED |
| Qual empresa é a deste **contato** | OMNIRA: `contact_account_links` ativos → link da conexão; evidência em `crm_contact_company_evidence` | — | IMPLEMENTED |
| Identificação por telefone | **nunca** decide empresa de grupo; para contato privado só sugere | — | regra |
| CNPJ | CRM (campo `cnpj` do diretório quando vier) | não indexado | NOT VERIFIED: o diretório não garante o campo |
| Contratos / serviços do cliente | CRM | nada | **NOT VERIFIED**: o spec tem caminhos de serviços, mas sem tipo e sem prova; não consumidos |
| Chamado (existência, status, título) | CRM | projeção `tickets` (`external_ticket_id`, `external_status`, `external_status_label`, `last_synced_at`) | VERIFIED LIVE (criar/ler/status) |
| Chamados abertos da empresa | CRM (lista) | nada (lido sob demanda) | FIXTURE |
| Mudança de status no CRM | CRM | `ticket_external_status_events` (o que o OMNIRA **viu**, por poll ou refresh) | POSTGRES VERIFIED com FIXTURE |
| Conversa, atendimento (protocolo), demanda (ocorrência), tarefa | OMNIRA | `conversations`, `service_sessions`, `service_cases`, `service_tasks` | existente |
| Relação demanda ↔ chamado | OMNIRA | `tickets.service_case_id` (único, fixo após o insert) | POSTGRES VERIFIED |

## 3. Capacidades

| Capacidade | Estado |
|---|---|
| Identificar o cliente da conversa por vínculo (grupo → empresa; contato → empresa) | POSTGRES + HTTP VERIFIED (grupo); contato IMPLEMENTED |
| Identificar por CNPJ | NOT VERIFIED (depende do diretório trazer `cnpj`; o seletor existente busca por nome/CNPJ no que vier) |
| Contexto: empresa, chamados abertos no CRM, chamados do OMNIRA da conversa | HTTP VERIFIED com FIXTURE (`GET …/conversations/{id}/crm/context`) |
| Contratos/serviços do cliente | NOT VERIFIED — fora |
| Pendências financeiras | NOT VERIFIED — fora |
| Abrir chamado (conversa ou demanda) com idempotência, `outcome_unknown`, reconciliação, sem retry cego | POSTGRES + HTTP VERIFIED com FIXTURE; criação real VERIFIED LIVE em rodadas anteriores |
| Atualizar status | existente (ADR-0013 6-H), sem mudança nesta fatia |
| Receber eventos | **polling** (webhook não existe): IMPLEMENTED, POSTGRES VERIFIED com FIXTURE, desligado por padrão |
| Comentário/timeline do chamado | NOT WIRED (endpoint existe e foi visto ao vivo) |
| CRM fora do ar não para o atendimento | HTTP VERIFIED com FIXTURE (contexto degrada para `crm_available=false`; mensagens e atendimento não chamam o CRM) |

## 4. O que esta fatia implementa

### 4.1 Um único "registrar no CRM"
`POST /api/v1/tenants/{t}/conversations/{c}/ticket` é a **única** implementação de "registrar no ERP/CRM". Ela ganhou `service_case_id` opcional:
a demanda (ocorrência) da conversa recebe **o seu próprio** chamado, como ticket `topic_scoped` (000071) com `tickets.service_case_id`
(migration 000233), um por demanda, nunca re-apontado (gatilho). Tudo o mais é o fluxo existente: `ticket_external_create_attempts` (`Acquire`
atômico, `request_hash` inclui o caso), exatamente uma chamada ao provedor por chave, `WRITE_OUTCOME_UNKNOWN` → `409 TICKET_RECONCILIATION_REQUIRED`
sem retry, reconciliação manual (adendo de 2026-12-08 da ADR-0013).

Distinções mantidas: conversa ≠ atendimento (protocolo) ≠ demanda (ocorrência) ≠ tarefa ≠ chamado. **Concluir uma tarefa interna não fecha o chamado
externo**: o conector de chamados só é alcançado pelos serviços de `internal/tickets` (abrir, ler, refresh, status explícito); nenhum caminho de
tarefa, ocorrência ou fechamento de atendimento o recebe (verificado no wiring de `apps/api`); `hub_tasks_integration_test` prova que concluir a
tarefa não altera o registro externo vinculado. Fechar um atendimento sem chamado continua permitido: o fechamento não consulta o CRM.

### 4.2 Grupo ligado a empresa
Numa conversa de grupo com empresa (`wa_groups.account_id`), o chamado só pode ser para um `external_company_id` dos vínculos **ativos, desta
conexão**, da empresa do grupo ou das adicionais (`ports.ConversationCompanyScope`). Grupo com empresa mas sem vínculo CRM ativo: recusa
(`422 COMPANY_NOT_LINKED_TO_GROUP`, fail-closed). Grupo sem empresa e conversa privada: comportamento anterior (empresa escolhida e validada no
diretório). O telefone de participante nunca entra na decisão. Um delegado do Hub não lê as empresas adicionais (RLS): o conjunto só encolhe.

**Tela.** Em conversa de grupo, a seção "Chamado" (`web/src/components/GroupTicketPanel.tsx`) lista as ocorrências do atendimento e abre um chamado
por ocorrência, sempre com `service_case_id`; as empresas oferecidas são os `candidates` de `crm/context`. Atualizar, mudar situação e nota
(`/ticket/refresh`, `/ticket/status`, `/ticket/note`) atuam no chamado ativo da conversa e não escolhem ocorrência: por isso não são oferecidos em grupo.

### 4.3 Contexto
`GET …/conversations/{c}/crm/context` (`ticket.read` ou `ticket.create`; delegável): `identification` = `identified | ambiguous | not_linked`
(vínculos do OMNIRA; uma empresa primária vence), `company` (do diretório), `open_tickets` (status 1–4, uma consulta por status, **sempre** com
`companyId`; `open_truncated` quando `total` > itens), `local_tickets` (sempre, mesmo com o CRM fora). Resposta não expõe token nem endereço.

### 4.4 Eventos por polling
`StatusPoller` (worker, `OMNIRA_TICKET_STATUS_POLL_ENABLED=true`, padrão **desligado**, a cada 5 min): lista em sessão de plataforma os tickets
vinculados ainda abertos e não sincronizados há 5 min (lote 50); por tenant, em sessão de sistema **daquele** tenant, resolve **a credencial do
próprio tenant** e faz só `GET /api/support/tickets/{id}`. Sem mudança: só `last_synced_at`. Com mudança: projeção atualizada + linha em
`ticket_external_status_events` (`source='poll'`), que a timeline da conversa mostra como `ticket_status_changed` ("Chamado X mudou para Y no CRM").
O refresh manual registra o mesmo evento com `source='refresh'`. Falha de leitura (CRM fora, 404, credencial inválida, sessão do tenant que não abre) **adia** o ticket
(`tickets.external_poll_next_at`, 5 min × 2^falhas, teto 6 h; zerado na próxima leitura boa) e o lote é ordenado pela próxima tentativa: tickets que
sempre falham não ocupam todos os lotes (revisão Codex MEDIUM). Logs levam só o código do erro, nunca o texto da resposta do CRM. Nada disso toca
mensagens/atendimento.
Custo: ~1 GET por ticket aberto a cada 5 min; com webhook (§7) o poll vira reconciliação de baixa frequência.

### 4.5 Configuração por organização
Uma conexão `channel='erp'`, `provider='k3g_crm'` por tenant, credencial cifrada em `channel_credentials` (ADR-0009); duas conexões ou credencial
ilegível = 503, nunca fallback. Nenhuma credencial é compartilhada entre organizações; o Hub usa a da instância atendida
(`delegated_erp_connections`) sem que o agente a leia.

**Para onde o token pode ir (revisão Codex HIGH).** Os conectores K3G (`k3gcrm.go`, `k3g_ticketing.go`) só falam com o CRM pelo cliente de
`internal/external/netpolicy` (o mesmo dos webhooks, ADR-0048 H4): o host é resolvido e a conexão vai ao IP conferido (sem segunda resolução), sem
redirect (um 3xx é erro, o token nunca segue), sem proxy, portas 443/8443. A política (`connectors.CRMNet`) é conferida **ao salvar** a credencial
(`ERPConnectionService.WithBaseURLPolicy`, só para `k3g_crm`), **ao testar** (sonda), **a cada montagem do runtime** (resolvedor: base_url recusada =
`503`, nenhum conector é criado) e **a cada conexão**. Só https; IP privado/loopback/link-local/metadados e nomes `localhost`/`.internal`/`.local`
recusados. Exceção: o **operador** libera um CIDR privado para um tenant em `OMNIRA_CRM_PRIVATE_ALLOW="<tenant_id>=<cidr>,..."`.
`OMNIRA_CRM_ALLOW_HTTP=true` é só para desenvolvimento: em staging/production a config recusa subir (`config.Validate`) e a política recusa de novo (`NewCRMNet`). Um conector criado sem cliente explícito usa a política estrita de produção.

## 5. Lacunas reais

1. **Sem idempotência no CRM**: `POST /api/support/tickets` não aceita chave nem `externalReference`; o OMNIRA não consegue provar sozinho se um
   POST perdido criou o chamado. Reconciliação é humana.
2. **Sem busca por correlação**: não há como achar "o chamado que o OMNIRA pediu" sem id.
3. **Sem webhook**: só polling.
4. **Sem `updatedAfter` real**: o poll é por id, não incremental.
5. **Corpos sem tipo no spec**: chave da lista (`tickets`) e campo de título (`name`) NOT VERIFIED; o adaptador falha fechado se a chave não vier.
6. **Ordenação da lista não documentada**: por isso `open_truncated`.
7. **Contratos/serviços e financeiro**: caminhos existem, sem tipo nem prova; fora do P0.
8. **Ambiente de homologação e token de escopo mínimo**: inexistentes até aqui (BLOCKED_EXTERNAL, `docs/ops/K3G-CRM-HOMOLOGATION.md`).

**Rollback da 000233:** com dados reais o caminho é **forward-fix**. O down recusa enquanto houver ticket com `service_case_id` ou evento de status
gravado (provado em `scripts/test-migration-sequence.sh`).

## 6. Consolidação do "pedido de OS" do servicectx (item 7)

O caminho `POST /service-sessions/{id}/external-service-orders` + `/external-requests/*` (pedido de OS ao ERP, `external_record_requests`,
`OMNIRA_SERVICE_EXTERNAL_ORDERS_ENABLED`) **nunca foi ligado** (nenhum adaptador real) e duplicava o fluxo de chamados. Foi **removido**: rotas,
casos de uso, métodos de repositório, metade de criação da porta `ServiceOrderGateway` e do fake, flag de config, bloco da UI e OpenAPI. O lado de
leitura (vincular/atualizar registro externo existente) fica, NOT WIRED. As tabelas de 000153 **ficam** (sem migration destrutiva; remover exige ordem
do dono). A chave `service.request_external` continua nos papéis mas não é mais verificada; os tipos `external_request.*` do catálogo de eventos
nunca são emitidos. `CountLinks` da sessão passou a contar os chamados CRM confirmados das demandas da sessão.

## 7. Proposta à equipe do K3G CRM (necessidade · impacto · contrato)

Nada aqui é código do CRM nem ligação entre bancos; é o que pedimos à API.

| # | Necessidade | Impacto no OMNIRA | Contrato proposto |
|---|---|---|---|
| 1 | Idempotência na criação | elimina a reconciliação humana de POST perdido | `POST /api/support/tickets` aceita `Idempotency-Key` (8–128) **ou** `externalReference`; repetir a mesma chave devolve o mesmo chamado (200) em vez de criar outro |
| 2 | Busca por referência | reconciliação automática de `outcome_unknown` | `GET /api/support/tickets?externalReference=...` (filtro real) |
| 3 | Webhook de saída | status em segundos em vez de 5 min; poll vira reconciliação | assinatura por organização (`POST /api/webhooks` com URL, segredo e eventos `ticket.created`, `ticket.status_changed`, `ticket.comment_added`); entrega com `X-K3G-Signature: sha256=HMAC(corpo)`, `eventId` único, `occurredAt`, `ticket.id`, `companyId`, `statusId`; reentrega com backoff; o OMNIRA deduplica por `eventId` (`channel_webhook_events`) |
| 4 | Filtro incremental | poll barato | `updatedAfter` (ISO-8601) **real** em `GET /api/support/tickets`, com ordenação estável por `updatedAt,id` |
| 5 | Schemas tipados no OpenAPI | fim dos NOT VERIFIED de formato | tipar corpos de `/api/support/tickets*`, `/api/companies` e declarar query params (`companyId`, `status`, `page`, `pageSize`) |
| 6 | Token de escopo mínimo | menor dano se vazar | token por organização com escopos `companies:read`, `tickets:read`, `tickets:write` (sem usuários, sem dispositivos) |
| 7 | Homologação | testes reais sem tocar produção | base de homologação com empresa, contato e chamado de teste; token próprio |
| 8 | (opcional) Contratos/serviços | contexto do cliente | `GET /api/companies/{id}/services` tipado |

## 8. Testes desta fatia

- `internal/tool/connectors/k3g_ticketing_list_test.go` — FIXTURE do `ListTickets` (status abertos, sempre com empresa, formato desconhecido, truncado, queda).
- `internal/hub/adapters/k3g_crm_integration_test.go` — Postgres real + handlers reais + K3G falso (FIXTURE): demanda com chamado (membro Tenant A/B,
  membro revogado, delegado com e sem `service.read`, insert direto de delegado barrado pela RLS, re-apontamento barrado), timeout →
  `outcome_unknown` sem segundo POST, jornada de grupo (contexto identificado → empresa errada recusada → chamado da demanda → CRM resolve → poller
  → evento → timeline → CRM fora → contexto degradado → vínculo inativo recusa).
- Unitários: `tickets/application` (escopo de grupo, contexto, poller), `inbox/adapters` (mapa da timeline), web (`timelineEvents`, `SessionExtras`).
- Contrato de rotas: `servicectx/adapters` (OpenAPI × rotas), `platform/httpserver` (rotas delegáveis).
