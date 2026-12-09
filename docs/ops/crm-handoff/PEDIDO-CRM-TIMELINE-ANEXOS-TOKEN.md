# Pedido ao projeto K3G CRM: follow-up (timeline), anexos de chamado e chave de API

Para: agente/time do repositório K3G CRM. De: projeto OMNIRA. Data: 2026-12-09. Estado: **pedido, nada implementado**.
O OMNIRA não acessa o repositório nem o banco do CRM; tudo abaixo vem de documentos que o CRM entregou (`CRM-TICKET-ANEXOS-API.md`, OpenAPI do CRM 1.61.1) e do que o conector do OMNIRA já chama hoje. **Nada foi inventado: onde falta contrato, está escrito como pergunta.**

## 0. Para que o OMNIRA precisa disso

O conector do OMNIRA (`internal/tool/connectors/k3g_ticketing.go`) já faz, com chave de API do CRM: `POST /api/support/tickets` (`companyId`, `name`, `content`), `GET /api/support/tickets/{id}`, `GET /api/support/tickets`, `PUT /api/support/tickets/{id}/status`. Falta registrar, **num chamado já existente**, (1) um acompanhamento de texto e (2) arquivos vindos da conversa de WhatsApp.
Regra do OMNIRA hoje: **uma única tentativa por escrita no CRM, sem retry cego**, porque o CRM não tem idempotência conhecida (`k3g_ticketing.go:115-123`). Sem as respostas abaixo, o OMNIRA não implementa follow-up nem anexo.

## 1. (a) Contrato conhecido (fonte: documentos do CRM)

| Chamada | Corpo | Resposta | Fonte |
|---|---|---|---|
| `POST /api/support/tickets/{id}/timeline` | JSON `{content, isPrivate}` | `{ok, followup{id, eventId, content, attachments[], source}, source}`; `followup.id == followup.eventId` | `CRM-TICKET-ANEXOS-API.md` passo 1 |
| `POST /api/support/tickets/{id}/attachments` | multipart: `attachments` (até 10 arquivos) + `followupId`; alternativa `file` (1 arquivo) | `{ok, attached, failed, failures[], attachments[{id, name, mime, url, file_url, eventId}], source}` | idem, passo 2 |
| sem `followupId` | idem | `ok: true`, mas `eventId: null`: **o anexo não aparece na timeline** | idem, "Erros comuns" |
| `followupId` inválido/de outro chamado | idem | `400` | idem |
| sem `Authorization` | idem | `401` | idem |
| `GET /api/support/tickets/{id}/timeline` | — | schema `JsonValue` (genérico) | OpenAPI 1.61.1 |
| `PUT /api/support/tickets/{id}/timeline/{followupId}` | `additionalProperties` | genérico | OpenAPI 1.61.1 |

Pontos do OpenAPI do CRM (`bearerAuth`) que afetam o desenho:
- "JWT de sessão **ou chave de API opaca** criada em Configurações → Tokens"; "a chave **herda seções, IP allowlist e expiração do usuário**"; "tokens de API não podem gerenciar outros tokens".
- Os dois `POST` acima têm corpo genérico (`additionalProperties: true`) e o de `attachments` está declarado como `application/json`, embora o fluxo real seja `multipart/form-data`.
- `CRM-TICKET-ANEXOS-API.md` diz "o mesmo JWT da sessão": não diz se a chave opaca serve.

## 2. (b)+(c) Lacunas: perguntas, alteração mínima, contrato esperado, cenário de validação

Responda cada linha com **SIM / NÃO / PARCIAL**, a evidência (arquivo:linha ou teste do CRM) e o contrato real.

| # | Pergunta | Por que importa para o OMNIRA | Alteração mínima, se for NÃO | Contrato esperado | Cenário de validação |
|---|---|---|---|---|---|
| P1 | A **chave de API opaca** (Configurações → Tokens) autoriza `POST .../timeline` e `POST .../attachments`? Quais seções/permissões ela precisa? A IP allowlist e a expiração do usuário dono valem para a chave? | O conector usa chave opaca. Se só o JWT de sessão serve, a integração não tem como se autenticar sem usuário logado | Permitir essas duas rotas à chave opaca com a permissão de "criar acompanhamento" que o CRM já tem (informar o nome real dela) | Chave com a permissão: `200 {ok:true,...}`; sem a permissão: `403` e nada criado; IP fora da allowlist: `403`/`401` documentado; chave expirada: `401` | Chave de **homologação** com permissão mínima, usuário dedicado; (1) POST timeline `200`; (2) POST attachments `200`; (3) mesma chave sem a permissão: `403` e `GET timeline` não mostra nada novo; (4) IP fora da lista; (5) chave expirada |
| P2 | Existe **idempotência ou referência externa** para follow-up e para anexo (header `Idempotency-Key`, campo `externalId`/`clientRef` ou similar)? Repetir o mesmo `POST` duplica? | Timeout depois do commit é indistinguível de falha. Sem isso o OMNIRA não pode repetir sem risco de duplicar | Aceitar um campo opcional de referência externa (texto, até 128 caracteres) no follow-up, gravado e devolvido; repetir a mesma referência no mesmo chamado devolve o follow-up existente (mesmo `id`, `200`), não cria outro | `POST timeline {content,isPrivate,externalRef}` duas vezes: mesmo `followup.id`; `GET timeline` mostra `externalRef` | Enviar duas vezes com a mesma referência: um follow-up; com referências diferentes: dois; com a mesma referência e conteúdo diferente: `409` ou o existente, **documentado** |
| P3 | Como **reconciliar um follow-up ambíguo** (resposta perdida)? O que `GET .../timeline` lista (todos os eventos? só follow-ups? inclui privados? paginação? ordem?) e por quais campos dá para filtrar/achar (autor, origem `source`, data, texto)? Dá para marcar o follow-up com referência externa (P2)? | Depois de um timeout, o OMNIRA precisa responder "foi criado ou não?" sem adivinhar por texto | Se P2 existir: `GET timeline` devolve `externalRef` em cada follow-up. Senão: filtro `source=` e `createdAfter=` | Lista com `[{id, eventId, type, content, isPrivate, source, createdAt, externalRef?, attachments[{id,eventId,name,mime,size}]}]` e paginação documentada | Criar um follow-up, ignorar a resposta, listar e achar por `externalRef` (ou por `source` + janela de tempo) com um único resultado |
| P4 | Semântica de **`isPrivate`**: `true` é visível ao **cliente final** do CRM (portal, e-mail)? `false` **dispara notificação** (e-mail, WhatsApp, push) ao cliente? Qual o padrão se o campo faltar? Muda com o tipo de token? | O OMNIRA vai espelhar texto de uma conversa; um follow-up público que notifica o cliente por engano é incidente | Documentar; se o padrão for público, exigir o campo explícito | Tabela `isPrivate × quem vê × quem é notificado`, com o padrão | Em chamado de teste com contato de teste: `isPrivate:true` não notifica ninguém; `isPrivate:false` notifica **só** quem a tabela diz. Nenhum cliente real |
| P5 | **Limites de anexo**: tamanho por arquivo e total, tipos MIME aceitos/recusados, nome do arquivo, 10 arquivos por chamada, antivírus, cota por chamado. Formato de `failures[]`. O que acontece com os arquivos aceitos quando outros falham (parcial)? | O OMNIRA já filtra por tipo/tamanho do WhatsApp; precisa saber o que o CRM recusa | Documentar; devolver `failures[{name, code, message}]` estável | `ok:true` com `attached`/`failed` coerentes; códigos de falha estáveis (`too_large`, `mime_not_allowed`, `too_many`) | Enviar 11 arquivos, 1 acima do limite e 1 de MIME recusado: resposta `attached`, `failed` e `failures[]` conferem com o que ficou no chamado |
| P6 | **`GET .../timeline` mostra `attachments[].eventId`** e o link para baixar? A URL `url`/`file_url` exige a mesma chave? Há como **apagar/ligar depois** um anexo órfão (`eventId: null`) ou editar o follow-up (`PUT .../timeline/{followupId}`: que campos aceita)? | Se o passo 1 funciona e o passo 2 falha, sobra follow-up sem anexo; se o passo 2 sai sem `followupId`, sobra anexo órfão | Aceitar `followupId` também por campo no corpo e devolver `400` claro quando faltar; endpoint para listar/apagar órfãos do chamado | `GET timeline` com `attachments[]` por follow-up; `DELETE` ou `PUT` documentado para corrigir | Fluxo completo e conferência pela timeline; forçar falha do passo 2 e mostrar como o CRM limpa/repara |
| P7 | Existe **webhook de saída** (ou `GET` incremental) para mudança de chamado: status, novo follow-up, anexo? Hoje não há, e o OMNIRA **consulta** o status (cerca de 10 min, `docs/ops/K3G-CRM-HOMOLOGATION.md` J7) | Tempo real e menos carga nos dois lados | Se não houver webhook: `GET /api/support/tickets?updatedSince=<ISO>` ordenado e paginado | Webhook assinado (HMAC sobre o corpo cru) com `ticketId`, `eventType`, `occurredAt`, **sem conteúdo**; ou o `GET` incremental | Mudar o status e criar um follow-up no CRM de homologação e ver o OMNIRA receber/achar os dois sem varrer tudo |
| P8 | Há **um passo só** (criar follow-up e anexar arquivos na mesma chamada)? Limites de taxa e timeout dessas rotas? | Duas chamadas deixam estado intermediário (follow-up sem arquivo). Uma só, com P2, fecha a ambiguidade | `POST .../attachments` aceitar também `content` e `isPrivate` quando não houver `followupId`, criando follow-up e anexos **na mesma transação** | `200 {ok, followup{id}, attached, failed, failures[], attachments[]}`; falha total não cria follow-up | Enviar texto + 2 arquivos numa chamada; derrubar a conexão no meio: ou tudo, ou nada |

| P9 | A **escrita em conversa de grupo pela API externa** (enviar texto/mídia, assumir, finalizar conversa de grupo) é **indispensável para a primeira migração** do Chatwoot? Quais fluxos do CRM hoje respondem em grupo? | Hoje a API externa só **lê** grupos (`GET /external/groups`, `/messages`, `/participants`; só nomes). Se for necessária, o OMNIRA fará uma extensão pequena reaproveitando o núcleo de envio (titularidade, claim/release, `Idempotency-Key`, escopo de grupos, mídias, eventos, auditoria); se não, o Workspace nativo e a leitura bastam | — | — | Lista de rotas do CRM (`/api/support/chatwoot/conversations/:id/messages|attachments|assign`) usadas em conversas de grupo no último mês |

## 3. O que o OMNIRA fará e não fará enquanto não houver resposta

| Já pode seguir | Fica bloqueado |
|---|---|
| Criar chamado, ler, listar, mudar status (já em uso) | Registrar follow-up e anexo em chamado existente (P1, P2, P4) |
| Espelhar só em **nota privada do próprio OMNIRA** o que o atendente quer guardar | Qualquer retry automático de `POST timeline`/`attachments` (P2, P3) |
| Cenários de homologação com **chave de teste e contato de teste** | Qualquer chamada à produção, chamado de empresa real ou mensagem a cliente real |

## 4. Como responder

Um arquivo `RESPOSTA-OMNIRA-TIMELINE-ANEXOS.md` no repositório do CRM, ou comentário aqui, com a tabela da seção 2 preenchida (SIM/NÃO/PARCIAL, evidência, contrato real) e, para cada NÃO, o prazo estimado da alteração mínima. Credenciais de homologação **não** vão no arquivo: combinar por canal separado.

## 5. Decisões do dono (2026-12-09) e pacote entregue ao CRM

Decisões que o CRM deve seguir (sem aliases nem endpoints paralelos):

1. **Contrato nativo atual.** Nota interna = `POST /api/v1/external/conversations/{id}/notes` com `{"text": "..."}` (escopo `message.note`). Template = `{ "id": ..., "params": ... }` do catálogo `GET /api/v1/external/templates` (`template.read`), tanto em `POST …/messages` quanto em `POST /external/conversations` (fora da janela de 24 h). O relatório de outubro descreve outro formato (`/messages` + `visibility`, `{name,language,components}`): **ele está errado**; o payload dele é recusado com 422 e nada sai ao cliente. O adaptador do CRM (`/api/support/chatwoot/*`) deve ser ajustado ao contrato nativo.
2. **Gateway de alertas** configurável por organização, operação e canal: pode usar o número do atendimento ou um número exclusivo (a K3G prefere número específico quando conveniente, sem ser obrigatório). Quem escolhe é a allowlist de canais da instalação (`channel_id`). Ao finalizar a conversa de alerta use `notify_protocol:false`.
3. **Erros** (contrato existente mantido): 401 credencial inválida; 403 sem escopo; 404 inexistente ou fora da visibilidade (indistinguíveis); 409 titularidade (`held_by_other`, `not_holder`); 412 `If-Match` desatualizado; 428 `If-Match` ausente onde exigido; 429 limite (`Retry-After`); 503 indisponibilidade temporária (`Retry-After`); 422 `window_closed` e validações. Tabela por rota: `docs/product/K3G-CRM-BIDIRECIONAL.md`, seção "Erros da API externa".
4. **Anexos/follow-up (OMNIRA → CRM):** o OMNIRA não confirma anexo achado só por nome, tamanho ou horário; um resultado incerto fica "pendente de reconciliação" e nada é reenviado sozinho. Por isso as respostas de P1–P6 (id externo confiável, `attachments[].eventId`, referência externa) decidem se haverá reconciliação automática comprovada.
5. **Poller de status:** liga só em LAB/homologação, com a credencial de homologação (P7 pergunta por webhook).

Pacote entregue (tudo em `docs/ops/crm-handoff/`, sem segredo; exemplos rotulados SIMULADO = handlers reais em Postgres efêmero, sem WAHA/Meta/CRM):

| Arquivo | Conteúdo |
|---|---|
| `omnira-external-v1.yaml` | OpenAPI atual da API externa (rotas implementadas, schemas, escopos, erros) — idêntico a `contracts/openapi/omnira-external-v1.yaml` |
| `EXEMPLOS-API-EXTERNA.md` | requisições e respostas reais (criar/reusar conversa, templates, texto, nota, grupos, claim/release/transfer/finalize, 401/403/404/409/412/429/503) |
| `README.md`, `ROTEIRO-DE-TESTE.md`, `PARA-O-DONO.md` | guia de integração, roteiro de teste, decisões |
| este arquivo | perguntas P1–P9 com alteração mínima e cenário de validação |
| `../../product/K3G-CRM-BIDIRECIONAL.md` | verificação por item (FUNCIONA-PROVADO/AUSENTE), matriz Chatwoot→OMNIRA, tabela de erros |

Evidência de testes: `scripts/test-integration-one.sh ./internal/external/adapters` completo PASS (`/data/cafegpt/tmp/omnira-evidence/rc1-final-94c4ef4a/ext-adapters-ee.log`); jornadas J00–J20 + J23 22/22 no commit `94c4ef4a` (`rc1-final-94c4ef4a/journeys.log`; WAHA/CRM simulados).
