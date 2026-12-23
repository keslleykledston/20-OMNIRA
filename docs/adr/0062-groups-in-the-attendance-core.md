# ADR-0062: Grupos no núcleo de atendimento

## Status
**Aceito para a branch `refactor/omnira-product-simplification` em 2026-12-08 (missão de simplificação). Não implantado.** Revoga a premissa do ADR-0015 de que grupos não têm fila nem ticket; mantém dele a ingestão, o arquivo frio, a privacidade de terceiros e a IA opcional (ADR-0055/0060).

## Contexto

O produto decidiu que grupos de WhatsApp são canais de negócio completos: fila, responsável, atendimento, várias demandas simultâneas e chamados. O benchmark (docs/product/MARKET-BENCHMARK.md) não encontrou concorrente que documente isso, e é o principal diferencial do OMNIRA.

Hoje o grupo vive fora de `conversations` (`wa_groups`, `wa_group_messages`). Toda a pilha de atendimento depende de `conversation_id`: fila, atribuição, sessão de serviço, delegação do Hub, escopo de setor, tickets, fechamento e API externa. Uma tentativa de ligar ocorrências direto ao grupo (commit 68b9f727, revertido) vazou por RLS de INSERT e por sessões delegadas.

## Decisão

1. **O grupo ganha uma conversa** (`conversations.conversation_kind = 'group'`, `wa_group_id` → `wa_groups`), em vez de uma pilha paralela em `wa_groups`. `wa_groups` guarda os metadados (empresa, finalidade, IA, estado de leitura). Uma conversa aberta por grupo; várias demandas são `service_cases`/`service_tasks`, não várias conversas.
2. **Visibilidade:** política RLS RESTRICTIVE `FOR ALL` em `conversations` e em toda tabela de serviço que pende de uma sessão, caso ou tarefa de grupo. Só lê ou escreve quem tem `group.read` na própria filiação, ou uma sessão de sistema. Gatilhos impedem pontes entre caso de grupo e sessão comum.
3. **Hub:** ~~grupos não são servidos por delegação nesta etapa~~. Desde a G4 (migration 000217), servidos só dentro de um escopo de grupo explícito: a chave `group.read` no teto do contrato E na concessão da pessoa, e o escopo de filas que o contrato já tem. Fechado por padrão. Ver "G4 — grupos pelo Hub".
4. **Automação:** conversas de grupo têm `automation_mode='none'`. Roteamento automático, flows, avisos de abertura e encerramento ficam fora. Desde a G2b só uma pessoa envia ao grupo, pelo composer.
5. **Estado de leitura** (`wa_groups.reading_state`: `pending`, `enabled`, `excluded`): distingue "ainda não classificado" de "excluído pelo admin". Captura de pendentes por empresa (`group_pending_capture`, desligada por padrão). Só grupos `enabled` alimentam IA, alertas, API externa e mídia.

## Etapas

| Etapa | Conteúdo | Estado |
|---|---|---|
| G0 | `reading_state` + captura de pendentes (migration 000211) | Implementado e testado em Postgres real |
| G1 | Conversa do grupo, RLS, guardas, `POST .../groups/{id}/attendance` (migration 000212, `OMNIRA_GROUP_CONVERSATIONS_ENABLED`) | Implementado e testado em Postgres real |
| G2 | Mensagens novas do grupo também em `messages` (entrada) e finalizar sem contato (migration 000213). Envio ao grupo fica para G2b | Entrada e finalizar implementados e testados em Postgres real (não implantado) |
| G2b | Responder ao grupo pelo composer, pelo pipeline de saída do 1:1 (migration 000215) | Implementado e testado em Postgres real com WAHA falso (não implantado; sem WAHA real) |
| G3 | Uma cópia de mídia e de análise: aba Grupos, observador e visão leem a mídia e a legenda da cópia em `messages`; visão do inbox sob o consentimento de grupo (sem migration) | Feito em parte (passos 1 e 3 do plano revistos; passo 2 adiado, ver "G3 — o que foi feito"). Testado em Postgres real, não implantado |
| G4 | Escopo de grupo delegável ao Hub (migration 000217) | Implementado e testado em Postgres real (não implantado; sem WhatsApp real). Ver "G4 — grupos pelo Hub" |
| G3b | Uma linha por mensagem de grupo: a mensagem em atendimento só em `messages`; promoção da captura; IA de grupo por `message_id` (migration 000222) | Implementado e testado em Postgres real (não implantado; sem WAHA real). Ver "G3b — uma linha por mensagem" |

## Consequências

- Uma regra por capacidade: o que vale para conversa vale para grupo (lista, atribuição, transferência, sessão), sem segunda implementação.
- ~~**Decisão de produto pendente:** o papel `tenant_agent` não tem `group.read`.~~ Decidido pelo dono em 2026-12-08: ver a seção "Agentes".
- Custo das funções por linha nas tabelas de serviço não medido (pendência de benchmark antes de produção).
- ~~O SSE do tenant ainda pode emitir id, estado e responsável de conversa de grupo para quem não tem `group.read`.~~ Corrigido na G2: a ponte de tempo real marca `group: true` a partir do banco e o SSE só repassa esses eventos a quem tem `group.read` (mesma função da RLS, reavaliada a cada recheck; erro = não repassa; Hub só com `group.read` delegado, desde a G4).
- Down da 000212 recusa enquanto houver ticket ou sessão ligada a conversa de grupo.

## G2 — mensagens do grupo no inbox (entrada) e finalizar

Com `OMNIRA_GROUP_CONVERSATIONS_ENABLED` ligado (padrão desligado; desligado nada muda):

- **Espelho na ingestão.** A mensagem de um grupo `enabled` é gravada em `wa_group_messages` (loja do grupo: IA, alertas, arquivo, aba Grupos) e, na
  mesma transação e sob a mesma deduplicação do webhook, em `messages` da conversa aberta do grupo, com `sender_channel_participant_id` (autor),
  `reply_to_message_id` resolvido dentro da conversa e dedup por `(tenant, conexão, provider_message_id)` como o 1:1. Grupos `pending`
  (mesmo com captura de pendentes) e `excluded` nunca entram. Mensagens `from_me` (enviadas pelo celular do próprio número) não são copiadas:
  `messages_no_group_outbound` recusa linha de saída em conversa de grupo até a etapa de envio.
- **Ciclo de vida igual ao 1:1.** Sem conversa aberta (nunca aberta ou finalizada), a próxima mensagem abre uma nova; a finalizada nunca é reaberta.
  Fila da conversa nova: a da conversa anterior do grupo, senão a da linha (`channel_connections.default_queue_id`), senão a padrão do tenant.
  `automation_mode='none'`, sem job de roteamento, fluxo, aviso ou ticket-placeholder (ticket não tem guarda de grupo na RLS: não é criado).
  A ordenação e a prévia do inbox já são calculadas a partir de `messages`; não há contador de não lidas no inbox do tenant.
- **Mídia: um download só, pelo pipeline do inbox** (`message_media`: busca, antivírus, transcrição; é o que o inbox serve e o caminho da G3).
  A linha pendente do pipeline do grupo para a mesma mensagem é removida na mesma transação (ainda invisível ao worker). Até a G3, com a flag
  ligada, a aba Grupos e a visão de IA do grupo não tinham a mídia das mensagens espelhadas; a G3 resolveu (ver "G3 — o que foi feito").
- **Um evento de IA por mensagem.** `messages_persisted_event` não dispara para mensagem de conversa de grupo: a mesma mensagem já dispara como
  `kind=group` a partir de `wa_group_messages` (inteligência e janela de contexto do 1:1 ficam fora até a G3).
- **Contexto (backfill).** Quando a conversa do grupo é criada (pela ingestão ou por `POST .../groups/{id}/attendance`), as últimas
  `GroupBackfillLimit` = 200 mensagens do grupo (sem `from_me`) são copiadas com `created_at = sent_at`, idempotente pela mesma chave de dedup
  (uma segunda conversa do mesmo grupo só recebe o que nunca foi copiado). Mídia copiada mantém tipo e legenda, sem referência: não é baixada de
  novo (o WAHA apaga o arquivo em minutos; o pipeline do grupo já o tem).
- **Finalizar sem contato.** `POST .../inbox/conversations/{id}/finalize` (pessoa) aceita conversa de grupo: fecha, fecha tickets locais, fecha a
  sessão de serviço, grava `conversation_closures` com `contact_id` NULL (gatilho: só para conversa de grupo) e a auditoria. Não envia despedida
  nem aviso de protocolo (despedida pedida volta `unavailable`), recusa follow-ups (precisam de contato). Hub, aplicação externa e sistema
  continuam recusando.
- **RLS (migration 000213).** `messages.in_group_conversation`, mantida por gatilho BEFORE a partir da conversa (nunca pelo escritor), e guardas
  RESTRICTIVE em `messages`, `message_media`, `message_media_analysis` e nos encerramentos sem contato: só `group.read` (pessoa, sem Hub) ou
  sessão de sistema. SSE: ver Consequências.
- **API.** `ConversationItem`: `group_name`, `group_account_id`, `group_account_name` (só conversa de grupo). `MessageItem`:
  `author_participant_id`, `author_name`, `author_phone`, `reply_to_message_id` (só mensagem de conversa de grupo). Evento de tempo real: `group`.

## Fonte de verdade das mensagens de grupo (decisão 2026-12-08)

**Alvo:** `messages` é a única fonte operacional de mensagem, privada ou de grupo: conversa, atendimento, mídia servida ao agente, transcrição, IA, API externa e eventos. Uma regra por capacidade.

**`wa_group_messages` tem uma função legítima, e só ela: área de captura de grupo sem atendimento.** Ela guarda mensagens de grupo que ainda não pertencem a nenhuma conversa: grupo `pending` capturado e histórico anterior à flag. A conversa privada nasce na primeira mensagem; um grupo pendente, não, porque ninguém decidiu atendê-lo. É o mesmo papel de uma fila de entrada, não de um segundo modelo de atendimento.

| Pergunta | Regra |
|---|---|
| Fonte de verdade | grupo `enabled` com conversa: `messages`. Grupo `pending`: `wa_group_messages` (captura) até ser habilitado. |
| Deduplicação | o id do provedor é único nas duas tabelas (`ON CONFLICT`), e a cópia acontece na mesma transação da ingestão. |
| Consistência e falha parcial | uma transação por mensagem: ou as duas linhas são gravadas, ou nenhuma, e o provedor reentrega. Não há sincronizador assíncrono. |
| Histórico | ao abrir a conversa, o backfill copia as últimas 200, de forma idempotente. |
| Mídia | baixada uma vez. Para grupo habilitado, pelo pipeline do inbox; para pendente, pelo pipeline do grupo, com a mesma quarentena e o mesmo antivírus. A IA só lê grupos `enabled`. |
| Retenção e exclusão | a mídia segue o expurgo de cada pipeline. "Apagar histórico" (group.manage) apaga a captura; as mensagens já em atendimento seguem a retenção de conversas. |
| Migração dos dados antigos | não move nada à força: o backfill cobre o que vira atendimento. A G3 não precisou de cópia em massa (ver "G3 — o que foi feito"). |

**G3 (consolidação, sem tabela nova nem sincronizador):**
1. Os consumidores (groupai, observador, intelligence, API externa, organizador do Hub e aba Grupos) passam a ler `messages` quando a mensagem está em conversa.
2. A ingestão de grupo `enabled` deixa de gravar em `wa_group_messages` e grava só em `messages`. `wa_group_messages` fica para `pending` e legado.
3. Ao habilitar um grupo, a captura pendente é promovida para a conversa pelo mesmo backfill.

Nenhuma tabela ou dado é removido sem script de verificação de contagem, como `scripts/test-migration-sequence.sh`.

## G3 — o que foi feito (2026-12-08)

Sem migration, sem tabela nova, sem sincronizador e sem cópia em massa. Nada foi apagado.

**Regra (código: `internal/groups/adapters/group_twin.go`).** Cada mensagem de grupo tem a mídia e a análise de imagem numa só cópia: na
cópia em `messages` (`message_media`, `message_media_analysis`) quando a ingestão a espelhou com arquivo (G2), senão no pipeline do grupo
(`wa_group_message_media`, `wa_group_message_analysis`). Nunca existem as duas. Todo leitor de grupo procura primeiro a linha do pipeline do
grupo e, se não houver, a da cópia. A cópia é achada pela chave da deduplicação: empresa, conexão do grupo e id do provedor, só em mensagem
de conversa de grupo. A consulta roda na sessão de quem chama. Uma pessoa só vê a cópia com `group.read` (RLS da 000213), a mesma permissão
que o arquivo já exige. Observador e visão rodam como sistema.

- **Aba Grupos.** `GET .../groups/{id}/messages/{mid}/media` serve o arquivo do pipeline do inbox (com o mesmo `409`/`403`/`410` por estado).
  `image_caption` da lista vem da análise da cópia. Escopo de agente, grupo da URL, pendente só para `group.manage` e `404` para outra
  empresa: inalterados (rodam antes da leitura).
- **Observador de IA.** `Claim` e `Context` usam a legenda da cópia. Uma imagem sem texto espera a análise, como antes.
- **Visão (uma análise).** A visão do pipeline do grupo não acha linha para a mensagem espelhada. A do inbox analisa a cópia uma vez, e agora
  só com `group_media_enabled` e com o grupo `enabled`. Antes, o consentimento do 1:1 bastava para enviar ao Gemini a imagem de grupo espelhada
  (falha da G2, coberta por teste).
- **Sem mudança.** Groupai (resumos), API externa (`/external/groups/...`), inteligência (eventos `kind=group`, tópicos) e prévias leem só
  texto e continuam em `wa_group_messages`. O texto é idêntico nas duas tabelas (mesma transação). Ali está também o que a conversa não
  tem: histórico anterior ao atendimento, eco dos nossos envios e períodos sem atendimento.

**Para que serve `wa_group_messages` agora.** É o registro completo do grupo: tudo o que o provedor entregou de um grupo capturado (captura
pendente, histórico anterior a qualquer atendimento, eco dos nossos envios, mensagens do celular). É também a chave da IA de grupo (jobs de
inteligência, ligações de tópico, sugestões do observador, lotes de arquivo) e o alvo de "Apagar histórico". Não é uma segunda cópia
operacional de mídia nem de análise.

**Divergência com o plano acima (passo 2, "a ingestão de grupo `enabled` deixa de gravar em `wa_group_messages`").** Não foi feito nesta
etapa. Seis tabelas têm FK para `wa_group_messages(id)`: jobs de inteligência, ligações de tópico (3), sugestões, mídia/análise do grupo e
lotes de arquivo. O evento de IA `kind=group` também nasce do INSERT nela. Parar de gravar exige trocar essas chaves para `messages` (ou
duplicar a IA de grupo) e tornaria a reversão da 000213 destrutiva: hoje o down apaga as cópias porque o registro do grupo tem todas. O
passo 2 fica para uma etapa própria (G3b), com migration de chaves e script de contagem (feito: ver "G3b — uma linha por mensagem"). O passo 3 ("ao habilitar, promover a captura
pendente pelo mesmo backfill") já acontece: a conversa nova copia as últimas 200 do registro do grupo, e a mídia dessa captura continua
servida pelo pipeline do grupo.

**Flag.** Só existem cópias espelhadas com `OMNIRA_GROUP_CONVERSATIONS_ENABLED` ligado. Desligado, nenhum leitor acha cópia e tudo é como
antes (provado por teste). A leitura não consulta a flag: se ela for desligada depois de ligada, a mídia já espelhada continua visível.

**Não feito.** O inbox não serve a mídia do histórico copiado pelo backfill nem a das mensagens do celular: a linha tem tipo e legenda, mas
não tem arquivo. O arquivo continua no pipeline do grupo e aparece na aba Grupos. A transcrição de áudio da cópia não aparece na aba
Grupos, que nunca teve transcrição.

**Verificado em Postgres real** (RLS no modo enforce): `internal/groups/adapters` `TestG3*` (arquivo serve a mídia da mensagem em atendimento,
falha antes; histórico anterior ao atendimento continua no pipeline do grupo; visão analisa uma vez e só com consentimento de grupo, falha
antes; observador lê a legenda da cópia, falha antes; flag desligada e grupo pendente inalterados; Empresa B `404`; sem linhas duplicadas).
Não implantado; sem WAHA real.

## Estados de um grupo (decisão 2026-12-08)

| Estado | O que o OMNIRA guarda | Quem vê |
|---|---|---|
| A. Autorizado e não classificado (`pending` com `group_pending_capture` ligado na empresa) | texto **e mídia**: a mídia é baixada na hora, porque o WAHA guarda arquivos por cerca de 3 min, e passa pela mesma quarentena e antivírus. Nada de IA. | só quem classifica (`group.manage`) |
| B. Excluído pelo admin (`excluded`) | nada a partir da exclusão | — |
| C. Fora do escopo (`pending` com captura desligada) | nada; só a contagem em métrica | — |

O histórico que o provedor não entrega não é recuperado. A tela de Grupos mostra o estado de cada grupo ("Aguardando classificação" ou "Excluído") e o efeito do interruptor de captura.

## WhatsApp Oficial (Meta) e grupos

Conforme a documentação atual da Meta (Groups API):
- os grupos são criados pela própria empresa via API, por convite e com até 8 participantes;
- a mensagem chega no webhook `messages` com `messages[].group_id`, e `from` é o participante;
- o status de envio vem com `recipient_type: "group"`;
- tipo não suportado chega como `type: "unsupported"`, erro 130501;
- os tipos suportados são texto, mídia e templates.

Isso não cobre os grupos de clientes já existentes no WhatsApp. Esses continuam pelo WAHA.

**Hoje:** uma mensagem de grupo da Meta é reconhecida pelo `group_id`, confirmada ao provedor, contada em `omnira_meta_group_messages_skipped_total` e não armazenada. Nunca vira conversa 1:1.

**Quando uma conta tiver a Groups API habilitada:** o adaptador Meta entrega a mensagem ao mesmo núcleo de grupos, com `provider_group_id` igual ao `group_id` e mesma ingestão, estado, conversa e envio, atrás de uma capacidade da conexão. Não haverá uma segunda implementação. Até lá, a conexão Meta não anuncia grupos e a interface informa a limitação.

## Agentes (decisão do dono, 2026-12-08)

O agente operacional (`tenant_agent`) atende grupos como canais normais, sem virar supervisor nem administrador.

- **Permissão.** Migration 000214: `group.read` ao papel de SISTEMA `tenant_agent` (`roles.tenant_id IS NULL`), `ON CONFLICT DO NOTHING`; o down remove só essa concessão. Papéis personalizados das empresas nunca são tocados. Nenhuma chave nova.
- **Conversa de grupo = conversa privada, pelo mesmo caminho.** Não há regra paralela: a lista do Inbox, a guarda de rota (`RefusesOutOfSectorScope`, que cobre `/conversations/{id}/...` e `/messages/{id}/...`, inclusive mídia de mensagem, assumir, transferir, ocorrências, chamados e finalizar), a atribuição (`assign.go`, que exige `group.read` de quem recebe) e o SSE usam as mesmas funções (`conversation_in_sector_scope`, `sector_scope_restricts`, RLS por empresa). `group_conversation_readable` (000212/000213) continua como barreira adicional: exige `group.read` na própria filiação e nenhum contexto de Hub. Resultado: com o escopo de setor desligado o agente vê todas as conversas da empresa, de grupo ou não; ligado, só as das filas de que é membro ativo, as atribuídas a ele, as sem fila e as de coatendimento, de grupo ou não.
- **Tempo real.** O evento `group: true` passa pelos dois filtros: `GroupsReadable` (group.read) E o filtro de setor (`ConversationVisible`), o mesmo do evento privado.
- **Arquivo bruto (aba Grupos: `GET .../groups`, `accounts-summary`, `.../messages`, `.../participants`, `.../media`).** Regra mínima escolhida: quem tem `group.manage` vê o arquivo inteiro (classifica os grupos); quem não tem é restrito exatamente quando o escopo de setor restringe suas conversas (`SectorScopeRestricts`), e então só vê os grupos cuja conversa de atendimento (a aberta, senão a mais recente) passa em `conversation_in_sector_scope`. Grupo sem conversa fica fora (fail closed). Fora do escopo = `404`, igual a grupo inexistente. Por quê: o arquivo nunca mostra ao agente mais do que o Inbox mostraria; sem escopo de setor o agente já vê toda conversa da empresa, então todo grupo habilitado também; um papel personalizado só com `group.read` continua funcionando como antes enquanto o escopo de setor está desligado. Papel personalizado com `group.read` + `group.manage` mantém o arquivo completo.
- **Mídia do arquivo.** A mensagem precisa pertencer ao grupo da URL (senão `404`); grupo `pending` só para `group.manage`; e a regra de escopo acima. Antes bastava o id da mensagem.
- **Administração continua com `group.manage`** (e as chaves `group.ai.*`): ativar/excluir grupo, configuração de ingestão, apagar histórico, IA observadora, canal de alerta, finalidade, vínculo com cliente, abrir atendimento (`POST .../attendance`) e a lista de grupos disponíveis. A tela já separa: "Ver atendimento" com `group.read`, "Abrir atendimento" só com `group.manage`. Não há razão operacional para o agente abrir o atendimento: a ingestão abre a conversa sozinha quando chega mensagem de grupo habilitado.
- ~~**Hub (G4) continua fechado.**~~ Aberto pela G4 com escopo explícito (seção "G4 — grupos pelo Hub"). Texto original: Teste: uma pessoa que é `tenant_agent` da empresa (logo, com `group.read` na própria filiação) e também agente de Hub com concessão viva incluindo `group.read` vê o mundo do grupo como membro e nada dele agindo pelo Hub. Para abrir a G4: escopo de grupo no contrato (quais grupos/filas), `group_conversation_readable` aceitar o contexto delegado só dentro desse escopo, `hub_inbox_items` aceitar conversa de grupo, SSE do Hub com o mesmo filtro e testes próprios de RLS, rota e tempo real.
- **Verificado em Postgres real** (RLS, modo enforce): `internal/groups/adapters` (TestAgentAttendsGroupConversationsUnderTheSameScopeAsPrivateOnes, TestMigration000211GrantsGroupReadToTheSystemAgentOnly e os testes antigos ajustados), `internal/hub/adapters` (TestHubDelegateWhoIsAlsoATenantAgentGetsNoGroupWhileActing e os de grupo), `internal/attendance/adapters` (finalizar), `internal/inbox/adapters` (SSE). Envio ao grupo segue para a G2b.

## G2b — responder ao grupo pelo composer

Com `OMNIRA_GROUP_CONVERSATIONS_ENABLED` ligado. Um só mecanismo de envio: o do 1:1.

- **Caminho.** `POST .../inbox/conversations/{id}/messages` → `Sender.Compose` (texto) ou `ComposeMedia` (anexo, R-4/`OUTBOUND_MEDIA`) →
  mesma instrução que grava `messages` (`queued`, `sent_by_user_id` = a pessoa) e o job `job.channel.send_text.v1` → worker de entrega →
  adaptador. O nome do atendente não é acrescentado ao texto (o 1:1 não tem essa configuração).
- **Quem envia.** _(Desde 2026-12-23 o grupo não tem dono para escrever: ver "Grupo é atendimento compartilhado".)_ As mesmas regras do 1:1 (`conversation.claim`; ser o responsável ou ter `conversation.manage`; conversa aberta) sobre
  uma conversa que só existe para quem tem `group.read` (RLS de 000212/000213). O envio só aceita a conversa de grupo quando vem do
  composer (`ports.SendContext.AllowGroup`, ligado só por `Compose`/`ComposeMedia`/upload). `Sender.Send`, usado pelos avisos que a ação de
  uma pessoa dispara (chamado aberto, protocolo, despedida), responde "sem canal" para grupo; o remetente de sistema (bot, fluxos, lembretes,
  avisos de roteamento), o externo e o do Hub não acham telefone e não enviam. Sessão de Hub: o composer exige acesso direto; a RLS já
  esconde o grupo do delegado.
- **Banco (000215).** `messages_no_group_outbound` aceita linha de saída em conversa de grupo só se escrita por pessoa
  (`sent_by_user_id`, sem instalação) ou se for a cópia de mensagem digitada no celular (sem pessoa, sem chave, não `queued`, com id do
  provedor). Bot/avisos (chave sem pessoa), aplicação externa e linha `queued` sem pessoa continuam recusados (42501).
- **Provedor.** Só WAHA envia a grupo (`channeldomain.GroupSendSupported`). O worker endereça o `wa_groups.provider_group_id`
  (`...@g.us`), nunca um telefone, e só monta envio de grupo para mensagem de pessoa; numa linha sem envio a grupo marca `failed`
  (`group_send_unsupported`) sem chamar o provedor. Na API, linha Cloud API: `422` com corpo `group_send_unsupported: ...`;
  `GET .../channel` traz `group` e `group_send_supported` e o composer mostra o aviso no lugar dele.
- **Citação.** `reply_to_message_id` opcional (mensagem da mesma conversa, senão `422`), entra no hash da requisição idempotente e em
  `messages.reply_to_message_id`; o worker manda ao WAHA `reply_to` = `provider_message_id` da citada (forma serializada completa). A
  documentação do WAHA diz que `reply_to` vale "para todas as mensagens"; os exemplos de sendImage/sendFile/sendVoice/sendVideo não o
  mostram: não confirmado contra WAHA real. A Meta não implementa citação aqui (envia sem).
- **Entrega.** `message.ack` do grupo segue `ApplyDeliveryStatus` (por `provider_message_id` ou pelo id reservado); falhas e `uncertain`
  como no 1:1; texto usa o id reservado (PILOT.4A1), mídia não tem reserva (ADR-0024).
- **Eco e celular.** O WAHA devolve o que enviamos ao grupo como mensagem `fromMe`. A ingestão do grupo mantém o eco em `wa_group_messages`
  e não o copia para `messages` quando ele é nosso (mesmo `provider_message_id`, id reservado ou id curto na conversa). Mensagem `fromMe`
  que não é nossa foi digitada no celular: entra na conversa **aberta** como saída "device" (sem pessoa, `sent`), o tipo que o inbox já
  mostra; nunca abre atendimento; a mídia dela fica no pipeline do grupo (o do inbox só baixa entrada). Corrida do anexo: o eco pode chegar
  antes da resposta do WAHA e virar linha "device"; quando o worker grava o id (`MarkSent`), remove essa linha gêmea da mesma conversa.
  O backfill de contexto continua sem `from_me`.
- **Pendências.** Tráfego real (WAHA GOWS em grupo: forma do id na resposta e no eco, `reply_to` em mídia, acks por participante) não
  verificado; nenhuma mensagem real enviada.

### Revisão Codex de 000214/000215 (2026-12-08)

Zero CRITICAL/HIGH. Dois MEDIUM, tratados:
- **Eco de arquivo durante a resposta do envio** podia duplicar a mensagem (a ingestão não via o id ainda não confirmado; o `DELETE` do worker
  não via a linha da ingestão). Agora os dois lados tomam `pg_advisory_xact_lock` por conversa de grupo (`dropDeviceTwin` e
  `mirrorDeviceMessage`): o eco espera o commit do envio e se reconhece como nosso. `TestG2bAnEchoDuringTheSendAnswerIsNotDuplicated` falha sem a
  trava (2 linhas) e passa com ela.
- **Ordem da reversão da 000215:** primeiro a api/worker sem G2b, depois o down (comentário no `.down.sql`). O inverso perde mensagens do
  celular, que o gatilho restaurado recusa.

## Demandas no grupo (item 9 da missão de recuperação, 2026-12-08)

Um grupo costuma trazer várias demandas ao mesmo tempo. Pela decisão 1, isso é registrado como várias tarefas e ocorrências de **uma** sessão de serviço da conversa do grupo, e não como várias conversas. O registro é manual: não há chamado automático e a IA não é exigida.

- **Quem abre.** Só uma pessoa agindo por si (`AccessSourceDirect`), com `service.create` e `group.read` na própria filiação. Isso vale para o botão do painel. O gancho de "assumir" (`OMNIRA_SERVICE_AUTO_OPEN_ON_CLAIM_ENABLED`) usa a mesma regra, mas não foi testado com grupo. Fluxo, sistema e aplicação externa recebem `422 not_a_customer_conversation`. O delegado de Hub sem `group.read` delegado não vê o grupo e recebe `404` (RLS da 000212). Desde a G4, o delegado com `group.read` no teto e na concessão, dentro das filas do contrato, também abre e trata as demandas do grupo (`AccessSourceHubServe`, com as chaves `service.*` delegadas). A regra fica em `servicectx/application` (`caller.mayOpenOn`). Nenhuma migration nova.
- **Dados.** `contact_id` fica NULL. Com grupo vinculado a uma empresa (`wa_groups.account_id`, feito por um administrador com `group.manage` e lido no servidor), a sessão e as ocorrências dela usam essa empresa; um `customer_id` diferente no pedido é recusado (`400`; revisão Codex). Grupo sem empresa vinculada aceita o cliente informado, como no 1:1. Tarefa de grupo, pela sessão ou só pela ocorrência, não aceita `contact_id` (`400`), para que uma demanda do grupo nunca apareça no histórico de um contato. Teste: `TestGroupDemandsKeepTheGroupsCompanyAndNameNoContact` (falha sem a correção).
- **Avisos.** O aviso de protocolo nunca é enviado ao grupo. `announce` ignora a conversa de grupo, `attendance.Finalize` não chama o aviso de encerramento para grupo e `Sender.Send` responde "sem canal" para grupo. Os três pontos são provados por teste.
- **Finalizar.** Segue a mesma regra do 1:1. A sessão ativa fecha (`closed_source=finalize`). Atendimento sem protocolo ganha um informativo, aberto e fechado na hora. Tarefas e ocorrências ficam como estão: abertas continuam abertas e concluídas continuam concluídas.
- **Interface.** No painel da conversa de grupo, a seção "Contato" dá lugar a "Grupo", com o nome do grupo e a empresa ou "Sem empresa vinculada". "Protocolo e tarefas" mostra "Demandas do grupo" com a situação de cada uma e o botão de concluir.
- **Verificado em Postgres real** (RLS no modo enforce): `internal/servicectx/adapters` (`TestAnAgentTracksSeveralDemandsInAGroupConversation`, `TestFinalizingAGroupClosesItsSessionLikeAPrivateConversation`, `TestTheProtocolNoticeIsNeverSentToAGroup` e o pacote inteiro) e `internal/hub/adapters` (`TestHubDelegateGetsNothingOfAGroupsDemandsThroughTheServiceModule`). Não implantado e sem tráfego real.

### Revisão Codex da G3 (2026-12-08)

Zero CRITICAL/HIGH. Um MEDIUM corrigido: a cópia de uma mensagem era achada por tenant + linha + id do provedor, sem conferir o grupo; um id
repetido em dois grupos da mesma linha emprestaria arquivo e legenda de um grupo ao outro. As buscas (`group_twin.go`, `group_media_reader.go`)
agora exigem que a conversa da cópia seja do mesmo grupo. `TestG3TheCopyOfOneGroupNeverServesAnotherGroupWithTheSameProviderID` falha sem a
correção (200 com o arquivo do outro grupo; legenda emprestada) e passa com ela.

## G4 — grupos pelo Hub (2026-12-08)

Pedido do dono (item 1): o agente de Hub atende grupos "respeitando organização, operação, setor, fila, grant delegado, escopo e distribuição";
administração continua restrita; sem dezenas de permissões; sem sobrescrever papéis personalizados das empresas.

- **Escopo = duas coisas que já existem.** (1) a chave `group.read`, no teto do contrato (`hub_tenant_service_contracts.delegable_permissions`,
  só pela plataforma via hubctl) **e** na concessão da pessoa (`effective_access_grants.permissions`). `delegated_permissions()` já é
  concessão ∩ teto ∩ delegável: concessão que alega `group.read` sob contrato que não delega não vale nada. (2) o escopo de filas do contrato
  (`service_scope.queue_ids`), o mesmo que já decide quais conversas privadas o Hub vê. A conversa de grupo vive numa fila (G2), então "quais grupos"
  = "os grupos cuja conversa está numa fila coberta".
- **Por que não uma lista por grupo.** Uma regra por capacidade (decisão 1): o grupo é uma conversa e segue organização, fila e setor como a
  privada. Uma lista de grupos no contrato seria uma segunda autorização, paralela à fila, a manter em sincronia com cada grupo novo e cada
  troca de fila; e seria a primeira lista por objeto nos contratos do Hub. A distribuição é a da fila: quem organiza a operação move a conversa do
  grupo de fila e o escopo acompanha.
- **Uma chave nova delegável, nenhuma permissão nova.** `group.read` ganha linha em `permission_domains` num domínio próprio (`group`), que não
  abre nenhum outro domínio. `group.manage` e `group.ai.*` continuam sem linha: nunca delegáveis (hubctl recusa; escritas diretas no teto e na
  concessão são ignoradas por `delegated_permissions`). Nenhum papel de empresa é tocado. Nenhum preset de hubctl inclui `group.read`: delegar
  grupos é sempre explícito (`--keys ...,group.read`) e exige `conversation.read` (hubctl recusa sem).
- **Banco é a autoridade (000217).** `group_conversation_access(tenant, fila, checar_escopo)`, PL/pgSQL, curto-circuito na ordem: sistema →
  contexto delegado (só a empresa do contexto e `actor_has_permission(group.read)`, que agindo pelo Hub responde só pela concessão ∩ teto; o
  escopo de fila já é `conversations_acting_hub_only`) → pessoa por si (`group.read` da própria filiação **ou**, se não for membro da empresa,
  `group_conversation_hub_reach`: concessão viva com `group.read` ∩ teto e contrato cobrindo a fila). `group_conversation_readable(tenant)`
  passa a chamá-la (todas as guardas de mensagens, mídia, serviço e encerramento herdam); a guarda de `conversations` passa a fila.
  Membro da empresa é julgado só pela filiação (um contexto por vez): concessão de Hub nunca acrescenta grupo à caixa do membro.
- **Projeção do Hub.** `hub_inbox_items.in_group_conversation` (gatilho, derivado da conversa, nunca do escritor); o gatilho só aceita item de
  grupo para hub cujo contrato delega `group.read` (senão 42501). Leitura do item de grupo: `hub_group_item_visible` = `group.read` por AQUELE
  hub e o contrato dele cobrindo a fila real. O projetor inclui a conversa de grupo só para hub cujo teto tem `group.read` (nome = nome do grupo).
- **`wa_groups`.** Política de leitura no contexto delegado: só a linha de um grupo cuja conversa o delegado vê agora. Escrita, nenhuma.
- **Rotas.** O que o delegado faz no escopo: ler conversa, mensagens e mídia (mídia pela chave `media.read`), assumir e transferir (o destino
  também precisa de `group.read` pelo hub: `Candidates`/`Transfer`), responder pelo composer (WAHA, endereço `@g.us`, sem janela de 24 h, a mesma
  regra de linha do composer do membro), demandas (`servicectx`: `mayOpenOn` aceita `HubServe` para grupo) e finalizar só com
  `conversation.finalize` no teto e na concessão (sem aviso de encerramento, sem pendência de contato). O caminho de escrita do Hub (sessão de
  sistema) prova de novo `group.read` sob as mesmas travas (`delegationHolds`). Aba Grupos (`/tenants/{id}/groups/*`) e tudo de `group.manage`
  continuam só para membro: essas rotas não são `Delegable` e recusam o contexto delegado.
- **Tempo real.** SSE do Hub (`/hubs/{hub}/events`): evento `group: true` só quando o hub delega `group.read` à pessoa (reavaliado a cada recheck)
  e o filtro de fila de sempre. SSE da instância agindo pelo Hub: `GroupsReadableServing` (mesma função da RLS dentro do contexto delegado), na
  admissão e a cada recheck delegado; revogação encerra o stream.
- **Web.** O painel de operações do Workspace mostra conversa de grupo de operação delegada exatamente quando o servidor a devolve (removido o
  filtro do cliente).
- **Distribuição automática** continua excluindo grupos (como no membro): o grupo pode ser assumido por uma pessoa (desde 2026-12-23, opcional).
- **Não feito / limites.** O nome do autor (participante) da mensagem de grupo pode vir vazio para o delegado: `channel_participants` não tem política
  delegada (decisão: não abrir dados de terceiros do grupo ao Hub nesta etapa). Citação (`reply_to_message_id`) não é suportada no envio delegado.
  O gancho de "assumir" não abre protocolo de grupo (igual antes).
- **Contrato sem lista de filas + `group.read`** = todos os grupos da empresa, coerente com as conversas privadas desse contrato.
- **Reversão.** O down recusa enquanto um teto ou concessão tiver `group.read` (retirar antes pelo hubctl) e restaura 000212/000216.

### Revisão da G4 (subagente Claude; `CODEX_PLUGIN_NOT_EXECUTED`, 2026-12-08)

Zero CRITICAL/HIGH. Tratados: (LOW) o sinal do SSE do Hub não exclui mais membro da empresa (`group_conversation_hub_reach` no cálculo); (LOW) o down só recusa por teto/concessão **ativos** com `group.read` (suspensos não bloqueiam; ao reaplicar a 000217 eles voltam a valer se reativados). Abertos, sem correção nesta etapa:
- ~~**MEDIUM, custo por linha no contexto delegado**~~ medido e corrigido (migration 000224, 2026-12-08): no delegado `group_conversation_readable` custava ~830 µs por chamada (membro ~26 µs) e a lista do Workspace delegado levava ~45 s por página com 20 grupos de 1 500 mensagens; as 14 guardas de grupo passam a testar `tenant_id` contra o conjunto `group_readable_tenants()` calculado uma vez por comando (mesmas funções por candidata; equivalência em `TestGroupReadableSetAnswersLikeThePerRowPredicate`). Lista delegada 45,6 s → 0,38 s. Números e o que ficou aberto (sessões de atendimento da 000154 por linha no delegado): `docs/perf/RLS-BENCHMARK.md`, seção "Hub delegado".
- ~~**LOW, `service_command_receipts`**~~ corrigido na 000218 (seção "Escopo do Hub").
- ~~**LOW, `wa_groups_read_delegated`**~~ tratado pela projeção da API (seção "Escopo do Hub").
- **Teste faltando:** pessoa com `group.read` pelo hub Y (fila Q1) e acesso privado pelo hub X (fila Q2) vendo grupo em Q2 pela aba do Hub (a leitura do código diz fechado; o mundo de teste tem um só hub).
- **Benchmark RLS** (`TestRLSCostOnRepresentativeVolumes`, antes → depois): HTTP inalterado (lista agente p50 1914 → 1955 ms; supervisor 1970 → 1959; sem group.read 795 → 803; mensagens de grupo 6,2 → 5,6 ms); `group_conversation_readable` por chamada: supervisor 19,9 → 21,5 µs, sem `group.read` 23,6 → 42,8 µs (consulta de concessão do caminho do Hub); contagem de sessões abertas 53,1 → 56,9 ms.

## Tarefas e autor da mensagem pelo Hub (decisão do dono, 2026-12-08)

**Concluir tarefa (000220).** O agente do Hub (contexto delegado: `acting_hub()`, concessão e contrato vivos) conclui tarefas internas
(`service_tasks`) em conversa privada e em grupo. Antes, a guarda de linha da 000152 só aceitava conclusão por membro ativo, então mesmo com
`service.close` no teto e na concessão o delegado recebia 23514. Mudou só esse teste: no contexto delegado, para a empresa do contexto, quem
conclui é a própria pessoa do contexto (`current_user_id()`). O resto já existia e não foi redefinido:
- chave `service.close` pela `actor_has_permission` (concessão ∩ teto; nenhuma chave nova);
- quais tarefas: `service_tasks_acting_scope` (000154: pendurada em sessão ou caso visível, ou seja, nas filas do contrato) e a guarda de grupo
  (000212/000217: `group.read` delegado);
- responsável pela tarefa (`assigned_user_id`) continua exigindo membro ativo: o delegado não vira membro nem responsável. Atribuir tarefa a si
  mesmo pelo Hub segue fora (limite conhecido). Nenhuma regra de "responsável" é exigida para concluir, nem para membro.
- Tarefa interna não é OS externa: `ActTask` só toca a tarefa; não há gatilho nem consumidor que feche OS no ERP. Teste: OS vinculada à tarefa
  fica igual, nenhuma chamada ao ERP, nenhuma `external_record_requests`.
- Auditoria: `audit_events.tenant_id` = empresa titular, `actor_id` = agente, `metadata` com `via=hub`, `hub_id`, `contract_id`, `grant_id`;
  `context_events` assinados pelo agente; `completed_by_user_id` = agente.

**Autor da mensagem de grupo (000221).** O delegado via a mensagem sem nome: `channel_participants` só tinha política de membro. Nova política de
leitura: um participante é legível por quem lê, pelas próprias regras de RLS, uma mensagem de conversa de grupo escrita por ele. Não cria contato,
não abre `contacts` (o nome vem do participante; o contato vinculado só aparece para quem já pode lê-lo) e não alarga nada além das mensagens já
visíveis (fila do contrato, `group.read`, uma empresa por vez; revogação some com mensagens e autores). Índice parcial
`messages_group_sender_idx` para a consulta. A mesma expressão SQL (`channeladapters.GroupAuthorColumns`) serve a lista do inbox (membro e delegado)
e a aba do Hub (`in_group` + autor). Para o delegado o número sai mascarado (`+55 ••••• 4321`); o membro vê o número. Web: o rótulo de mensagem de
grupo é nome → número → "Participante", nunca o contato da conversa, o grupo, a empresa ou o agente. SSE só avisa (sem conteúdo): a tela relê a lista
com o mesmo escopo. API externa: conversas de grupo continuam fora (`visibility.go`: `wa_group_id IS NULL`); as rotas `/external/groups` (ADR-0051,
aplicação instalada, não delegado) não mudaram.

**Ciclo do delegado (com teste em PG real):** receber e ler (G4 `TestG4GroupScopeInTheDatabase`), assumir e responder (`TestG4DelegateClaimsAnswersAndFinalizesAGroup`,
`TestDelegatedClaimAndReplyThroughTheInstanceRoutes`), registrar demanda/sessão e ocorrência (`TestAHubAgentWorksASessionInsideItsScopeAndNowhereElse`),
criar/atualizar/iniciar/concluir/reabrir tarefa (`TestHubDelegateConcludesTheTasksOfItsScopeAndNothingElse`, `TestG4DemandsOfAGroupThroughTheServiceModule`),
consultar CRM/ERP e abrir chamado em conversa privada (`TestDelegatedERPDirectoryUsesTheInstancesOwnCredentialAndNeverShowsIt`,
`TestDelegatedTicketCreationThroughTheRealHandlers`; chamado de grupo não se aplica: grupo não tem contato), encerrar (`TestDelegatedFinalizeThroughTheRealAttendanceRoutes`
e o finalize da G4), autor da mensagem (`TestGroupMessageAuthorForTheHubAgentAndTheMember`).

**Acesso técnico × exposição (revisão Codex, MEDIUM aceito).** A política da 000221 dá à sessão de banco do delegado a linha inteira de
`channel_participants` (número completo em `external_participant_id`, `contact_id`, `company_account_id`, apelido), mas só dos autores das mensagens
que ele já lê. Isso é acesso técnico do backend, não exposição: ao usuário só chega o que a API projeta (nome do participante e número mascarado).
Regra: nenhuma rota pode devolver a linha crua de participante ao delegado. O teste `TestGroupMessageAuthorForTheHubAgentAndTheMember` prova no JSON
do inbox e da aba do Hub que não aparecem o número completo, o `contact_id`, o `company_account_id`, o id de canal nem os dados do contato. Restringir
colunas por view fica como opção se o dono quiser.

**Implantação da 000221 (MEDIUM aceito).** O `CREATE INDEX messages_group_sender_idx` roda dentro da transação da migration (o migrador não suporta
`CONCURRENTLY`) e bloqueia escrita em `messages` durante o build. Medido e resolvido por janela: ver "Implantação: locks e janela" abaixo.

Limites: Interno/externo do autor não é exposto na lista de mensagens (nem para membro). Reversão: os downs restauram 000152 e
removem a política e o índice; tarefas já concluídas por delegado continuam concluídas.

## Escopo do Hub: recibos, `wa_groups` e filas do contrato (2026-12-08, migrations 000218–000219)

Revisão da G4 (L1–L3). O dono decidiu: recibos fora do escopo são falha, sem compatibilidade.

**L1 — `service_command_receipts` (000218).** Conteúdo: comando (`scope`), `Idempotency-Key` do cliente, `request_hash` (impressão digital da
requisição), id do alvo (sessão/caso/tarefa/registro ERP) e hora. Sem texto, nome ou contato. Só é lido por (empresa, comando, chave) no replay
(`servicectx` `ReceiptFor`), e o alvo é relido sob RLS: pela API o vazamento era um oráculo ("esta chave existe", 422) e o id de um alvo invisível
(que a leitura seguinte não devolvia). **Gravidade: LOW.** Correção: o delegado só lê/grava recibo cujo alvo ele vê agora
(`service_command_receipt_visible`, PL/pgSQL, EXISTS sob a RLS do chamador: contrato ∩ concessão ∩ filas, grupo só com `group.read`); `flow.step` e
`external.update` (só sistema) nunca. Mesma regra para privado e grupo. Chave já usada por recibo invisível responde 422 (como chave reutilizada),
não 500. Membros e sistema inalterados. Resíduo: a colisão de chave continua sendo um oráculo de existência (exige adivinhar uma chave aleatória
do cliente; a chave primária é por empresa).

**L2 — `wa_groups`.** A RLS (000217) já restringe a linha a grupo cuja conversa o delegado vê; as colunas vão só para as consultas fixas da
aplicação. O que sai para o delegado é a projeção da API, fixada por teste (`TestDelegateSeesOnlyTheGroupsNameAndCompanyThroughTheAPI`).
Sem mudança de banco (sem segurança por coluna).

| Coluna | Uso pelo agente delegado | Sai na API delegada |
|---|---|---|
| `id`, `tenant_id` | identidade | `wa_group_id` |
| `name` | nome do grupo | `group_name` (e `title`) |
| `account_id` (+ `customer_accounts.name`) | empresa vinculada | `group_account_id`, `group_account_name` |
| `provider_group_id` | interno: endereço `@g.us` do envio (worker) e "pode enviar" do composer | não |
| `channel_connection_id` | interno (a conversa já tem a própria linha) | não (o `channel_connection_id` da resposta é o da conversa) |
| `enabled`, `reading_state`, `last_message_at`, `archive_purge_requested_at` | estado operacional interno (captura/arquivo) | não |
| `conversation_kind`, `has_unclassified_participants` | classificação do grupo (a conversa tem os seus) | não |
| `purpose`, `is_alert_channel`, `ai_enabled`, `ai_observer_enabled` | configuração da empresa (`group.manage`/`group.ai.*`) | não |
| `*_by`, `*_at` de configuração (`enabled_by`, `purpose_set_by`, `account_set_by`, `ai_*_by`, `alert_channel_set_by`) | quem configurou: dado pessoal desnecessário | não |

Participantes: nome do autor vem de `channel_participants`, sem política delegada (decisão da G4): pode vir vazio para o delegado.

**L3 — filas do contrato (000219).** `service_scope`, sem tabela nova:

| Modo | JSON | Vê |
|---|---|---|
| A, todas | `{"queues":"all"}` | toda fila **e conversa sem fila** (escolha explícita "a empresa inteira") |
| B, específicas | `{"queues":"listed","queue_ids":[...]}` | só essas filas; conversa sem fila não |
| C, nenhuma | `{"queues":"none"}`, `{}` ou lista vazia | nada. **Padrão de contrato novo** (hubctl sem `--queues`, instância criada pelo painel) |
| legado | `{"queues":"legacy_all"}` | igual a A. Marcado pela migration nos contratos sem lista; ninguém o grava depois (gatilho); `needs_review` no painel e "NEEDS REVIEW" no `hubctl show` |

- Uma definição: `hub_scope_all_queues(scope)` (SQL inlinável) em `has_active_hub_access`, `acting_scope`, `hub_reach` e `hub_destination_ready`;
  a lista continua o allowlist de antes. Go: `hub/domain.ParseQueueScope` (espelho em `ResolveHubAccess`, teste de concordância Go × RLS com os
  modos). Conversas, mensagens, mídia, contatos, sessões/casos/tarefas, recibos, inbox do Hub e SSE já derivavam dessas funções.
- Concessão não amplia contrato: não tem escopo de fila próprio; toda função junta a concessão ao SEU contrato.
- CHECK `hub_contract_queue_scope_mode` recusa formas ambíguas (`all` com lista, `listed` vazio, `none` com lista, modo desconhecido).
- Administração: `hubctl contract create --queues all|none|IDs`, `hubctl contract scope ...`, painel de Instâncias (Todas/Nenhuma; específicas
  mostradas, definidas pelo hubctl), `PATCH /hubs/{hub}/companies/{tenant}` com `queue_scope`. Toda troca é auditada.
- Dados existentes: sem lista → `legacy_all` (mesmo acesso); lista → `listed`; lista vazia → `none`; lista malformada intocada (continua negando).
  Não há banco de produção consultado; o efeito real depende de quantos contratos estão sem lista (provável: os criados pelo painel do Hub).
- Reversão: o down volta ao formato antigo com o MESMO acesso (C ganha lista vazia antes de perder o marcador) e restaura as funções
  (`scripts/test-migration-sequence.sh` compara esquema e escopos após o down).
- Testes (Postgres real): `TestDelegateReadsOnlyReceiptsOfResourcesItCanSee`, `TestADelegateReplaysOnlyReceiptsOfWhatItSees`,
  `TestContractQueueModesDecideTheSameForPrivateAndGroup`, `TestHubAuthorizationAgreesWithRLS` (modos), `TestHubAdmin_QueueScopeIsExplicitAndStartsEmpty`,
  `TestContractQueueScopeIsExplicit`, oráculos de custo (`serving_policy_cost`, `hub_reach_policy`, `destinations`).


**Painel de Acessos = chaves (000229, 2026-12-08).** Os modos ler/responder gravam `leitura` / `atendimento` + `conversation.transfer` ∩ teto; concessões antigas
sem chave recebem só o equivalente do inbox legado (ler → `conversation.read`; responder → + claim, reply, transfer), marcadas para revisão.
Nenhum modo dá `group.read`. Contato interno sai do alcance do delegado sem chave de contato via `tenant_internal_contact_ids`. Detalhes e
provas: `docs/product/W5-W6-PARITY.md` ("Passo 2").

## G3b — uma linha por mensagem (2026-12-08, migration 000222)

Fim da gravação dupla. Toda mensagem de grupo é gravada **uma vez**. Nada é apagado.

- **Onde.** Flag ligada e grupo `enabled`: a mensagem que entra na conversa do grupo vai só para `messages` (a ingestão não grava mais
  `wa_group_messages`). `wa_group_messages` passa a ser só a **captura** do que não tem conversa: grupo `pending`, flag desligada, histórico
  anterior ao atendimento, mensagem do celular sem atendimento aberto e mensagem que o inbox não mostra (localização sem texto). O eco do nosso
  envio não é gravado em lugar nenhum (o envio já está em `messages`).
- **Promoção.** Ao abrir a conversa, o backfill copia as últimas 200 da captura e **promove** cada linha copiada
  (`wa_group_messages.message_id` → a cópia; `promote_group_capture`): a cópia passa a ser a mensagem e o que pendia da captura muda para ela.
  A linha da captura fica: guarda o arquivo do pipeline do grupo (o backfill não baixa de novo) e é a fonte do rollback. Sem sincronizador.
- **Leitura única.** A view `group_message_log` (security_invoker) junta a captura não promovida e as mensagens de conversa de grupo que o
  grupo veria (sem nota privada, sem envio não enviado). Aba Grupos (lista, prévia, participantes, mídia), observador, resumos (groupai), API
  externa e inteligência leem dela. O id interno de uma mensagem em atendimento é o de `messages`; a coluna `external_id` mantém o id da
  captura para a mensagem promovida, e a API externa (`/external/groups/{id}/messages`: id, ordenação e cursor) usa `external_id`, então um id
  ou cursor entregue antes da promoção continua valendo depois.
- **Tipo do grupo.** `recompute_group_kind`/`recompute_groups_for_contact` são SECURITY DEFINER (search_path fixo) e contam os remetentes da
  captura e do atendimento, para que a reclassificação feita por quem não tem `group.read` não calcule com metade dos participantes. Nenhum id
  de participante ou de grupo sai. Atualizam a linha só para quem pode alterá-la (política de UPDATE de `wa_groups`: membro ativo ou sessão de
  sistema; login superuser/BYPASSRLS de operador); devolvem o tipo só a sessão de sistema, a esse login ou a membro com `group.read` agindo por
  si. Dentro de delegação do Hub sempre NULL (o escopo de fila do contrato não cabe num tipo por tenant); membro sem `group.read` também NULL.
- **Chaves (as 8 FKs para `wa_group_messages`).** `intelligence_jobs`, `routing_decisions`, `ambiguity_cases`: usam o `message_id` que já tinham
  (mensagem de conversa de grupo = tipo `group`, decidido por `messages.in_group_conversation`). `group_message_topic_links` e
  `wa_group_message_suggestions`: ganham `message_id`, exatamente uma das duas referências, unicidade por `message_ref`. Ficam na captura:
  `wa_group_message_media/_analysis` (só existem para linha da captura) e `reply_to_group_message_id` (interno da captura).
- **Evento de IA.** Nasce de `messages` (`kind=group`, container = grupo) para mensagem recebida, mensagem do celular e nosso envio quando vira
  `sent` (antes chegava pelo eco). Cópia do backfill não gera evento (a captura já gerou). Job deixado numa linha promovida (sessão de pessoa não
  move `intelligence_jobs`) é lido como a cópia.
- **Dados existentes.** A migration promove todo par já existente (regra da G3: empresa + conexão + id do provedor, cópia em conversa do MESMO
  grupo; eco do nosso envio também pelo id curto do WAHA), move as linhas dependentes e confere: contagens iguais antes/depois e nenhuma linha
  dependente apontando para captura promovida (senão aborta). Linha sem cópia fica como está. Pelo status deste ADR a G2 não foi implantada:
  em produção não se esperam pares (a migration não supõe isso, só confere).
- **"Apagar histórico": arquivo do grupo × histórico de atendimento.** O arquivo do grupo (aba Grupos, API externa, IA do grupo) é esvaziado até
  o momento do pedido: a captura é apagada como antes e `wa_groups.history_cleared_at` marca o corte, então `group_message_log` deixa de mostrar
  as mensagens de atendimento anteriores; sugestões, vínculos de tópico, decisões de roteamento e ambiguidades dessas mensagens são apagados
  (como o CASCADE da captura fazia). As mensagens do atendimento **não** são apagadas: são o histórico da conversa e seguem a retenção de
  conversas. `intelligence_jobs` dessas mensagens fica (só sessão de sistema apaga) e não volta ao arquivo. `archive_purge_requested_at` não
  serve de marca: é o pedido ao job de arquivo, zerado quando os arquivos somem.
- **Rollback.** O down recria a linha da captura de toda mensagem que só existe em `messages` e está depois da marca, com referência e tipo da
  mídia e mensagem citada (`reply_to_group_message_id` = linha da captura da mensagem citada, promovida ou recriada; senão a regra da captura por
  id do provedor). O arquivo continua o da cópia (o leitor anterior o acha pelo gêmeo, G3); só mídia sem arquivo na cópia ganha a linha do
  pipeline do grupo. Devolve as dependentes à captura e **recusa** com mensagem, sem perder nada, se alguma mensagem não couber inteira na captura
  (sem id do provedor, id com mais de 300 caracteres, texto com mais de 20000, referência de mídia/tipo/id citado longos demais, tipo
  desconhecido, id já ocupado), se a citação ligada pela conversa (`reply_to_message_id`, que decide sozinha quando existe; o id externo só
  vale sem ela) for de outro grupo/conversa ou não tiver linha na captura, ou se alguma linha de IA não puder voltar (ex.: job numa mensagem
  apagada do arquivo). Provado campo a campo em `scripts/test-migration-sequence.sh`.
- **Locks e janela.** A migration altera `wa_groups`, `wa_group_messages`, `wa_group_message_suggestions` e `group_message_topic_links`
  e segura SHARE ROW EXCLUSIVE em `messages` (FK + trigger) até o fim, incluindo a verificação de contagens. Medido: ver abaixo.

### Implantação: locks e janela (medido 2026-12-08)

Postgres 16.12 descartável, dados sintéticos (5 empresas; 20 mensagens/conversa; `wa_group_messages` = 25% de `messages`; 300 grupos; 20 mil
participantes; jobs de IA em ~65%). 1 M e 5 M mensagens (649 MB / 3,2 GB em `messages`) cobrem de uma operação pequena a uma média; o tamanho
real é PENDENTE DO DONO (`scripts/migration-lock-bench/prod-size-readonly.sql`). Host compartilhado com load 40–190 em 24 núcleos: os tempos
absolutos variam até 10× entre execuções; vale a ordem de grandeza. Método e scripts: `scripts/migration-lock-bench/`.

| | 1 M, sem escritores | 1 M, com escritores | 5 M, sem escritores | 5 M, com escritores |
|---|---|---|---|---|
| 000221 (índice; SHARE em `messages`) | 0,7 s | 36 s | 185 s | 73 s |
| 000222 (0 conversas de grupo = produção hoje) | 1,8 s | 22 s | 676 s | 154 s |
| lote 000211–000228 inteiro | 7 s | abortou (deadlock) | 1 089 s | — |
| maior espera de um INSERT em `messages` | — | 59 s | — | 237 s |

- **Com api/worker no ar:** ingestão (INSERT recebido) e envio (INSERT `queued`, `FOR UPDATE` + UPDATE `sent`, recibo de status) esperam o
  tempo todo da 000221+000222 (nenhum erro, só espera; o app não tem `lock_timeout`); leitura segue (só 000213/000227, ACCESS EXCLUSIVE,
  bloqueiam leitura). **Deadlock reproduzido** 4/4 na 000212 e 4/4 na 000224 contra a forma da consulta real do worker de envio
  (`LockOutbound`: `FROM messages m JOIN conversations c … FOR UPDATE OF m`): a migration trava `conversations` e depois pede `messages`; o
  Postgres derruba uma das duas — se for a migration, o `migrate` para no meio do lote.
- **Falha no meio (000222, 1 M com 20 mil gêmeos a promover):** `pg_terminate_backend`, `statement_timeout` e `lock_timeout` (3 s, com uma
  transação de escrita aberta) — nos três o ledger fica em 000221, nenhuma coluna/view/trigger da 000222 fica, contagens idênticas;
  reexecutar passa. Up → down 219 → down 218 devolve exatamente o estado anterior (ledger, schema, contagens de mensagens, captura, jobs,
  decisões, sugestões, citações, mídia) e reaplicar funciona. Integridade depois do up: 20 000 promovidas, 0 apontando para mensagem fora do
  grupo, 0 dependentes deixados na captura, 0 citações órfãs. Promoção de 20 mil gêmeos: 55 s.
- **Down a 5 M:** 000227 51 s, 000222 6 min (reconstrói a captura e varre `messages`).
- **Decisão:** janela de manutenção convencional com api e worker parados (sem construir nada: o tempo some com os escritores parados e o
  deadlock deixa de existir). Procedimento: `docs/operations/RUNBOOK.md`, "Atualização com migrations que travam `messages`". O que decide se a
  janela cabe na reentrega do WAHA (~4 min com a configuração que o OMNIRA grava) é um ensaio com o backup real no host de destino.
  Observação para quem mexer na 000222 antes de implantar: com zero conversas de grupo, quase todo o tempo é a verificação final (`count(*)`
  de `messages` duas vezes e o EXISTS gêmeo sobre toda a captura); não alterado aqui.

- **Mudanças visíveis.** Pessoa sem `group.read` não vê, pelo contexto de tópicos, mensagem de grupo em atendimento (RLS da 000213). Custo da
  view (UNION com ordenação por data) não medido.

## Menção com "@" e citação em conversa privada (2026-12-21, sem migration)

- **Menção.** Uma pessoa pode mencionar, no texto que envia ao grupo, quem já escreveu naquele grupo (em qualquer atendimento dele ou
  enquanto era só lido). O composer recebe id e nome (`GET .../mention-candidates`), nunca o id do provedor. O envio traz
  `mentions: [{participant_id, name}]`; o servidor confere cada participante sob a RLS de quem envia e troca `@Nome` por `@<dígitos>`,
  a forma em que o provedor escreve uma menção e em que ela já chega. O corpo gravado é a única fonte: o worker deriva dele os ids que
  manda em `mentions` ao WAHA, e a leitura mostra a menção pelo nome (mesma regra da recebida). Nenhuma coluna nova, nada na fila.
- **Fora do escopo.** Mencionar quem nunca escreveu (o OMNIRA não guarda a lista de membros), menção em legenda de arquivo, menção em
  conversa privada, menção pelo Hub delegado e pela API externa.
- **Citação em conversa privada.** `reply_to_message_id` já era aceito em qualquer conversa; a ação "Responder" passa a ser oferecida
  também na conversa privada de linha WAHA. A Cloud API envia sem a citação, então lá a ação não aparece.
- **Não verificado:** entrega real da menção no WhatsApp (GOWS, ids `@lid`). Coberto só com WAHA falso atrás do adaptador real.

## Ações no chamado de cada ocorrência do grupo (2026-12-22, sem migration)

- **O que muda.** No painel do grupo, o chamado de cada ocorrência aceita nota, mensagens e arquivos, mudança de situação e encerramento. O painel
  lista também, só quando pedido, os chamados abertos do cliente no CRM (rota que já existia, `GET .../crm/tickets`).
- **Quem é nomeado.** `POST .../ticket/status`, `/ticket/note`, `/ticket/followup`, `/retry-files` e `/reconcile` (`auto`) aceitam
  `service_case_id`. Quem chama nomeia a ocorrência, nunca o chamado; o servidor prova que ela pertence à conversa (`case_in_conversation`, sob a
  RLS de quem chama) e usa o chamado ativo dela. Ocorrência de outra conversa ou de outro tenant: 404. Nomeada a ocorrência, nunca se usa outro
  chamado no lugar. Sem o campo, nada muda: vale o chamado ativo da conversa, pela regra que já existia.
- **Permissão.** _(Substituída em 2026-12-23: ver "Grupo é atendimento compartilhado".)_ A mesma de antes: `ticket.update` e ser responsável pela conversa (ou
  `conversation.manage`). Sem responsável, a tela não oferece ações.
- **Resposta perdida.** A mudança de situação é guardada no navegador antes de sair; depois de recarregar, a tela só oferece verificar, repetindo o
  mesmo pedido com a mesma chave.
- **Encerrar** é a situação 6 no CRM. Não encerra a ocorrência nem o atendimento no OMNIRA; o chamado continua ativo no OMNIRA e pode ser reaberto pela
  mudança de situação, se o CRM aceitar.
- **Fora do escopo.** As mesmas ações pelos painéis do Hub, e agir num chamado do cliente que não foi aberto por uma ocorrência deste grupo.
- **Não verificado:** contra o CRM real. Coberto com CRM falso atrás do adaptador real, em Postgres real.

## Grupo é atendimento compartilhado (2026-12-23, sem migration)

No grupo vários atendentes falam com o mesmo cliente. Exigir que um assuma fazia um bloquear o outro. A posse deixa de ser condição para escrever e
colaborar **só em conversa de grupo**; na conversa privada nada muda.

| Ação no grupo | Quem pode |
|---|---|
| Escrever, mandar arquivo | `conversation.claim` (ou `conversation.manage`) e `group.read`; ninguém precisa assumir |
| Abrir ocorrência, abrir chamado | a permissão da ação (`service.create`, `ticket.create`) |
| Comentar no chamado, mandar mensagens e arquivos a ele | `ticket.update`, também no chamado aberto por outra pessoa |
| Mudar a situação do chamado ou encerrá-lo | `ticket.update` e: quem abriu o chamado, o responsável pela conversa ou `conversation.manage` |
| Finalizar ou transferir o atendimento | como antes: o responsável ou `conversation.manage` |

- **O que distingue as pessoas.** Quem abriu a ocorrência (`created_by_name`) e quem abriu o chamado (`opened_by_name`), mostrados no painel. Quem abriu o
  chamado é o autor da tentativa de criação confirmada (`ticket_external_create_attempts.actor_user_id`); chamado vinculado sem essa tentativa não tem autor,
  e a situação dele fica com o responsável ou o supervisor. O nome é o de exibição; sem ele, a tela diz
  "outro agente". O agente não lê a equipe (`membership.read`, 000034), mas recebe o nome do colega da mesma empresa por `tenant_peer_name` (000251): só o
  nome, nunca o e-mail; um nome que seja um endereço de e-mail não é devolvido. O agente do Hub, que não é membro, continua sem ver.
- **Assumir** continua existindo no grupo, opcional: serve para dizer quem está à frente e para finalizar. Escrever não assume.
- **O que não afrouxa.** `group.read` e a RLS de grupo, o escopo de filas do contrato do Hub, conversa aberta, linha ativa, a pausa por atendimento
  externo e a prova de que a ocorrência pertence à conversa. A regra vale também para o agente do Hub dentro do escopo dele.
- **Avisos automáticos** continuam sem ir a grupo; num grupo sem responsável a recusa passa a ser "sem canal", não "sem responsável".
- **Limite.** Dois atendentes podem responder ao mesmo tempo; não há aviso de "fulano está digitando".
