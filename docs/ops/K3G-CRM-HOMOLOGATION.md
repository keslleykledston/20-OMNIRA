# K3G CRM — homologação (P0)

Arquitetura e lacunas: `docs/architecture/K3G-CRM-INTEGRATION.md`. Este roteiro separa duas coisas que **não** se confundem:

| | Teste de contrato (já feito) | Homologação real (pendente) |
|---|---|---|
| Contra o quê | servidor HTTP **falso** (FIXTURE) com os formatos já observados ao vivo | o CRM K3G em ambiente de **homologação** |
| Prova | que o OMNIRA monta as chamadas certas e reage certo a respostas, quedas e timeouts | que o CRM real responde como o fixture supõe (lista, `name`, status) |
| Onde | `k3g_ticketing_list_test.go`, `internal/hub/adapters/k3g_crm_integration_test.go` | este roteiro, executado com o dono |
| Rótulo | FIXTURE / POSTGRES / HTTP VERIFIED | só depois de executado: VERIFIED LIVE (homologação) |

**Proibido nesta etapa:** token de produção, chamar a API de produção, criar chamado em empresa real, mensagem WhatsApp real para cliente.

## 1. Pedido ao dono / equipe do CRM (BLOCKED_EXTERNAL até responder)

1. **Ambiente de homologação** do K3G CRM (URL base separada da produção) ou, se não existir, uma organização de teste isolada na produção com
   aceite escrito do dono.
2. **Token de teste de escopo mínimo** dessa organização: ler empresas, ler chamados, criar chamado, mudar status e, para a nota (§5), escrever no
   `timeline` do chamado. Sem usuários, dispositivos, financeiro. Validade curta; revogável. A credencial é a chave de API opaca do CRM
   (Configurações → Tokens), a mesma que o conector já usa como Bearer: não há outra autenticação. **As permissões dessa chave sobre `timeline` e
   `attachments` NÃO estão provadas: a confirmar no CRM de homologação** (nenhum escopo foi assumido).
3. **Dados de teste**: uma empresa de teste (id e nome; CNPJ se o diretório expuser), um contato de teste, um chamado de teste já aberto (status 4),
   e permissão para criar e resolver chamados nela.
4. **Eventos**: confirmar que não há webhook de saída (o OpenAPI v1.61.1 não tem). Se houver plano, responder a proposta do §7 do documento de
   arquitetura (webhook assinado, `Idempotency-Key`/`externalReference`, `updatedAfter` real, schemas tipados).
5. **Confirmar o formato da lista** `GET /api/support/tickets?companyId=&status=`: nome da chave do array (supomos `tickets`) e campo do título
   (supomos `name`). Até a confirmação, o adaptador falha fechado se a chave não vier.

## 2. Preparação (operador OMNIRA, ambiente LAB)

- Tenant de teste no OMNIRA (nunca um tenant de cliente). Conexão ERP `k3g_crm` com a URL e o token de **homologação**, pela tela de integrações
  (credencial cifrada; nunca em arquivo, fila ou log). A URL tem de ser **https e pública**; se a homologação do CRM estiver em rede privada,
  o operador libera só aquele tenant: `OMNIRA_CRM_PRIVATE_ALLOW=<tenant_id>=<cidr>` (api e worker). Nunca `OMNIRA_CRM_ALLOW_HTTP` fora do LAB local.
- Grupo WhatsApp de teste ligado à empresa de teste (Grupos → empresa), número de teste já homologado
  (`docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`).
- Worker com `OMNIRA_TICKET_STATUS_POLL_ENABLED=true` **só no LAB**.

## 3. Roteiro das jornadas reais

Registrar para cada passo: horário, quem, id do chamado, resposta HTTP, print. Qualquer divergência para e vira registro.

| # | Jornada | Como | Esperado |
|---|---|---|---|
| J1 | Conexão | Integrações → testar conexão | OK; nenhum token na tela ou no log |
| J2 | Diretório | escolher empresa no seletor | a empresa de teste aparece |
| J3 | Contexto do grupo | abrir a conversa do grupo; `GET …/crm/context` | `identified`, empresa de teste, o chamado de teste (status 4) em `open_tickets` — **confirma a chave da lista e `name`** |
| J4 | Empresa errada | abrir chamado do grupo para outra empresa | `422 COMPANY_NOT_LINKED_TO_GROUP`, nada criado no CRM |
| J5 | Chamado da demanda | criar ocorrência no atendimento; abrir chamado para ela | 201; um único chamado no CRM, `companyId` da empresa de teste |
| J6 | Repetição | clicar de novo / outra chave | `409 TICKET_ALREADY_LINKED`; nenhum chamado novo no CRM |
| J7 | Mudança no CRM | resolver o chamado no CRM (status 5) | em até ~10 min a timeline da conversa mostra "Chamado X mudou para Resolvido no CRM" |
| J8 | Tarefa ≠ chamado | concluir uma tarefa da ocorrência | o chamado no CRM não muda |
| J9 | Fechar sem chamado | encerrar outro atendimento sem chamado | fecha normalmente |
| J10 | CRM indisponível | trocar a URL da conexão de teste por uma inválida | contexto com `crm_available=false`, mensagens e atendimento seguem; restaurar |
| J11 | Delegado do Hub | agente do Hub com `chamados` + `service.read` repete J5 | 201; o agente nunca vê a credencial |
| J12 | Timeout (opcional, só se o CRM tiver como simular) | — | `409 TICKET_RECONCILIATION_REQUIRED`, reconciliação pela tela; nunca retry automático |

## 4. Critério de aceite

J1–J11 executados com evidência, nenhum chamado duplicado no CRM, nenhum token exposto, formato da lista confirmado (ou o adaptador ajustado e o
FIXTURE atualizado). Só então o estado passa de FIXTURE para VERIFIED LIVE (homologação). Produção continua exigindo a decisão do dono.

## Poller em homologação

`OMNIRA_TICKET_STATUS_POLL_ENABLED` continua `false` em todo padrão (código, `docker-compose.yml`); ligar só no worker do LAB, com tenant de teste. O que foi verificado
(Postgres real + CRM **FIXTURE** `fakeK3G`; nada foi lido do CRM real) e a prova de cada ponto:
1. **Isolamento por tenant:** lista em sessão de plataforma só ids; cada tenant é lido em sessão de sistema **dele**. `TestK3GPollerReadsEachOrganizationWithItsOwnCredentialOnly`, `TestK3GPollerATenantWhoseSessionFailsBacksOffAndTheOtherIsRead`, `TestPollerATenantWhoseSessionFailsDoesNotStarveAnother`.
2. **Autorização:** só `GET /api/support/tickets/{id}` (leitura), com o token **da organização** (conexão `k3g_crm` cifrada); sem credencial = sem leitura e sem fallback global. Provas: o mesmo teste (cada CRM recebe só o `Bearer` do seu tenant; sem `secret_ref` o ticket entra em backoff e o outro tenant é lido), `TestK3GTicketingRuntimeResolverNoGlobalFallback`. Provedor ou id divergente do vínculo é recusado (`ErrProviderMismatch`/`ErrExternalIDMismatch`).
3. **Carga:** a cada 5 min, lote de 50, só tickets abertos/não resolvidos (códigos 5 e 6 saem), não sincronizados há 5 min. `TestK3GPollerTickIsBoundedByTheBatchAndTheMinimumAge` (defaults + lote + idade mínima). Custo ~1 GET por ticket aberto a cada 5 min.
4. **Backoff:** 5 min x 2^falhas, teto 6 h, zerado na leitura boa; ticket em backoff não chama o CRM. `TestK3GPollerCRMDownBacksOffOnTheDocumentedScheduleAndRecovers` (5, 10, 20, 40, 80, 160, 320, 360, 360 min medidos no banco), `TestK3GPollerFailuresBackOffAndDoNotStarveTheOthers` (50 falhando não ocupam o lote).
5. **Falha do CRM:** CRM fora/404/credencial inválida só contam `Failed`, mantêm a projeção como estava e não derrubam o worker nem tocam em mensagens/atendimento (mesmos testes); log só com o código do erro (`TestErrorCodeNeverCarriesTheProvidersText`). `TestK3GGroupJourneyWithAFakeCRM` prova a mudança de status na timeline.
**Condições para ligar na homologação:** conexão `k3g_crm` de homologação (https público ou `OMNIRA_CRM_PRIVATE_ALLOW` por tenant), tenant de teste, `OMNIRA_CREDENTIALS_KEY` no worker, e acompanhar `ticket status poll: checked/changed/failed` nos logs na jornada J7. **Não provado:** o CRM real (formato real da lista e do ticket, latência, limites de taxa do CRM); produção continua dependendo da decisão do dono.

## 5. Nota no chamado do CRM (FIXTURE até executar contra o CRM de homologação)

Estado: **FIXTURE**. O conector (`k3g_ticketing_note_test.go`) e a rota (`internal/hub/adapters/serving_erp_note_integration_test.go`, Postgres real) foram
provados só contra um servidor HTTP **falso** que imita o contrato enviado pela equipe do CRM (`POST /api/support/tickets/{id}/timeline`,
`{"content","isPrivate"}`, resposta `{"ok":true,"followup":{"id","eventId",...}}`). Isso **não** prova que o CRM real, de homologação ou de produção,
responde assim. Não declarar homologado antes de executar o roteiro abaixo.

Ambientes do CRM: produção `https://api.k3gsolutions.com.br`; **homologação `https://api-homol.k3gsolutions.com.br`** (só este, nesta etapa; o OMNIRA
nunca é apontado para a produção para testar a nota).

Contrato e o que o OMNIRA faz com ele:

- O CRM **não documenta idempotência** para o `timeline`. A nota é tratada como **não idempotente**: uma tentativa registrada antes do envio
  (`ticket_external_note_attempts`, migration 000234: ator, chamado, hash e tamanho do texto, privado sim/não, resultado; **nunca o texto**), um único
  pedido, nunca repetido automaticamente.
- Resultado **incerto** (timeout, erro de rede depois de enviar, 5xx/429, 2xx ilegível, redirecionamento) = `NOTE_OUTCOME_UNCERTAIN`: a tela diz
  "Não foi possível confirmar se a nota chegou. Confira o chamado no CRM antes de reenviar." e só reenvia por decisão explícita da pessoa (chave nova).
- O `followup.id` devolvido fica na tentativa (`external_followup_id`), para a fatia de anexos reutilizar sem recriar o follow-up. **Anexos estão fora
  desta fatia** (`POST …/attachments` não é chamado).
- Permissão: a mesma do status do chamado, `ticket.update` (agente do Hub só com a chave na concessão). Sem chave nova.

Preparação: empresa de teste e **chamado de teste** no CRM de homologação, ligado a uma conversa do tenant de teste do OMNIRA (J5); token de escopo
mínimo (§1.2). A conversa precisa estar atribuída a quem vai testar.

| # | Jornada | Como | Esperado |
|---|---|---|---|
| N1 | Nota interna | painel do chamado → "Adicionar nota ao chamado", Interna, enviar | "Nota enviada ao chamado."; no CRM a nota aparece **privada** no chamado de teste; uma única nota; linha na timeline da conversa ("adicionou uma nota interna") sem o texto |
| N2 | Nota pública | idem, Pública | aparece pública no CRM; o aviso "visível para o cliente" estava na tela |
| N3 | Duplo clique | clicar duas vezes em Enviar | uma única nota no CRM |
| N4 | Mesma nota em outra aba | enviar o mesmo texto de outra aba em até 30 s | `NOTE_DUPLICATE`; uma única nota no CRM |
| N5 | Texto vazio / acima de 8000 | tentar enviar | botão desabilitado; nada chega ao CRM |
| N6 | Sem a chave | agente do Hub sem `ticket.update` | a ação nem aparece; `403` se forçada |
| N7 | Token sem escopo de escrita no timeline | trocar por um token só de leitura | `NOTE_REJECTED` (422), nada gravado; **registrar o código HTTP que o CRM devolveu** |
| N8 | Resultado incerto (só se o CRM tiver como simular timeout/5xx) | — | "Resultado incerto"; conferir no CRM; só então "Já conferi, enviar de novo" |
| N9 | Chamado inexistente no CRM | apontar a conversa para um id que não existe | `NOTE_REJECTED`; nada gravado |

A confirmar no CRM de homologação (hoje suposições do FIXTURE): o código HTTP exato de token sem permissão (401 ou 403) e de chamado inexistente (404);
se `isPrivate` é obrigatório; se o CRM limita o tamanho do `content` (o OMNIRA limita a 8000 caracteres por conta própria); se `followup.id` e
`followup.eventId` são sempre iguais; se um mesmo texto enviado duas vezes cria duas notas (assumido que sim).

Aceite: N1–N7 com evidência (horário, quem, id do chamado, resposta HTTP, print), nenhuma nota duplicada no CRM, nenhum token exposto.

## 6. Follow-up com anexos ("Adicionar ao chamado") (FIXTURE até executar contra o CRM de homologação)

Estado: **FIXTURE**. Nada desta seção foi executado contra o CRM real, de homologação ou de produção. O conector
(`internal/tool/connectors/k3g_ticketing_attachments_test.go`), o caso de uso (`internal/tickets/application/add_external_ticket_followup_test.go`) e a
rota com Postgres real (`internal/hub/adapters/serving_erp_followup_integration_test.go`, `TestFollowupWithFiles...`) foram provados só contra um servidor
HTTP **falso** que imita o contrato enviado pela equipe do CRM. Não declarar homologado antes de executar o roteiro abaixo no `api-homol`.

O que a ação faz: cria **um** registro no chamado do CRM ligado à conversa (`POST /api/support/tickets/{id}/timeline`, o mesmo da nota) e, em seguida, envia
os arquivos escolhidos (`POST /api/support/tickets/{id}/attachments`, multipart, com `followupId` **primeiro**, no máximo 10 arquivos por pedido, 25 MiB por
arquivo, 50 MiB por pedido). **Nada vai ao WhatsApp.** Migration `000235` (`ticket_external_followup_files` + contadores e decisão manual em
`ticket_external_note_attempts`). Rotas: `POST .../ticket/followup`, `GET .../ticket/followup/{attempt_id}`, `POST .../retry-files`, `POST .../reconcile`
(`contracts/openapi/omnira-v1.yaml`). Permissão: `ticket.update` (agente do Hub só com a chave na concessão, e `media.read` para os arquivos).

Regras (cada uma tem teste):

- O follow-up é criado **uma vez**; o id fica na tentativa e é reutilizado. Arquivo **confirmado nunca é reenviado**. Só há reenvio por clique explícito
  em "Tentar de novo estes arquivos", para o **mesmo** `followupId`, e só de arquivo `rejeitado` ou `não associado`.
- Um arquivo só é **confirmado** se o CRM o listar com `eventId` igual ao `followupId`. `ok:true` sozinho não prova nada: `eventId` nulo ou de outro
  registro = **NÃO ASSOCIADO**.
- Resultado **incerto** (timeout, erro de rede, 5xx/429, 2xx ilegível, redirecionamento) **nunca** é repetido sozinho. Vira `INCERTO` e só sai por decisão
  de uma pessoa ("Conferir no CRM": "está no CRM" / "não está no CRM"), gravada e auditada (quem, quando, o quê; nunca o conteúdo).
- Se o follow-up em si ficou incerto, **os arquivos não são enviados** (não há id para anexar). Depois de "não está no CRM", um novo envio é uma ação
  explícita com chave nova. Depois de "está no CRM", os arquivos que faltarem são anexados **à mão** no CRM.
- O `followupId` nunca atravessa chamados: se a conversa foi religada a outro chamado, o reenvio é recusado **antes** de enviar (`ATTEMPT_OTHER_TICKET`).
- Só arquivo **limpo** do pipeline de mídia (ADR-0016), de tipo permitido, lido em streaming e com o mesmo hash; quarentena, infectado, não verificado,
  indisponível ou tipo fora da lista = recusa **antes** de gravar ou enviar qualquer coisa. Nenhuma URL é exposta; o nome enviado é gerado
  (`imagem-20261209-143200-1.png`), nunca o do remetente nem telefone/JID. As mensagens e os arquivos precisam ser da conversa e da empresa (a seleção é
  validada no servidor).
- O texto nunca é gravado nem auditado (a auditoria guarda contagens, tamanhos e hash). A linha da timeline da conversa diz "com N anexos", sem texto nem nome.
- Padrão **Interna**; "Pública" avisa que o cliente vê no CRM.

**Pendências conhecidas (dependem do CRM de homologação ou de decisão):**

1. **A leitura da timeline existe no contrato** (`GET /api/support/tickets/{id}/timeline`, no OpenAPI 1.61.1; `docs/architecture/K3G-CRM-INTEGRATION.md` §1.1
   registra uma leitura ao vivo, chamado 28180, com `id`, `eventId`, `author`, `date`, `type`, `content`, `isPrivate`, `attachments`). O que **não** está
   confirmado é o **envelope da lista** (o OpenAPI diz só `JsonValue`) e as chaves dos itens de `attachments`. "Conferir no CRM" lê essa timeline
   primeiro (§6.1), mas **a leitura só dá um veredito**: nada é confirmado por semelhança (nome, tamanho, horário ou texto). Só um identificador que o CRM já nos
   devolveu e que reaparece na timeline comprova; o resto fica **pendente de reconciliação** até uma pessoa confirmar o candidato ("Confirmo que é este", auditado)
   ou dizer que não está lá.
2. O formato exato de `failures[]` e de `attachments[]` na resposta do upload é inferido do contrato (a casagem é por **nome do arquivo**; nomes gerados e
   únicos por pedido). Confirmar no `api-homol`, inclusive o que acontece com o mesmo nome em dois pedidos.
3. Tempo-limite do upload: 3 minutos por pedido (`uploadTimeout`). Confirmar se o CRM aguenta 25 MiB nesse prazo.
4. O pedido inteiro roda numa transação (como a nota). Se o banco falhar **depois** de o CRM criar o follow-up, o id pode não ser gravado e o registro existir no CRM sem
   o OMNIRA saber (mesma limitação da nota): se a tela não mostrar um resultado claro, conferir o chamado no CRM antes de enviar de novo.
5. A tela usa sempre o chamado **vinculado** à conversa; escolher outro chamado não é suportado (o servidor nunca recebe o id do chamado do cliente).

| # | Jornada | Como | Esperado |
|---|---|---|---|
| A1 | Follow-up só com texto | painel do chamado, "Adicionar ao chamado (mensagens e arquivos)", citar 1 mensagem, Interna, confirmar | um registro **interno** no chamado de teste; nenhum upload; linha na timeline da conversa sem texto |
| A2 | Follow-up com 1 imagem | marcar uma imagem limpa, confirmar | registro + imagem; resultado "Enviado"; o upload levou `followupId` e o arquivo veio do pipeline |
| A3 | Upload ligado ao registro | abrir o chamado no CRM | o arquivo aparece **no registro criado** (não solto no chamado); `eventId` = id do registro |
| A4 | Vários arquivos | 3 arquivos (imagem, PDF, áudio) | um único registro; 3 anexos nele; "Enviado" em cada um |
| A5 | Falha parcial | incluir um arquivo que o CRM recuse (tipo ou tamanho) | os outros "Enviado"; o recusado "Rejeitado" com o motivo; **registrar o formato real de `failures[]`** |
| A6 | Tentar de novo | "Tentar de novo estes arquivos" | só o recusado vai, ao **mesmo** registro; nenhum registro novo; os já enviados não repetem |
| A7 | Timeout do upload | só se o CRM tiver como simular (ou cortar a rede no meio) | arquivos "Pendente de reconciliação"; nada reenviado sozinho; "Conferir no CRM" dá só um veredito (provável / não encontrado / ambíguo / ilegível) e **não** confirma nada; só a pessoa confirma ("Confirmo que é este") ou diz "não está no CRM" |
| A8 | Duplicação | duplo clique em Confirmar; mesma chave em outra aba | um único registro e um único upload no CRM |
| A9 | Atendimento delegado (Hub) | agente do Hub **com** `ticket.update` e `media.read` | funciona, com auditoria do agente; **sem** `ticket.update`: a ação não aparece e `403` se forçada; sem `media.read`: arquivo recusado, nada enviado |
| A10 | Revogação | revogar a concessão e tentar enviar/reenviar | `403`/`404`; nada chega ao CRM |
| A11 | CRM indisponível | CRM fora do ar ao confirmar | "Pendente de reconciliação (resultado incerto)" (nada confirmado), os arquivos não vão; sem repetição automática; "Conferir no CRM" também falha: "ilegível", nada muda |
| A12 | Arquivo bloqueado | arquivo em quarentena ou infectado | a caixa de seleção vem desabilitada; se forçado, `422 ATTACHMENT_REFUSED` e nada gravado |

### 6.1 "Conferir no CRM": leitura da timeline, só veredito (FIXTURE até executar contra o CRM de homologação)

Estado: **FIXTURE**. Conector (`k3g_ticketing_timeline_test.go`), caso de uso (`reconcile_followup_by_read_test.go`, cenários C e D), armazenamento (Postgres real,
`followup_file_postgres_test.go`) e rota com Postgres real (`serving_erp_followup_read_integration_test.go`,
`scripts/test-integration-one.sh ./internal/hub/adapters 'TestFollowup|TestNoteOnTheCRM'`) foram provados só contra um servidor HTTP **falso**. A rota é
`POST .../reconcile`: `{"decision":"auto"}` lê; `exists` / `missing` / `candidate` são decisões **da pessoa**.

**Regra do dono (final):** não se confirma automaticamente um anexo ou registro achado só por nome (nem por tamanho, horário ou texto). Isso indica uma
correspondência **provável**, não identidade. Só identificador externo confiável comprova. Enquanto incerto, o resultado é **pendente de reconciliação**.
**Nunca se reenvia sozinho.**

Veredito da leitura (`read.result`; por arquivo em `read.files[].result`; o motivo é um código estável em `reason`):

| Veredito | Quando | O que muda |
|---|---|---|
| `proven` | um identificador que o OMNIRA **já tinha** reaparece: para arquivo, o id do anexo guardado a partir da resposta do upload aparece no item do follow-up (e o anexo não aponta outro `eventId`) | **só aqui** um arquivo vira `confirmed`. O follow-up com id já é `confirmed`; o item dele é achado pelo id devolvido ao OMNIRA |
| `probable_match` | arquivo com o mesmo **nome gerado** no item do follow-up (`NAME_MATCH`; `NAME_MATCH_NO_ID` se o CRM não lista id próprio), ou, num follow-up **sem id**, exatamente um item cuja impressão digital (tenant, chamado, visibilidade, texto, arquivos, recalculada do `content` e do `isPrivate` do item) é igual à da tentativa, dentro da janela (`CONTENT_FINGERPRINT_MATCH`) | **nada**: o candidato (id do CRM, data, tamanho do texto; nunca o texto) é gravado e a tentativa/arquivo fica **pendente de reconciliação** (`outcome_unknown` / `uncertain`). Nenhum id é adotado |
| `not_found` | nada que se pareça | **nada** (era `rejeitado`; agora fica pendente). É só uma dica: se o CRM reescrever o texto nunca casa |
| `ambiguous` | dois ou mais itens iguais, nome repetido, um candidato em lista cortada | nada |
| `unreadable` | a leitura falhou, formato desconhecido, lista cortada, item que não pôde ser comparado, item ausente | nada |

Regras (cada uma tem teste):

- **Só leitura.** Um `GET`, uma tentativa, mesma política de rede do conector. Nunca envia nada, nunca reenvia; mesma permissão e mesma porta das rotas do
  follow-up (`ticket.update` + dono da conversa ou `conversation.manage`); o chamado é sempre o da conversa.
- **Leitura estrita, falha fechada.** Aceita um array na raiz ou um objeto com **um** de `items` / `timeline`; qualquer outra coisa, JSON inválido, item que não
  é objeto, lista não vazia sem nenhum `id`/`eventId`, resposta acima de 4 MiB ou de 2000 itens é `UNEXPECTED_FORMAT` (nunca "lista vazia"). Só lê as chaves
  `id`, `eventId`, `content`, `isPrivate`, `attachments` (+ `date` se RFC 3339; em cada anexo: `id`, `name`, `eventId` se existir). Não há paginação no OpenAPI: lê só a
  primeira página e marca **cortada** se a resposta disser que há mais (`nextCursor`, `hasMore` ou `total` maior que a lista). Em lista cortada, "ausente" não prova nada.
- **Hoje um arquivo incerto quase nunca tem id guardado** (a resposta do upload se perdeu), então ele sai da leitura como `probable_match`/`not_found`, não como
  `proven`. `proven` para arquivo só ocorre quando o OMNIRA guardou o id do anexo (resposta recebida) e o CRM o lista de novo.
- **Candidato por texto (follow-up sem id):** aparam-se espaços das pontas e normalizam-se quebras de linha; mais nada. Item mais velho que a tentativa (data RFC 3339,
  5 min de folga) ou com id que já é de outra tentativa do mesmo chamado nunca é candidato. Zero candidatos → `not_found`; dois ou mais → `ambiguous`.
- **Decisão da pessoa** (`decision: "candidate"`): `{"scope":"followup","decision":"candidate","candidate_id":"…"}` ou
  `{"scope":"files","decision":"candidate","file_candidates":{"<arquivo>":"<id do anexo>"}}`. O id tem de ser **o candidato da última leitura** (`409 CANDIDATE_NOT_CURRENT`
  se mudou, se já foi decidido ou se outra tentativa do chamado já tem esse id). Grava quem e quando (`resolved_by_user_id` / `resolved_at`, e na linha de leitura
  `confirmed_by_user_id` / `confirmed_at`) e audita `ticket.followup_resolved` com `by_candidate` e os ids. O follow-up confirmado assim fica `confirmed_success`
  (`failure_code = MANUAL_CANDIDATE`); seus arquivos continuam sem ir: só "Tentar de novo estes arquivos" os envia, ao mesmo `followupId`.
  "Não está no CRM" (`missing`) mantém a opção explícita de enviar de novo (chave nova / mesmo registro).
- **Auditoria sem conteúdo:** `ticket.followup_read_checked` guarda ids (do chamado, do follow-up, do candidato), contagens, o veredito e a razão; nunca texto,
  nome de arquivo ou resposta do CRM. Migration `000236` (`ticket_external_followup_reads`, RLS/FORCE RLS, down reversível enquanto ninguém confirmou um candidato) guarda o
  último veredito e o candidato (id, data, tamanho), nunca o conteúdo.
- **Na tela:** rótulo **"Pendente de reconciliação"**; um provável aparece como "Parece que este item do CRM é o seu (provável, não comprovado)" com data e tamanho do
  texto (ou o nome do arquivo) e o botão **"Confirmo que é este"**.

Homologação (passos **H0–H6**, todos pendentes; marcar o que o `api-homol` devolveu):

| # | Passo | Esperado / a registrar |
|---|---|---|
| H0 | `GET /api/support/tickets/{id}/timeline` no chamado de teste (token de leitura, `curl`, **sem corpo**): **registrar o corpo real, apagando nomes e telefones** | **confirma o formato**: envelope da lista (array na raiz, `items`, `timeline` ou outro), chaves de cada item, se `isPrivate` e `content` vêm sempre, formato de `date`, forma dos itens de `attachments` (`id`, `name`; tem `size`/`mime`/`eventId`?), se há paginação (`nextCursor`/`page`) e o limite. Se o envelope for outro, o conector falha fechado ("não foi possível ler") até ser ajustado: **não** adaptar o conector sem registrar aqui |
| H1 | Criar o follow-up (A1) e ler de novo | o item novo aparece **uma vez**; o `id`/`eventId` é **o mesmo** que a resposta do `POST` devolveu (é isso que comprova); `content` igual ao enviado (ou como o CRM o reescreve: HTML? espaços? quebras de linha?); `isPrivate` correto |
| H2 | Cenário C: pedido `POST …/timeline` que o CRM grava e cuja resposta se perde (cortar a rede depois do envio) → "Conferir no CRM" | veredito **`probable_match`** com 1 candidato (data e tamanho do texto); a tentativa **continua** "Pendente de reconciliação", **sem** id adotado; **nenhum** `POST` novo; ao clicar "Confirmo que é este" vira "Enviado", com quem/quando gravados; se o `content` vier reescrito, vira `not_found`: registrar |
| H3 | Cenário D: upload gravado e resposta perdida → "Conferir no CRM" | arquivos listados no item aparecem como **`probable_match`** (só o nome), continuam "Pendente de reconciliação", **nenhum** upload novo; registrar o nome que o CRM mostra (igual ao gerado?) e **se o anexo da timeline traz `eventId`**; "Confirmo que é este" grava o id do anexo do CRM |
| H4 | Arquivo que o CRM nunca recebeu → "Conferir no CRM" | `not_found`; o arquivo **continua pendente** (não vira "Rejeitado"); só após "Não estão no CRM" aparece "Tentar de novo estes arquivos", que envia só esse, ao mesmo registro |
| H5 | Mesmo texto enviado duas vezes → "Conferir no CRM" no que se perdeu | `ambiguous` (2 candidatos): nada adotado, nada a confirmar |
| H6 | Token sem permissão de leitura da timeline | `unreadable`; registrar o código HTTP (401 ou 403) |

Até H0–H6 serem executadas o estado é **FIXTURE**: a leitura está provada só contra o servidor falso e **não** está homologada.

A confirmar no CRM de homologação (hoje suposições do FIXTURE): o código HTTP exato de token sem permissão (401 ou 403) e de chamado inexistente (404);
se `isPrivate` é obrigatório; se o CRM limita o tamanho do `content` (o OMNIRA limita a 8000 caracteres por conta própria); se `followup.id` e
`followup.eventId` são sempre iguais; se um mesmo texto enviado duas vezes cria duas notas (assumido que sim).

Aceite: N1–N7 com evidência (horário, quem, id do chamado, resposta HTTP, print), nenhuma nota duplicada no CRM, nenhum token exposto.

## 6. Follow-up com anexos ("Adicionar ao chamado") (FIXTURE até executar contra o CRM de homologação)

Estado: **FIXTURE**. Nada desta seção foi executado contra o CRM real, de homologação ou de produção. O conector
(`internal/tool/connectors/k3g_ticketing_attachments_test.go`), o caso de uso (`internal/tickets/application/add_external_ticket_followup_test.go`) e a
rota com Postgres real (`internal/hub/adapters/serving_erp_followup_integration_test.go`, `TestFollowupWithFiles...`) foram provados só contra um servidor
HTTP **falso** que imita o contrato enviado pela equipe do CRM. Não declarar homologado antes de executar o roteiro abaixo no `api-homol`.

O que a ação faz: cria **um** registro no chamado do CRM ligado à conversa (`POST /api/support/tickets/{id}/timeline`, o mesmo da nota) e, em seguida, envia
os arquivos escolhidos (`POST /api/support/tickets/{id}/attachments`, multipart, com `followupId` **primeiro**, no máximo 10 arquivos por pedido, 25 MiB por
arquivo, 50 MiB por pedido). **Nada vai ao WhatsApp.** Migration `000235` (`ticket_external_followup_files` + contadores e decisão manual em
`ticket_external_note_attempts`). Rotas: `POST .../ticket/followup`, `GET .../ticket/followup/{attempt_id}`, `POST .../retry-files`, `POST .../reconcile`
(`contracts/openapi/omnira-v1.yaml`). Permissão: `ticket.update` (agente do Hub só com a chave na concessão, e `media.read` para os arquivos).

Regras (cada uma tem teste):

- O follow-up é criado **uma vez**; o id fica na tentativa e é reutilizado. Arquivo **confirmado nunca é reenviado**. Só há reenvio por clique explícito
  em "Tentar de novo estes arquivos", para o **mesmo** `followupId`, e só de arquivo `rejeitado` ou `não associado`.
- Um arquivo só é **confirmado** se o CRM o listar com `eventId` igual ao `followupId`. `ok:true` sozinho não prova nada: `eventId` nulo ou de outro
  registro = **NÃO ASSOCIADO**.
- Resultado **incerto** (timeout, erro de rede, 5xx/429, 2xx ilegível, redirecionamento) **nunca** é repetido sozinho. Vira `INCERTO` e só sai por decisão
  de uma pessoa ("Conferir no CRM": "está no CRM" / "não está no CRM"), gravada e auditada (quem, quando, o quê; nunca o conteúdo).
- Se o follow-up em si ficou incerto, **os arquivos não são enviados** (não há id para anexar). Depois de "não está no CRM", um novo envio é uma ação
  explícita com chave nova. Depois de "está no CRM", os arquivos que faltarem são anexados **à mão** no CRM.
- O `followupId` nunca atravessa chamados: se a conversa foi religada a outro chamado, o reenvio é recusado **antes** de enviar (`ATTEMPT_OTHER_TICKET`).
- Só arquivo **limpo** do pipeline de mídia (ADR-0016), de tipo permitido, lido em streaming e com o mesmo hash; quarentena, infectado, não verificado,
  indisponível ou tipo fora da lista = recusa **antes** de gravar ou enviar qualquer coisa. Nenhuma URL é exposta; o nome enviado é gerado
  (`imagem-20261209-143200-1.png`), nunca o do remetente nem telefone/JID. As mensagens e os arquivos precisam ser da conversa e da empresa (a seleção é
  validada no servidor).
- O texto nunca é gravado nem auditado (a auditoria guarda contagens, tamanhos e hash). A linha da timeline da conversa diz "com N anexos", sem texto nem nome.
- Padrão **Interna**; "Pública" avisa que o cliente vê no CRM.

**Pendências conhecidas (dependem do CRM de homologação ou de decisão):**

1. **A leitura da timeline existe no contrato** (`GET /api/support/tickets/{id}/timeline`, no OpenAPI 1.61.1; `docs/architecture/K3G-CRM-INTEGRATION.md` §1.1
   registra uma leitura ao vivo, chamado 28180, com `id`, `eventId`, `author`, `date`, `type`, `content`, `isPrivate`, `attachments`). O que **não** está
   confirmado é o **envelope da lista** (o OpenAPI diz só `JsonValue`) e as chaves dos itens de `attachments`. "Conferir no CRM" lê essa timeline
   primeiro (§6.1), mas **a leitura só dá um veredito**: nada é confirmado por semelhança (nome, tamanho, horário ou texto). Só um identificador que o CRM já nos
   devolveu e que reaparece na timeline comprova; o resto fica **pendente de reconciliação** até uma pessoa confirmar o candidato ("Confirmo que é este", auditado)
   ou dizer que não está lá.
2. O formato exato de `failures[]` e de `attachments[]` na resposta do upload é inferido do contrato (a casagem é por **nome do arquivo**; nomes gerados e
   únicos por pedido). Confirmar no `api-homol`, inclusive o que acontece com o mesmo nome em dois pedidos.
3. Tempo-limite do upload: 3 minutos por pedido (`uploadTimeout`). Confirmar se o CRM aguenta 25 MiB nesse prazo.
4. O pedido inteiro roda numa transação (como a nota). Se o banco falhar **depois** de o CRM criar o follow-up, o id pode não ser gravado e o registro existir no CRM sem
   o OMNIRA saber (mesma limitação da nota): se a tela não mostrar um resultado claro, conferir o chamado no CRM antes de enviar de novo.
5. A tela usa sempre o chamado **vinculado** à conversa; escolher outro chamado não é suportado (o servidor nunca recebe o id do chamado do cliente).

| # | Jornada | Como | Esperado |
|---|---|---|---|
| A1 | Follow-up só com texto | painel do chamado, "Adicionar ao chamado (mensagens e arquivos)", citar 1 mensagem, Interna, confirmar | um registro **interno** no chamado de teste; nenhum upload; linha na timeline da conversa sem texto |
| A2 | Follow-up com 1 imagem | marcar uma imagem limpa, confirmar | registro + imagem; resultado "Enviado"; o upload levou `followupId` e o arquivo veio do pipeline |
| A3 | Upload ligado ao registro | abrir o chamado no CRM | o arquivo aparece **no registro criado** (não solto no chamado); `eventId` = id do registro |
| A4 | Vários arquivos | 3 arquivos (imagem, PDF, áudio) | um único registro; 3 anexos nele; "Enviado" em cada um |
| A5 | Falha parcial | incluir um arquivo que o CRM recuse (tipo ou tamanho) | os outros "Enviado"; o recusado "Rejeitado" com o motivo; **registrar o formato real de `failures[]`** |
| A6 | Tentar de novo | "Tentar de novo estes arquivos" | só o recusado vai, ao **mesmo** registro; nenhum registro novo; os já enviados não repetem |
| A7 | Timeout do upload | só se o CRM tiver como simular (ou cortar a rede no meio) | arquivos "Pendente de reconciliação"; nada reenviado sozinho; "Conferir no CRM" dá só um veredito (provável / não encontrado / ambíguo / ilegível) e **não** confirma nada; só a pessoa confirma ("Confirmo que é este") ou diz "não está no CRM" |
| A8 | Duplicação | duplo clique em Confirmar; mesma chave em outra aba | um único registro e um único upload no CRM |
| A9 | Atendimento delegado (Hub) | agente do Hub **com** `ticket.update` e `media.read` | funciona, com auditoria do agente; **sem** `ticket.update`: a ação não aparece e `403` se forçada; sem `media.read`: arquivo recusado, nada enviado |
| A10 | Revogação | revogar a concessão e tentar enviar/reenviar | `403`/`404`; nada chega ao CRM |
| A11 | CRM indisponível | CRM fora do ar ao confirmar | "Pendente de reconciliação (resultado incerto)" (nada confirmado), os arquivos não vão; sem repetição automática; "Conferir no CRM" também falha: "ilegível", nada muda |
| A12 | Arquivo bloqueado | arquivo em quarentena ou infectado | a caixa de seleção vem desabilitada; se forçado, `422 ATTACHMENT_REFUSED` e nada gravado |

### 6.1 "Conferir no CRM": leitura automática da timeline (FIXTURE até executar contra o CRM de homologação)

Estado: **FIXTURE**. Conector (`k3g_ticketing_timeline_test.go`), caso de uso (`reconcile_followup_by_read_test.go`, cenários C e D) e rota com Postgres real
(`serving_erp_followup_read_integration_test.go`, `scripts/test-integration-one.sh ./internal/hub/adapters 'TestFollowup|TestNoteOnTheCRM'`) foram provados só contra
um servidor HTTP **falso**. A rota é a mesma de antes: `POST .../reconcile` com `{"decision":"auto"}` (`exists`/`missing` continuam sendo a decisão da pessoa).

Regras (cada uma tem teste):

- **Só leitura.** Um `GET`, uma tentativa, mesma política de rede do conector. Nunca envia nada, nunca reenvia; mesma permissão e mesma porta das rotas do
  follow-up (`ticket.update` + dono da conversa ou `conversation.manage`); o chamado é sempre o da conversa; auditoria `ticket.followup_read_checked` só com
  ids, contagens e o veredito (nunca texto, nome de arquivo ou resposta do CRM).
- **Leitura estrita, falha fechada.** Aceita um array na raiz ou um objeto com **um** de `items` / `timeline`; qualquer outra coisa, JSON inválido, item que não
  é objeto, lista não vazia sem nenhum `id`/`eventId`, resposta acima de 4 MiB ou de 2000 itens é `UNEXPECTED_FORMAT` (nunca "lista vazia"). Só lê as chaves
  `id`, `eventId`, `content`, `isPrivate`, `attachments` (+ `date` se RFC 3339). Não há paginação no OpenAPI: lê só a primeira página e marca **cortada** se a
  resposta disser que há mais (`nextCursor`, `hasMore` ou `total` maior que a lista). Em lista cortada, "ausente" não prova nada.
- **Follow-up com id e arquivos incertos:** acha o item cujo `id` ou `eventId` é o id guardado. Arquivo listado ali **com id próprio do CRM** → confirmado
  (`match: name`, "provável": a casagem é pelo **nome gerado**, uma inferência, e o id do anexo no CRM é guardado). Arquivo ausente de um item que **lista** seus
  anexos, em lista não cortada → "não encontrado": vira `rejeitado` (`NOT_FOUND_IN_CRM`) e **só** sai por "Tentar de novo estes arquivos" (ação explícita, só
  esse arquivo, mesmo `followupId`). Item sem a chave `attachments`, item ausente, dois itens com o id, arquivo sem id próprio ou nome repetido: nada é decidido.
- **Follow-up sem id (a resposta se perdeu):** o OMNIRA não guarda o texto, só a impressão digital (tenant, chamado, visibilidade, texto, arquivos). Cada item
  vira candidato **só** se a mesma impressão, recalculada com o `content` e o `isPrivate` do item, for igual à da tentativa (aparam-se espaços das pontas e
  normalizam-se quebras de linha; mais nada). **Exatamente um** candidato (e lista não cortada, e nenhum item que não pôde ser comparado) → adota o id do
  CRM, a tentativa vira confirmada e os arquivos (que nunca foram enviados) podem ser enviados por pedido explícito. **Zero** → "não encontrado", **só uma
  dica**: se o CRM reescrever o texto (HTML, espaços) nenhum item casa nunca, então nada é gravado e a pessoa ainda confirma ("não está no CRM") antes de uma chave
  nova. **Dois ou mais** → ambíguo. Item mais velho que a tentativa (data RFC 3339, com 5 min de folga) ou com id que já é de outra tentativa do mesmo chamado
  nunca é candidato.
- **Falha** (5xx, timeout, credencial, formato) → "não foi possível ler": nada muda e a decisão manual continua aberta.

Homologação (passos **H0–H6**, todos pendentes; marcar o que o `api-homol` devolveu):

| # | Passo | Esperado / a registrar |
|---|---|---|
| H0 | `GET /api/support/tickets/{id}/timeline` no chamado de teste (token de leitura, `curl`, **sem corpo**): **registrar o corpo real, apagando nomes e telefones** | **confirma o formato**: envelope da lista (array na raiz, `items`, `timeline` ou outro), chaves de cada item, se `isPrivate` e `content` vêm sempre, formato de `date`, forma dos itens de `attachments` (`id`, `name`; tem `size`/`mime`/`eventId`?), se há paginação (`nextCursor`/`page`) e o limite. Se o envelope for outro, o conector falha fechado ("não foi possível ler") até ser ajustado: **não** adaptar o conector sem registrar aqui |
| H1 | Criar o follow-up (A1) e ler de novo | o item novo aparece **uma vez**; `content` igual ao enviado (ou como o CRM o reescreve: HTML? espaços? quebras de linha?); `isPrivate` correto |
| H2 | Cenário C: pedido `POST …/timeline` que o CRM grava e cuja resposta se perde (cortar a rede depois do envio) → "Conferir no CRM" | acha 1 item, adota o id, vira "Enviado"; **nenhum** `POST` novo; se o `content` vier reescrito, vira "não encontrado": registrar e **não** liberar a leitura automática de follow-up sem id |
| H3 | Cenário D: upload gravado e resposta perdida → "Conferir no CRM" | arquivos listados no item viram "Enviado" com o id do anexo; **nenhum** upload novo; registrar o nome que o CRM mostra (igual ao gerado?) |
| H4 | Arquivo que o CRM nunca recebeu → "Conferir no CRM" | "não encontrado"; "Tentar de novo estes arquivos" envia só esse, ao mesmo registro |
| H5 | Mesmo texto enviado duas vezes → "Conferir no CRM" no que se perdeu | ambíguo (2 candidatos): nada adotado |
| H6 | Token sem permissão de leitura da timeline | "não foi possível ler"; registrar o código HTTP (401 ou 403) |

Até H0–H6 serem executadas o estado é **FIXTURE**: a leitura automática está provada só contra o servidor falso e **não** está homologada.

A confirmar no CRM de homologação (hoje suposições do FIXTURE): se `eventId` volta sempre preenchido para arquivos associados; o código HTTP para
`followupId` inexistente (assumido 400/404); o limite real de tamanho e de quantidade por pedido; se um mesmo arquivo enviado duas vezes cria dois anexos
(assumido que sim); quanto tempo o upload leva.

Aceite: A1–A6 e A8–A10 com evidência (horário, quem, id do chamado, resposta HTTP, print do arquivo no registro), nenhum anexo duplicado no CRM, nenhum
token ou URL exposto. Até lá o estado é FIXTURE.
