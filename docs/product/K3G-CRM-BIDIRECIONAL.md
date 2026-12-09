# OMNIRA × K3G CRM nos dois sentidos: verificação na branch atual

Estado: **LAB**. Branch `simp/crm-bidir-verify` (base `17fc0514`, a branch de simplificação com "grupo = conversa"). Data: 2026-12-09.
Escopo: A) o OMNIRA consome a API do CRM; B) o CRM consome `/api/v1/external` do OMNIRA (substitui o Chatwoot aos poucos). Nada foi implantado, nenhum WhatsApp real, nenhuma chamada ao CRM real, o Chatwoot continua ligado.
Todo teste abaixo roda em Postgres efêmero (usuário `omnira_app`, RLS) com os handlers reais. **SIMULADO**: provedores (WAHA/Meta) e CRM não são chamados; só a fila de envio (`outbox_events`) é conferida.
Rótulos: **FUNCIONA-PROVADO** (teste rodou verde nesta sessão) · **CÓDIGO-SEM-PROVA** · **AUSENTE** · **QUEBRADO**.

## Resumo (10 linhas)

1. Provado verde agora: abrir conversa por telefone, listar templates, nota privada, leitura de grupos, claim/release/transfer/finalize/heartbeat, lease, `If-Match`, `Idempotency-Key`, eventos e webhooks assinados (pacote `internal/external/adapters`: 108 testes, 107 PASS, 1 pulado de benchmark).
2. A refatoração "grupo = conversa" **não vazou** grupo, telefone nem JID pela API externa; escrita em conversa de grupo é 404 no handler e 42501 no banco (teste novo).
3. **Divergência de contrato**: o relatório de entregas que o CRM recebeu descreve nota como `POST /messages {visibility:"private"}` e template como `{name,language,components}`. O contrato real é `POST /notes {text}` e `template {id, params}`. O payload do relatório é recusado (422), sem mandar nada ao cliente; mas o CRM que seguir o relatório não funciona.
4. **QUEBRADO, corrigido**: a prévia `last_message` da listagem mostrava uma nota interna como mensagem normal; agora traz `private: true` (commit `e1d00a6c`).
5. **QUEBRADO, aberto (menor)**: `POST /conversations` reaproveita conversa por telefone sem a regra de visibilidade (fila fora da allowlist, contato interno/spam). Devolve id e estado de controle; não vaza conteúdo nem envia. Teste de caracterização commitado; correção exige decisão de produto (§1.5).
6. **AUSENTE por desenho**: escrita em grupo pela API externa, `kind`/`is_group` (grupo nunca é conversa nem contato), `/agents`, lido/não lido, identidade verificada do agente, busca por nome. "Paridade bidirecional de grupos" **NÃO COMPROVADA**.
7. Já existe e funciona: editar aplicação externa na tela (nome, escopos, filas, linhas, fora do horário), tokens com rotação mostrada uma vez, webhooks, histórico de alterações (vitest 9/9, testes de backend verdes).
8. Documentação desatualizada: o guia da wiki (§3 e §10) e `referencia/MAPEAMENTO-CHATWOOT-OMNIRA.md` ainda dizem que abrir conversa, nota, grupos e templates "não existem". Corrigir antes de reentregar ao CRM. O OpenAPI está certo e **não é servido por URL**.
9. Depende do CRM: adaptar a fachada `/api/support/chatwoot/*` ao contrato nativo, trocar o payload de template e de nota, e responder o pedido `docs/ops/crm-handoff/PEDIDO-CRM-TIMELINE-ANEXOS-TOKEN.md` (chave opaca, idempotência de follow-up, `isPrivate`, limites de anexo).
10. Depende do dono: número do Gateway de alertas (mesmo do atendimento ou outro), decidir a regra do reuso fora da visibilidade (§1.5), liberar a flag de anexos de saída se o CRM for enviar arquivo, e o teste ao vivo com número de teste (nada disso foi feito aqui).

---

## 1. Verificação da API externa na branch atual

### 1.1 Testes rodados (comando, resultado real)

| Comando | Resultado |
|---|---|
| `VERBOSE=1 TIMEOUT=30m scripts/test-integration-one.sh ./internal/external/adapters` (antes dos testes novos) | `ok 95.2s`: 102 PASS, 1 SKIP (`TestBenchmarkHeadlessAtScale`), 0 FAIL |
| mesmo comando, depois dos testes novos (`h9_crm_bidirectional_integration_test.go`) | `ok 152.0s`: 107 PASS, 1 SKIP, 0 FAIL (os 5 testes `TestCRMBidir*` incluídos) |
| `scripts/test-integration-one.sh ./internal/external/adapters 'TestCRMBidir\|TestReadAPI'` | `ok 16.3s`, todos PASS |
| `go test -count=1 ./internal/external/... ./internal/messages/application/... ./internal/conversationcontrol/...` | `ok` (inclui `internal/external/application`, que só tem testes unitários: não existe versão de integração) |
| `go test -count=1 ./internal/platform/httpserver -run 'External\|CRMHandoff'` | 5 PASS: toda operação do OpenAPI é rota registrada e vice-versa; contrato do pacote do CRM = contrato do repositório |
| `cd web && npx vitest run src/__tests__/ExternalAppsPage.test.tsx` | 9/9 PASS (criar, editar, histórico, webhooks) |

Mutação feita: removi do `Visibility.Conversation` os dois predicados de grupo; o teste de grupo continuou verde porque **o predicado de contato também exclui** (conversa de grupo não tem contato). A proteção tem três camadas (predicado explícito, ausência de contato, gatilho no banco).

### 1.2 ADR-0050 `POST /external/conversations`

| Item | Estado | Evidência |
|---|---|---|
| Rota e escopos `contact.write` + `conversation.open` (ambos) | FUNCIONA-PROVADO | `server.go:789`; `scope.go`; `TestWriteStartConversationScopeChannelAndTenancyGuards` (sem escopo = 403) |
| `Idempotency-Key` obrigatório (8–128 caracteres) | FUNCIONA-PROVADO | `start_http.go:99`; `TestCRMBidirPayloadsFromTheOctoberReport...` (sem chave e chave curta = 400) |
| Repetir a mesma chave devolve a mesma conversa/mensagem, 1 só job | FUNCIONA-PROVADO | `TestWriteStartConversationCreatesHeldConversationAndSendsTemplateOutsideWindow` (3 replays) |
| Mesma chave com corpo diferente = 422 `idempotency_key_reused` | CÓDIGO-SEM-PROVA neste comando | `write_http.go:1004` (função `receipt` compartilhada, provada nos outros comandos) |
| Criar = titular `mine`, 201, `created:true` | FUNCIONA-PROVADO | mesmo teste |
| Reuso livre: 200, `unassigned`, sem titularidade; com mensagem = 409 `not_holder` | FUNCIONA-PROVADO | `TestWriteStartConversationReuseSemantics...` |
| Reuso em posse de outro: 409 `held_by_other`, nada criado | FUNCIONA-PROVADO | mesmo teste |
| Reuso já meu: envia normalmente | FUNCIONA-PROVADO | mesmo teste |
| `422 window_closed` com texto fora da janela (conversa nova na Meta) e **a chamada inteira desfeita** (nenhum contato, conversa ou job) | FUNCIONA-PROVADO | `TestCRMBidirStartWithTextOutsideTheWindow...`; `external_send.go:74` |
| Template aprovado cria + envia na mesma chamada; não aprovado = 422 `invalid_template` e nada criado | FUNCIONA-PROVADO | mesmo teste |
| Linha WAHA: sem janela, texto vai; template não existe nela | FUNCIONA-PROVADO | mesmo teste; `window.go:14`; `external_send.go:87` |
| `channel_not_allowed` 403, `channel_unavailable` 409, `channel_ambiguous` 422 | FUNCIONA-PROVADO | `TestWriteStartConversationScopeChannelAndTenancyGuards` |
| `queue_not_allowed` 403 | CÓDIGO-SEM-PROVA | `start_http.go:181` |
| E.164 `^\+[1-9][0-9]{6,14}$`; inválido = 422 `invalid_phone` | FUNCIONA-PROVADO | `read_http.go:453`; teste novo (sem `+`, letras, curto). Nota: qualquer erro de corpo (campo desconhecido) também responde `invalid_phone` |
| Allowlist de canal da instalação | FUNCIONA-PROVADO | idem; `ResolveChannel` em `start_store.go` |
| Tenant vem só da credencial; outro tenant não reaproveita nem pega canal alheio | FUNCIONA-PROVADO | `TestWriteStartConversationScopeChannelAndTenancyGuards` |
| Reuso respeita a visibilidade (fila fora da allowlist, contato interno/spam) | **QUEBRADO (menor)** | ver §1.5 |
| Exemplo do relatório de entregas (`template {name, language, components}`) | **DIVERGENTE**: recusado 422 | teste novo; contrato real `template {id, params}` (`start_http.go:41`) |

### 1.3 ADR-0051 grupos, ADR-0052 templates, ADR-0053 nota

| Item | Estado | Evidência |
|---|---|---|
| `GET /groups`, `/groups/{id}/messages`, `/groups/{id}/participants`, escopo `group.read.external` | FUNCIONA-PROVADO | `server.go:719-721`; `TestReadAPIListGroups...`, `TestReadAPIGroupMessagesAndParticipantsAreNameOnly...` |
| Opt-in por grupo (só `enabled`; grupo `pending`/excluído = 404) | FUNCIONA-PROVADO | `visibility.go:66`; migration `000208` (enabled derivado de `reading_state`); mesmo teste |
| Remetente e participante **só por nome**; sem telefone, JID nem id do provedor | FUNCIONA-PROVADO | mesmo teste (captura) + `TestCRMBidirGroupConversation...` (mensagem vinda da conversa de grupo, participante com `@lid`). `GroupParticipantDTO.id` é o UUID interno do participante, não telefone (`read_dto.go:147`) |
| A refatoração não vazou grupo por `/conversations`, `/conversations/{id}`, `/messages`, `/events` | FUNCIONA-PROVADO | teste novo (lista, detalhe e mensagens = ausente/404; diário sem fato da conversa de grupo) |
| Webhooks de grupo | CÓDIGO-SEM-PROVA específico | usam a mesma `EventVisible` (`event_visibility.go:30`); `TestWebhookFactNoLongerVisibleIsCancelled` cobre o caso geral |
| `kind` / `is_group` explícito | **AUSENTE** (e desnecessário) | `ConversationDTO` (`read_dto.go:51`) e `ContactDTO` não têm. Grupo **nunca** é conversa nem contato na API externa, então o CRM separa por endpoint, sem olhar sufixo `@g.us`. Teste novo confirma que a listagem não traz marca de grupo |
| `GET /templates`, escopo `template.read`: só `APPROVED` e `sendable`, filtrado pela allowlist de canal | FUNCIONA-PROVADO | `read_http.go:829`; `TestReadAPIListTemplatesIsApprovedOnlyAllowlistedAndTenantScoped`. Formato real: `{id, channel_connection_id, name, language, body, variable_count}`, **sem** `status`/`sendable` (o relatório mostra esses dois) |
| Nota privada: `POST /conversations/{id}/notes {text}`, escopo `message.note`, 201 | FUNCIONA-PROVADO | `server.go:797`; `TestWriteNoteIsNeverQueuedForDeliveryAndNeverCrossesTenants` |
| Nunca vai ao cliente: **zero** `outbox_events` do tipo `job.channel.send*`, status `noted`, aparece com `private:true` no feed | FUNCIONA-PROVADO | mesmo teste; migration `000170` (CHECK `private` ⇔ `noted`) |
| `POST /messages` com `visibility:"private"` ou `private:true` (forma do relatório) | FUNCIONA-PROVADO como **recusa**: 422 `invalid_request`, nenhuma linha, nenhum job | `write_http.go:235` (`DisallowUnknownFields`); teste novo |
| Eventos/webhook de nota | FUNCIONA-PROVADO (sem conteúdo) / CÓDIGO (valor) | `TestWebhookDeliveryIsSignedCompleteAndCarriesNoContent`; `message.created.v1` leva `{direction,type,status}` (`000161:138`), então a nota chega com `status:"noted"` |
| Prévia `last_message` da listagem marca nota | **QUEBRADO, corrigido** | `e1d00a6c`; `TestCRMBidirListPreviewFlagsAPrivateNoteAsPrivate` (vermelho antes, verde depois) |

### 1.4 Headless, concorrência e escrita em grupo

| Item | Estado | Evidência |
|---|---|---|
| claim / release / transfer / finalize / heartbeat; `If-Match` (428 sem, 412 velho); 409 `held_by_other` / `not_holder` | FUNCIONA-PROVADO | `TestWriteClaimReleaseIdempotencyAndPreconditions`, `TestWriteTransferTo...`, `TestWriteFinalizeCloses...`; `write_http.go:556-570` |
| Lease e heartbeat (renova, expira, sem corrida) | FUNCIONA-PROVADO | `TestWriteLeaseIsRenewedExpiredAndRaceFree` |
| Idempotência concorrente: um efeito só | FUNCIONA-PROVADO | `TestWriteConcurrentIdenticalRequestsHaveOneEffect`, `...SameKeyForTwoConversationsAtOnceHasOneWinner` |
| Workspace e aplicação na mesma empresa; corrida com roteamento, transferência e fechamento | FUNCIONA-PROVADO | `TestWriteRacesWithWorkspaceRoutingTransferAndClose`, `TestE2EWorkspaceAndTheReferenceCRMWorkTheSameCompany`; pessoa nunca escreve em conversa em posse de aplicação (`messages/adapters/postgres.go:153`) |
| Revogação/suspensão libera as posses e para os envios | FUNCIONA-PROVADO | `TestWriteRevocationWhileWritingDrainsTheHoldAndStopsSends`, `TestHoldsAreFreedWhenTheApplicationCanNoLongerAct` |
| Eventos (diário, checkpoint, 410 resync) e webhooks (assinatura, retry, SSRF, dead-letter) | FUNCIONA-PROVADO | `TestEventsAPICheckpointReplayVisibilityAndResync`; `TestWebhook*` (19 testes) |
| Algum caminho novo contorna a titularidade? | **Não achei** | toda escrita passa por `visibleConversation` (`write_http.go:974`, inclui `wa_group_id IS NULL`) e pelo SQL de envio que exige `control_kind='crm_application' AND control_holder_id=<instalação> AND control_version=<If-Match>` (`outbound_external.go`) |

**Escrita em grupo pela API externa hoje**

| Operação | Estado | Evidência |
|---|---|---|
| Ler grupos, mensagens e participantes | FUNCIONA-PROVADO | §1.3 |
| Enviar mensagem a um grupo (`POST` em `/groups/...`) | **AUSENTE** (a rota não existe) | `server.go:719-721` só registra `GET`; o OpenAPI também não documenta escrita em grupo |
| Enviar / responder / mídia / nota via `/conversations/{id}/...` com id de conversa de grupo | 404, e o banco recusa a linha (42501) | teste novo (`TestCRMBidirGroupConversation...`, inclui insert direto como `sent_by_installation_id`); migration `000209:215`; ADR-0061 linha 195 |
| claim / release / transfer / finalize / heartbeat de conversa de grupo | 404, controle intacto | teste novo |
| Quem atende grupo | pessoa do Workspace ou delegado do Hub | ADR-0061 |
| **Paridade bidirecional de grupos** | **NÃO COMPROVADA** (leitura sim, escrita não existe) | não escrevi código para isso, conforme pedido |

### 1.5 Achado aberto: reuso em `POST /conversations` ignora a visibilidade

`FindOpenConversation` (`start_store.go:30-45`) procura por telefone só com tenant e canal. As outras portas usam `Visibility.Conversation` (fila da allowlist, contato `internal`/`spam`). Sonda real (`TestCRMBidirKnownGapStartReusesAConversationOutsideTheInstallationsView`, hoje **verde porque documenta o defeito**): instalação limitada à fila A, telefone de contato cuja conversa está na fila B, ou contato `internal`: `POST /conversations` devolve **200** com o `conversation_id` e o estado de controle, enquanto `GET /conversations/{id}` da mesma conversa dá 404. Com mensagem, dá 409 `not_holder`. Não envia nada nem vaza texto. Quando for corrigido, inverter as três asserções.
Não corrigi: não dá para "criar outra" (índice único `conversations_open_contact_channel_uq`, migration `000016`), então a resposta tem de ser uma recusa, e a escolha do código (404 uniforme × 409 novo) é decisão de produto. Custo da correção: P (um predicado + teste).

---

## 2. Pendências históricas (as que o relatório de outubro não marca como entregues)

| Pendência | Estado real no RC1 | Necessário p/ homologação? | Custo |
|---|---|---|---|
| Busca de contato por telefone | **FUNCIONA-PROVADO**: `GET /external/contacts?phone_e164=` (escopo `contact.read`), devolve `open_conversation_id`; `read_http.go:459`; `TestReadAPISearchContactsByPhoneRespectsVisibility...`. Por nome: AUSENTE | Já atendido. Nome: dispensável | 0 (nome: M) |
| Prévia / `last_message` na listagem | **FUNCIONA-PROVADO**: `read_http.go:147`, 1 consulta por página; `TestReadAPIListIncludesLastMessagePreview`; latência p95 25 ms em 4000 conversas (`TestReadAPIListLatencyOnAMidSizeCompany`). Corrigido o marcador `private` | Já atendido | 0 |
| Editar aplicação externa (nome, status) | **FUNCIONA-PROVADO**: `PATCH .../apps/{id}` (`admin_http.go:375`), suspender/reativar/revogar; tela `ExternalAppsPage.tsx:84,153` (Editar, Suspender, Reativar, Revogar); `TestEditingNameScopesAndAllowlistIsAudited...`, vitest 9/9 | Já atendido | 0 |
| Editar escopos e allowlist de filas/linhas | **FUNCIONA-PROVADO** (tela e API; reduzir escopo libera as posses fora de escopo: `DrainOutOfScope`, `server.go:736`) | Já atendido | 0 |
| Webhook: URL e segredo | **PARCIAL**: criar/pausar/retomar/trocar segredo/remover na tela (`WebhooksPanel.tsx:82,129,130`); trocar a URL só pela API (`PATCH .../webhooks/{id}`, `webhook_admin_http.go:257`). Segredo mostrado uma vez; rotação assina com dois segredos na janela (`TestWebhookRotationSignsWithBothSecretsDuringTheWindow`) | Não: o CRM combinado consulta o diário | P (campo de URL na tela) |
| Rotação de token mostrada uma vez | **FUNCIONA-PROVADO**: "Gerar novo token" + "Revogar token"; máximo 2 vivos (`TestCredentialRotationKeepsAtMostTwoLiveAndRevokingOneLeavesTheOther`); segredo nunca volta (`TestAdministrationIsPermissioned...NeverReturnsTheSecretAgain`) | Já atendido | 0 |
| Histórico de alterações / auditoria administrativa | **FUNCIONA-PROVADO**: `GET .../apps/{id}/audit` (`admin_http.go:263`), seção "Histórico" na tela; `TestAuditRowsOfAdministrationCarryTheRequestID`, vitest | Já atendido | 0 |
| Limite de taxa e lease editáveis | **PARCIAL**: aceitos pela API (`admin_http.go:297-298`), a tela só mostra (`ExternalAppsPage.tsx:188`) | Não | P |
| Identidade verificada do agente externo | **AUSENTE**: só rótulo `external_agent_id`, auditado com `external_agent_verified:false` (`write_http.go:955`); `crm_agent_verified` existe no vocabulário e nada o produz (`conversationcontrol/domain.go:15`) | Não (o titular é a aplicação) | G (federar operadores; precisa ADR) |
| Lido / não lido (`update_last_seen`) | **AUSENTE** por decisão do dono (2026-10-17): o CRM calcula pelo diário (inbound depois do último visto dele) | Não bloqueia; é conveniência | P no CRM; M se virar endpoint com estado por titular |
| OpenAPI da API externa | **Existe e está certo**: `contracts/openapi/omnira-external-v1.yaml` (21 caminhos), cópia no pacote do CRM (teste exige igualdade), embutido na wiki (`docs/wiki/integradores/contrato-openapi.md`, publicada em `/ajuda`). **Não há rota HTTP que o sirva** (o CRM viu `/openapi.json` devolver a SPA). Teste garante documento = rotas registradas | Sim, o arquivo; servir por URL é adiável | P (rota estática `GET /api/v1/external/openapi.yaml` sem auth) |
| Documentação de escopos, `Idempotency-Key`, `If-Match`, assinatura, lease | OpenAPI: escopo por operação, parâmetros e erros. AsyncAPI: `X-Omnira-Signature: v1=HMAC(ts.corpo)`. Guia: lease (§5). **Guia (§3, §10) e `referencia/MAPEAMENTO-CHATWOOT-OMNIRA.md` (§2, G3, G5, G6) estão desatualizados**: faltam os 6 escopos novos e afirmam que abrir conversa, nota, grupos e templates "não existem" | **Sim**: o CRM lê esses arquivos | P |

---

## 3. Matriz Chatwoot → OMNIRA nativo

Estratégia: o CRM adapta a fachada `/api/support/chatwoot/*` ao contrato nativo; o OMNIRA não imita o Chatwoot. Necessidade: **E** essencial · **C** conveniência herdada · **D** dispensável.

| Chatwoot (uso do CRM) | Nec. | Equivalente nativo no OMNIRA | Estado | O que o adaptador do CRM faz |
|---|---|---|---|---|
| Listar conversas (`status`, `page`, `sort_by`, `assignee_type`, `inbox_id`) | E | `GET /conversations?status&control=free\|held\|mine&queue_id&channel_connection_id&sort=updated&limit&cursor` + `last_message` | FUNCIONA-PROVADO | cursor no lugar de `page`; `assignee_type` → `control`; `inbox_id` → `channel_connection_id`; ordenar por `sort=updated`; manter fresco com `GET /events` |
| Detalhe da conversa | E | `GET /conversations/{id}` (+ `ETag: "control-N"`, `control`, `can`) e `GET /contacts/{contact_id}` | FUNCIONA-PROVADO | guardar `control.version` para o `If-Match` |
| Histórico `before` / `after` | E | `GET /conversations/{id}/messages?order=asc\|desc&limit&cursor` | FUNCIONA-PROVADO | `before/after` viram cursor; `message_type` 0/1/2 viram `direction` + `sender.kind`; "atividade" vem como fato do diário |
| Enviar texto com `echo_id` | E | `POST /messages {text}` + `Idempotency-Key` + `If-Match`, 202 "queued" | FUNCIONA-PROVADO | `echo_id` → `Idempotency-Key`; reconhecer o eco por `sender.kind=crm_application` + `mine`, sem prefixo; `queued` nunca é entregue, acompanhar `message.status_changed.v1` |
| Enviar anexo | E | `POST /attachments` (multipart `file`, ≤16 MiB) e depois `POST /messages {attachment_id, text=legenda}` | FUNCIONA-PROVADO em PG (`h7_media`); **depende da flag/cota de mídia de saída por empresa** (sem a flag: 501/403) e não houve teste ao vivo | duas chamadas; tratar 501 (sem mídia de saída no servidor), `media_unavailable` e `capability_disabled`; áudio webm → mp3 continua no CRM |
| Assumir / atribuir (`assignments`) | E | `POST /claim`, `/release`, `/heartbeat`, `/transfer {queue_id, user_id?}` | FUNCIONA-PROVADO | o titular é a **aplicação**; o atendente humano vai em `external_agent_id`; `assignee_id:null` → `release`; heartbeat a cada `lease/3` |
| Labels de equipe → fila | E | `GET /queues` + `POST /transfer {queue_id}`. Setor = fila (ADR-0043) | FUNCIONA-PROVADO | tabela `etiqueta → queue_id`; **não recriar labels**. Separar: **setor** = `queue_id`; **classificação** = tipo do contato (`kind`: `unclassified\|customer\|other`), hoje só leitura; **tags livres** não existem (ficam no CRM) |
| Agentes (`GET /agents`, e-mail → `assignee_id`) | C | nenhum; não há lista de pessoas nem identidade do agente externo | AUSENTE por desenho | manter o mapa usuário→rótulo no CRM e enviar `external_agent_id` (1–80 caracteres, não verificado, vai para a auditoria) |
| Contato e outbound por telefone (`contacts/search`, `POST /contacts`, `contact_inboxes`, `POST /conversations`) | E | `GET /contacts?phone_e164` (devolve `open_conversation_id`) e `POST /conversations` (criar-ou-reusar) | FUNCIONA-PROVADO (ressalva §1.5) | substituir os 4 passos por 1; template `{id, params}` do catálogo `GET /templates` |
| Nota interna (`private`) | C | `POST /conversations/{id}/notes {text}` (escopo `message.note`) | FUNCIONA-PROVADO | **usar `/notes`, não `/messages`**; lê no feed com `private:true` / `status:"noted"` |
| Grupos (`@g.us`, `(group)`, heurística) | C | `GET /groups`, `/groups/{id}/messages`, `/groups/{id}/participants` (leitura, nomes) | FUNCIONA-PROVADO (leitura); escrita AUSENTE | abandonar a heurística: grupo só vem de `/groups`; id de grupo ≠ id de conversa; sem atender grupo pela API |
| Notificações / `update_last_seen` / marcar lido | C | nenhum | AUSENTE por decisão | calcular não lido pelo diário e guardar o "visto" no CRM |
| Webhook `message_created` | E | diário `GET /events?after=<seq>` (`message.created.v1`, só referências) e, opcional, webhook assinado (`X-Omnira-Signature`) | FUNCIONA-PROVADO | consultar a cada 2–3 s; para cada fato, `GET` da mensagem; ignorar eco por `origin.mine` |
| Provisionamento de usuário (Platform API) | D | tela Integrações → Aplicações (instalação, escopos, token) | FUNCIONA-PROVADO (UI); sem API de máquina | nada; o dono cria a aplicação e entrega o token |
| Upload inline (`/upload`) | D | nenhum | AUSENTE (dispensável) | fica no CRM; o que for anexo da conversa vai por `/attachments` |

---

## 4. Gateway de alertas (fluxo outbound por telefone)

Validação contra o código e contra os testes da §1.2 (**SIMULADO**: nenhum alerta real, nenhum WAHA/Meta).

| Elemento | Como é no código | Estado |
|---|---|---|
| E.164 | `^\+[1-9][0-9]{6,14}$`, 422 `invalid_phone` | FUNCIONA-PROVADO |
| Organização | vem só da credencial; `tenant_id`/`X-Tenant-ID` na requisição = 400 `tenant_not_accepted` (`middleware.go:68`) | FUNCIONA-PROVADO |
| Operação (setor) | `queue_id` opcional, validado contra a allowlist e a existência (`start_http.go:179-190`); **ignorado quando reaproveita conversa** | CÓDIGO-SEM-PROVA para `queue_not_allowed` |
| Canal | `channel_id` opcional; sem ele, o único canal ativo de texto da allowlist; 0 = `channel_unavailable`, 2+ = `channel_ambiguous` | FUNCIONA-PROVADO |
| Allowlist | por instalação (`queue_ids`, `channel_ids`), editável na tela | FUNCIONA-PROVADO |
| Titularidade | criar = titular; reusar livre = precisa `claim` antes (2 chamadas); em posse de outro = 409 | FUNCIONA-PROVADO |
| Template fora da janela | só linha Meta; texto = 422 `window_closed`, tudo desfeito; WAHA não tem janela nem template | FUNCIONA-PROVADO |
| Idempotência | `Idempotency-Key` + hash do corpo; replay devolve o mesmo resultado | FUNCIONA-PROVADO |
| Conflito | 409 `held_by_other` / `not_holder` | FUNCIONA-PROVADO. Dois `POST` simultâneos para o mesmo telefone novo: CÓDIGO-SEM-PROVA (índice único + recibo, `errReceiptRace`) |
| Estados de entrega | `queued` → `sent` → `delivered` / `read` / `failed` / `uncertain`; evento `message.status_changed.v1`; `GET .../messages` | CÓDIGO + fila provada; **entrega real ao provedor não provada aqui** |

**"Mesmo número ou número específico de alertas": é configuração, não limitação.** A escolha é a allowlist de canais da instalação do Gateway (+ `channel_id`). Provado: canal fora da lista = 403, ambíguo = 422, canal de outro tenant = 409 (`TestWriteStartConversationScopeChannelAndTenancyGuards`). Consequências operacionais que o dono deve saber:

| Cenário | Efeito |
|---|---|
| Alertas **no mesmo número** do atendimento | o alerta reaproveita a conversa aberta do cliente; se uma pessoa do Workspace a segura: 409 `held_by_other` e o alerta **não sai**; se está livre: precisa `claim` e depois `POST /messages` (não cabe mensagem na mesma chamada) |
| Número **separado** (recomendado) | conversa própria por contato+canal (índice único), criada já em posse do Gateway; some o conflito com o atendimento |
| Conversa de alerta fica aberta e em posse do Gateway | finalizar com `POST /finalize` e **`notify_protocol:false`** (o padrão avisa o protocolo ao cliente), ou deixar o lease devolver ao roteador |
| Cliente responde ao alerta | a resposta cai numa conversa em posse da aplicação; sem tratar, ninguém humano a vê até o lease vencer |
| Limites | taxa por instalação (`rate_limit_per_min`); **não há limite por telefone**; consentimento/opt-in é do CRM (ADR-0050 §5) |

---

## 5. Pedido ao projeto K3G CRM

Arquivo separado, objetivo, para o agente do CRM: `docs/ops/crm-handoff/PEDIDO-CRM-TIMELINE-ANEXOS-TOKEN.md` (contrato conhecido de timeline/anexos, 8 perguntas com alteração mínima, contrato esperado e cenário de validação).

---

## Anexo: o que não deu para provar

| Item | Motivo |
|---|---|
| Entrega real a WhatsApp (WAHA/Meta), recibo de leitura, template aprovado de verdade | proibido nesta missão; só a fila foi verificada |
| Anexo de saída em produção | flag e cota por empresa; sem teste ao vivo |
| Tela de edição em navegador real | só vitest com API simulada |
| Webhook de grupo específico, `queue_not_allowed` no start, chave reutilizada com corpo diferente no start | só pelo código |
| Qualquer comportamento do CRM real | não acessado; ver o pedido |
