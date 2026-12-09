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
5. **QUEBRADO, corrigido (menor)**: `POST /conversations` reaproveitava conversa por telefone sem a regra de visibilidade (fila fora da allowlist, contato interno/spam) e devolvia id e estado de controle. Agora recusa `409 held_by_other` sem id e sem ETag (§1.5, §6).
6. **AUSENTE por desenho**: escrita em grupo pela API externa, `kind`/`is_group` (grupo nunca é conversa nem contato), `/agents`, lido/não lido, identidade verificada do agente, busca por nome. "Paridade bidirecional de grupos" **NÃO COMPROVADA**.
7. Já existe e funciona: editar aplicação externa na tela (nome, escopos, filas, linhas, fora do horário), tokens com rotação mostrada uma vez, webhooks, histórico de alterações (vitest 9/9, testes de backend verdes).
8. Documentação desatualizada: o guia da wiki (§3 e §10) e `referencia/MAPEAMENTO-CHATWOOT-OMNIRA.md` ainda dizem que abrir conversa, nota, grupos e templates "não existem". Corrigir antes de reentregar ao CRM. O OpenAPI está certo e **não é servido por URL**.
9. Depende do CRM: adaptar a fachada `/api/support/chatwoot/*` ao contrato nativo, trocar o payload de template e de nota, e responder o pedido `docs/ops/crm-handoff/PEDIDO-CRM-TIMELINE-ANEXOS-TOKEN.md` (chave opaca, idempotência de follow-up, `isPrivate`, limites de anexo).
10. Depende do dono: número do Gateway de alertas (mesmo do atendimento ou outro), confirmar a escolha `409 held_by_other` para o reuso fora da visibilidade (§1.5; a alternativa `404` está descrita), liberar a flag de anexos de saída se o CRM for enviar arquivo, e o teste ao vivo com número de teste (nada disso foi feito aqui).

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
| Reuso respeita a visibilidade (fila fora da allowlist, contato interno/spam) | **FUNCIONA-PROVADO (corrigido)** | `TestCRMBidirStartNeverReusesAConversationOutsideTheInstallationsView`; ver §1.5 |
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

### 1.5 Achado corrigido: reuso em `POST /conversations` ignorava a visibilidade

`FindOpenConversation` (`start_store.go`) procura por telefone só com tenant e canal. As outras portas usam `Visibility.Conversation` (fila da allowlist, contato `internal`/`spam`). Antes: instalação limitada à fila A, telefone de contato cuja conversa está na fila B, ou contato `internal`: `POST /conversations` devolvia **200** com o `conversation_id`, o `contact_id` e o estado de controle (e `ETag`), enquanto `GET /conversations/{id}` da mesma conversa dava 404; com `message`, 409 `not_holder`.
**Corrigido** (`start_http.go`): a conversa achada passa pela mesma regra de visibilidade, antes do lock e de novo sob ele. Fora da visibilidade e não segurada por esta instalação: `409 held_by_other`, o mesmo documento de uma conversa visível segurada por outro, **sem** `conversation_id`, `contact_id` nem `ETag` (teste `TestCRMBidirStartNeverReusesAConversationOutsideTheInstallationsView`; com ou sem `message`, livre ou segurada por pessoa: a mesma resposta). O que a própria instalação segura continua reaproveitável, mesmo que o contato seja `internal` (ela mesma criou; os ids já são dela).
**Decisão registrada (para o dono confirmar)**: não dá para "criar outra" (índice único `conversations_open_contact_channel_uq`, migration `000016`), então a resposta tem de ser uma recusa. Escolhi `409 held_by_other` e não `404 not_found`: 404 num POST de criação diz "o recurso não existe", e o CRM tentaria de novo ou criaria o contato; 409 diz o que é verdade ("há outro titular, não é seu") e é o código que o CRM já trata (README do pacote, ADR-0050). **Resíduo aceito**: o CRM aprende que existe conversa aberta para aquele telefone fora da sua visão (ele já conhece o telefone; nada de id, fila, titular ou conteúdo). A alternativa 404 teria o mesmo resíduo, só com um nome pior.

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
| Operação (setor) | `queue_id` opcional, validado contra a allowlist e a existência (`start_http.go:179-190`); **ignorado quando reaproveita conversa** | FUNCIONA-PROVADO (`TestExtErrStartAllowListRefusalsDoNotTellExistenceApart`) |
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

## 6. Erros da API externa

Verificação feita na branch `simp/ext-errors` (base `94c4ef4a`), sobre `/api/v1/external/*` (`problem.go`, `middleware.go`, `read_http.go`, `write_http.go`, `start_http.go`, `events_http.go`, `me_http.go`, `visibility.go`). Provas: `h10_errors_integration_test.go` (Postgres real, handlers reais, papel `omnira_app`), `problem_unit_test.go`, e os testes `h1`..`h9` que já existiam. Exemplos de resposta reais, copiados de saída de teste: `docs/ops/crm-handoff/EXEMPLOS-API-EXTERNA.md`. Contrato: `contracts/openapi/omnira-external-v1.yaml` (a cópia em `docs/ops/crm-handoff/` é idêntica; `external_contract_test.go` falha se divergirem).

### 6.1 A regra (decisão do dono)

| Status | Quando | Nunca |
|---|---|---|
| `401` | credencial ausente, malformada, desconhecida, revogada, suspensa, vencida (a causa nunca é dita) | usado para falta de escopo ou de visibilidade |
| `403` | **ausência de escopo** para a ação (`forbidden_scope`), julgada logo depois da credencial, antes de olhar id, corpo ou visibilidade. Também as recusas de configuração da instalação (§6.4) | usado para "existe mas não é seu" |
| `404` | o recurso não existe **ou** está fora da visibilidade autorizada: um só documento, mesmo `code`, mesmo corpo, mesmos cabeçalhos | diferenciar os dois casos |
| `409` | conflito de titularidade ou de estado (`held_by_other`, `not_holder`, `conversation_closed`, `conversation_changed`, `outside_hours`, `request_in_progress`...) | usado para versão velha |
| `412` | `If-Match` desatualizado (`stale_control_version`; o `ETag` da resposta é a versão de agora). `428` quando faltou | |
| `422` | corpo ou regra de negócio inválidos (`window_closed`, `invalid_*`, `idempotency_key_reused`) | |
| `429` | limite excedido, sempre com `Retry-After` (segundos) | |
| `503` | indisponibilidade temporária (banco, pool, antivírus, dependência), sempre com `Retry-After` e sem causa no corpo | revelar SQL, host ou id |

Corpo: sempre `application/problem+json` com `type` (`urn:omnira:problem:<code>`), `title`, `status`, `detail` (frase fixa), `code` (estável) e `request_id` (igual ao `X-Request-ID`); `Cache-Control: no-store`. O teste `assertProblem` falha se o corpo citar SQL, driver, pilha ou `tenant_id`.

### 6.2 Condições comuns a toda rota

| Condição | Hoje (status `code`) | Alvo | Conforme? |
|---|---|---|---|
| `tenant_id` na query, `X-Tenant-ID`, `X-Omnira-Acting-As` | 400 `tenant_not_accepted` | 400 | sim |
| Sem `Authorization: Bearer`, token malformado, chave desconhecida, revogada, suspensa, vencida | 401 `unauthenticated` + `WWW-Authenticate` | 401 | sim (`TestExternalAuthenticationMatrix`, `TestExtErrMissingScope...`) |
| Muitas credenciais ruins do mesmo endereço (30/min) | 429 `rate_limited` + `Retry-After` | 429 | sim |
| Banco fora ao validar a credencial | 503 `unavailable` + `Retry-After: 5` | 503 | sim (`TestExtErrUnavailable...`) |
| Limite por minuto da instalação | 429 `rate_limited` + `Retry-After` | 429 | sim (`TestEachInstallationHasItsOwnRateLimit`) |
| Escopo ausente | 403 `forbidden_scope` (nomeia o escopo). Igual para id existente, inexistente ou mal formado | 403 | sim, provado nas 23 rotas que exigem escopo (`TestExtErrMissingScopeIs403BeforeAnythingAboutTheResource`) |
| Instalação suspensa/revogada entre a autenticação e o commit | 401 `unauthenticated` | 401 | sim |
| Id da rota que não é UUID | 404 `not_found` (igual a inexistente) | 404 | sim |
| Falha inesperada (pool, timeout, banco, bug) | 503 `unavailable` + `Retry-After: 5`, sem causa | 503 | **sim, com ressalva P3**: toda falha inesperada é 503; não existe 500 neste módulo |
| `Idempotency-Key` ausente ou fora de `[A-Za-z0-9._:-]{8,128}` (comandos) | 400 `invalid_request` | 400 (contrato) | sim |
| `If-Match` exigido e ausente | 428 `if_match_required` | 428 | sim |
| `If-Match` fora do formato `"control-N"` | 400 `invalid_request` | 400 | sim |
| `If-Match` desatualizado | 412 `stale_control_version` + `ETag` atual | 412 | sim (409 fica só para titularidade) |
| `Content-Type` diferente de JSON | 415 `unsupported_media_type` | 415 | sim |
| Corpo com campo desconhecido, segundo objeto, tipo errado | 422 `invalid_request` (em `POST /conversations`: 422 `invalid_phone`) | 422 | sim; o nome `invalid_phone` para qualquer erro de corpo do start é impreciso, mas é o que o ADR-0050 e o CRM conhecem (P2) |
| Corpo acima de 64 KiB | 400 `invalid_request` | 413 | **não, proposta P1** |
| Mesma `Idempotency-Key`, **outro** corpo (o hash inclui a conversa: outra conversa também) | 422 `idempotency_key_reused` | 422 (contrato; o rascunho IETF também usa 422) | sim |
| Mesma chave e mesmo corpo | resposta guardada, `Idempotent-Replay: true`, mesmo `message_id`, mesmo depois de a conversa sair da visão | 200/2xx | sim (`TestWriteReplayOutlivesAChangeOfVisibility`) |
| Mesma chave chegando ao mesmo tempo | 409 `request_in_progress` + `Retry-After: 1` | 409 | sim |
| Rota ou método que não existe (o roteador do Go) | 404/405 `text/plain` | problem+json | **não, proposta P4** |
| `panic` do servidor | 500 `text/plain` (`responsegate`, fora deste módulo) | 503/500 problem+json | **não, proposta P5** |

### 6.3 Por rota

Escopo = o que a rota exige (`403 forbidden_scope` sem ele). "404*" = o documento único de §6.1: id inexistente, de outra empresa, conversa com a equipe, contato `internal` ou `spam`, conversa de grupo, fila ou linha fora da lista da instalação, grupo desligado. Provado, para cada rota com id e cada motivo, por `TestExtErrNotFoundIsOneDocumentWhateverTheReason` (compara status, `Content-Type`, `ETag`, `Retry-After` e todos os campos do corpo menos `request_id`).

| Rota | Escopo | Condição | Hoje | Conforme? |
|---|---|---|---|---|
| `GET /me` | nenhum | só as comuns | | sim (503 agora com `Retry-After`) |
| `GET /conversations` | `conversation.read` | `limit`, `cursor`, `status`, `sort`, filtro UUID ou `control` inválidos | 400 `invalid_request` | sim |
| `GET /conversations/{id}` | `conversation.read` | 404* | 404 `not_found` | sim |
| `GET /conversations/{id}/messages` | `message.read` | 404*; `limit`/`cursor`/`order` inválidos | 404 / 400 | sim |
| `GET /queues`, `GET /templates` | `conversation.read` / `template.read` | só as comuns | | sim |
| `GET /contacts/{id}` | `contact.read` | 404* (contato só existe através de conversa visível) | 404 | sim |
| `GET /contacts?phone_e164=` | `contact.read` | telefone fora de E.164; nenhum contato visível | 400 `invalid_request`; 404 `not_found` | sim |
| `GET /media/{id}` | `media.read` | 404* (a visibilidade é julgada antes do estado do arquivo); arquivo em verificação; bloqueado; expirado; acima de 64 MiB | 404; 409 `media_pending`; 403 `media_blocked`; 410 `media_gone`; 413 `media_too_large` | 404 sim; os outros **sim**, exceto `media_blocked` (P6) |
| `GET /groups` | `group.read.external` | só as comuns | | sim |
| `GET /groups/{id}/messages`, `/participants` | `group.read.external` | 404*; `limit`/`cursor`/`order` inválidos | 404 / 400 | sim |
| `GET /sync/checkpoint` | `events.read` | só as comuns | | sim |
| `GET /events` | `events.read` | `after`/`limit` ausentes ou inválidos; `after` mais velho que o retido ou maior que o topo (mesma resposta: um número forjado não diz nada de nenhuma empresa) | 400 `invalid_request`; 410 `resync_required` | sim |
| `POST /conversations` | `contact.write` **e** `conversation.open` (falta um: 403) | corpo inválido; E.164 inválido | 422 `invalid_phone` | sim (P2) |
| | | `channel_id`/`queue_id` fora da lista da instalação | 403 `channel_not_allowed` / `queue_not_allowed` | sim, §6.4 |
| | | `queue_id` que não existe ou é de outra empresa (instalação sem lista) | 422 `invalid_target` | sim |
| | | nenhuma linha de texto ativa; mais de uma sem `channel_id` | 409 `channel_unavailable`; 422 `channel_ambiguous` | sim |
| | | telefone com conversa aberta **visível** segurada por outro | 409 `held_by_other` | sim |
| | | telefone com conversa aberta **fora da visibilidade** e não segurada por esta instalação | 409 `held_by_other` sem id e sem `ETag` | **sim (corrigido nesta rodada, §1.5)** |
| | | reuso de conversa livre com `message` | 409 `not_holder` | sim |
| | | `message` com texto fora da janela, template inválido | 422 `window_closed`, `invalid_template`, `invalid_message` | sim |
| `POST /conversations/{id}/claim` | `conversation.claim` | 404*; fora do horário da fila sem permissão; outro titular; encerrada; `If-Match` enviado e velho | 404; 409 `outside_hours`; 409 `held_by_other`; 409 `conversation_closed`; 412 | sim |
| `POST .../release`, `.../heartbeat` | `conversation.claim` | 404*; sem `If-Match`; velho; não titular; outro titular; encerrada | 404; 428; 412; 409 `not_holder`/`held_by_other`/`conversation_closed` | sim |
| `POST .../transfer` | `conversation.transfer` | 404*; `queue_id` fora da lista da instalação; fila ou pessoa inexistente ou inelegível; `If-Match` | 404; 403 `queue_not_allowed`; 422 `invalid_target`; 428/412; 409 | sim, §6.4 |
| `POST .../messages` | `message.send` | 404*; `If-Match`; titularidade; janela de 24 h; texto/template inválido; anexo inexistente, de outra conversa ou já enviado; linha sem anexo; empresa sem anexos | 404; 428/412; 409 `not_holder`/`held_by_other`/`conversation_closed`/`channel_unavailable`/`conversation_changed`; 422 `window_closed`/`invalid_message`/`invalid_template`/`invalid_caption`/`attachment_unavailable`/`media_unsupported`/`media_unavailable`; 403 `capability_disabled` | sim |
| `POST .../notes` | `message.note` | 404*; titularidade; texto vazio ou acima de 4000 | 404; 409; 428/412; 422 `invalid_note` | sim |
| `POST .../finalize` | `conversation.finalize` | 404*; titularidade; motivo inválido; conversa que não é de cliente | 404; 409; 428/412; 422 `invalid_request`/`not_a_customer_conversation` | sim |
| `POST .../attachments` | `message.send` | 404*; não titular; mídia desligada no servidor; sem parte `file`; acima de 16 MiB; cota; limite por minuto (20 por instalação); antivírus fora | 404; 409; 501 `media_not_enabled`; 400 `invalid_request`; 413 `file_too_large`; 409 `too_many_attachments`/`attachment_quota`; 429 `upload_rate` + `Retry-After`; 503 `scanner_unavailable` + `Retry-After`; 422 `file_rejected`/`file_blocked`/`media_unsupported`; 403 `capability_disabled` | **sim (corrigido nesta rodada: as recusas do buffer eram `text/plain`, o 429 e o 503 não tinham `Retry-After`)** |

### 6.4 Os 403 que não são "falta de escopo"

| Código | Decide | Justificativa |
|---|---|---|
| `channel_not_allowed`, `queue_not_allowed` | **manter 403** | É recusa de **configuração da instalação** (a lista que o administrador da empresa escolheu), não vazamento: com lista, a resposta é a mesma para fila/linha que existe, que não existe e que é de outra empresa (`TestExtErrStartAllowListRefusalsDoNotTellExistenceApart`), então não diz nada sobre nenhuma delas. 404 aqui diria "não existe" a quem acabou de ver a fila na própria lista (`GET /queues`). O CRM, o README do pacote e o ADR-0050 §4 já tratam 403. Instalação sem lista e fila que não é da empresa: 422 `invalid_target`, o mesmo documento da fila inventada. |
| `capability_disabled` | manter | Chave da empresa (anexos de saída), igual para todos; não revela recurso. |
| `forbidden` | manter | A camada de aplicação recusou uma operação que a aplicação nunca deveria tentar; não alcançável por uma chamada válida. |
| `media_blocked` (GET `/media/{id}`) | **proposta P6** | É "arquivo bloqueado pelo antivírus", não escopo. Mudar o status exige o CRM. |

### 6.5 Corrigido nesta rodada (compatível, pequeno, com teste vermelho antes)

| # | Desvio | Correção | Prova |
|---|---|---|---|
| C1 | `POST /conversations` reaproveitava conversa fora da visibilidade e devolvia id/contato/controle (existência vazada; 200 contra 404 das outras portas) | recusa `409 held_by_other` sem ids nem `ETag`; o que a instalação segura continua reaproveitável | `TestCRMBidirStartNeverReusesAConversationOutsideTheInstallationsView` (era o teste de lacuna conhecida) |
| C2 | `429 upload_rate` e `503 scanner_unavailable` sem `Retry-After` (o README do pacote já prometia) | `Retry-After: 10` e `5` | `TestExternalProblemsThatAskToWaitCarryRetryAfter` |
| C3 | `GET /me` com `503` sem `Retry-After` | `Retry-After: 5` | `TestExtErrUnavailableIs503WithRetryAfterAndNoCause` |
| C4 | Recusas do buffer de upload em `/attachments` (501, 400, 413, 429, 503) em `text/plain`, o 429 sem `Retry-After` | `problem+json` com `code` (`media_not_enabled`, `invalid_request`, `file_too_large`, `upload_rate`, `unavailable`); status iguais; o Workspace continua em texto | `TestExtErrUploadRefusalsAreProblemDocuments` |
| C5 | OpenAPI dizia 30 uploads por minuto; o que vale é 20 por instalação (o buffer corta antes do 30 da aplicação) | contrato corrigido | leitura do código |

### 6.6 Mudanças incompatíveis propostas (NÃO feitas; o contrato atual fica)

| # | Proposta | Impacto se mudar | Por que não agora |
|---|---|---|---|
| P1 | Corpo acima de 64 KiB: 400 `invalid_request` para 413 | CRM que trata 400 como "corpo ruim, corrija" passa a ver 413 | o contrato lista 400 nessas rotas; ganho pequeno |
| P2 | `POST /conversations`: `invalid_phone` só para telefone; os demais erros de corpo viram `invalid_request` | CRM que testa `code == "invalid_phone"` para qualquer 422 do start | ADR-0050 §4 e `h5`/`h9` fixam `invalid_phone` |
| P3 | Separar falha que passa (banco, pool, timeout: 503 + `Retry-After`) de bug determinístico (500 `internal_error`, sem `Retry-After`) | o cliente de exemplo repete 5xx com a mesma chave; um 500 passaria a ser "não repita" para quem seguir o novo contrato | hoje todo erro inesperado é 503: seguro para comandos (idempotentes), mas esconde bug atrás de "tente de novo" |
| P4 | Rota ou método inexistente em `/api/v1/external/*` com `problem+json` (hoje `text/plain` do roteador) | um catch-all em `/api/v1/external/` transformaria o 405 de método errado em 404 | exige tratar método; sem vazamento (a resposta não depende de recurso) |
| P5 | `panic` devolver `problem+json` (`responsegate` é da plataforma, não deste módulo) | afeta todas as rotas do servidor | fora do escopo |
| P6 | `media_blocked`: 403 para 422 (ou 451) | CRM que trata 403 como "falta escopo" | o README do pacote documenta 403 |

### 6.7 Limitações

- Provado só em Postgres efêmero, handlers reais, sem WAHA, Meta nem CRM real. O 503 foi simulado com o pool de conexões fechado, não derrubando um Postgres.
- A resposta 404 é indistinguível em status, corpo e cabeçalhos; o tempo de resposta não foi medido (a rota de comando não trava a conversa invisível, a visível sim, mas ambas respondem em milissegundos).
- O 409 `held_by_other` de `POST /conversations` para conversa fora da visão ainda diz "há conversa aberta para este telefone" (§1.5).
- `POST /conversations` para telefone de contato `internal` ou `spam` sem conversa ainda cria uma conversa que a instalação segura mas não consegue ler pelas outras rotas. Não mudei: o fluxo de alerta para telefones da equipe pode depender disso.

---

## Anexo: o que não deu para provar

| Item | Motivo |
|---|---|
| Entrega real a WhatsApp (WAHA/Meta), recibo de leitura, template aprovado de verdade | proibido nesta missão; só a fila foi verificada |
| Anexo de saída em produção | flag e cota por empresa; sem teste ao vivo |
| Tela de edição em navegador real | só vitest com API simulada |
| Webhook de grupo específico | só pelo código |
| Qualquer comportamento do CRM real | não acessado; ver o pedido |
