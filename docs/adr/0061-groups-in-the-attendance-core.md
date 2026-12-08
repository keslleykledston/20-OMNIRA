# ADR-0061: Grupos no núcleo de atendimento

## Status
**Aceito para a branch `refactor/omnira-product-simplification` em 2026-12-08 (missão de simplificação). Não implantado.** Revoga a premissa do ADR-0015 de que grupos não têm fila nem ticket; mantém dele a ingestão, o arquivo frio, a privacidade de terceiros e a IA opcional (ADR-0055/0060).

## Contexto

O produto decidiu que grupos de WhatsApp são canais de negócio completos: fila, responsável, atendimento, várias demandas simultâneas e chamados. O benchmark (docs/product/MARKET-BENCHMARK.md) não encontrou concorrente que documente isso, e é o principal diferencial do OMNIRA.

Hoje o grupo vive fora de `conversations` (`wa_groups`, `wa_group_messages`). Toda a pilha de atendimento depende de `conversation_id`: fila, atribuição, sessão de serviço, delegação do Hub, escopo de setor, tickets, fechamento e API externa. Uma tentativa de ligar ocorrências direto ao grupo (commit 68b9f727, revertido) vazou por RLS de INSERT e por sessões delegadas.

## Decisão

1. **O grupo ganha uma conversa** (`conversations.conversation_kind = 'group'`, `wa_group_id` → `wa_groups`), em vez de uma pilha paralela em `wa_groups`. `wa_groups` guarda os metadados (empresa, finalidade, IA, estado de leitura). Uma conversa aberta por grupo; várias demandas são `service_cases`/`service_tasks`, não várias conversas.
2. **Visibilidade:** política RLS RESTRICTIVE `FOR ALL` em `conversations` e em toda tabela de serviço que pende de uma sessão, caso ou tarefa de grupo. Só lê ou escreve quem tem `group.read` na própria filiação, ou uma sessão de sistema. Gatilhos impedem pontes entre caso de grupo e sessão comum.
3. **Hub:** grupos não são servidos por delegação nesta etapa (bloqueio explícito, sem depender de chave delegável). Liberar exige escopo de grupo no contrato e testes próprios.
4. **Automação:** conversas de grupo têm `automation_mode='none'`. Roteamento automático, flows, avisos de abertura e encerramento e envio ficam fora até a etapa de envio ao grupo.
5. **Estado de leitura** (`wa_groups.reading_state`: `pending`, `enabled`, `excluded`): distingue "ainda não classificado" de "excluído pelo admin". Captura de pendentes por empresa (`group_pending_capture`, desligada por padrão). Só grupos `enabled` alimentam IA, alertas, API externa e mídia.

## Etapas

| Etapa | Conteúdo | Estado |
|---|---|---|
| G0 | `reading_state` + captura de pendentes (migration 000208) | Implementado e testado em Postgres real |
| G1 | Conversa do grupo, RLS, guardas, `POST .../groups/{id}/attendance` (migration 000209, `OMNIRA_GROUP_CONVERSATIONS_ENABLED`) | Implementado e testado em Postgres real |
| G2 | Mensagens novas do grupo também em `messages` (entrada) e finalizar sem contato (migration 000210). Envio ao grupo fica para G2b | Entrada e finalizar implementados e testados em Postgres real (não implantado); envio a fazer |
| G3 | groupai, observador e API externa leem `messages`; remover intake e mídia duplicados | A fazer |
| G4 | Escopo de grupo delegável ao Hub | A fazer, com teste próprio |

## Consequências

- Uma regra por capacidade: o que vale para conversa vale para grupo (lista, atribuição, transferência, sessão), sem segunda implementação.
- ~~**Decisão de produto pendente:** o papel `tenant_agent` não tem `group.read`.~~ Decidido pelo dono em 2026-12-08: ver a seção "Agentes".
- Custo das funções por linha nas tabelas de serviço não medido (pendência de benchmark antes de produção).
- ~~O SSE do tenant ainda pode emitir id, estado e responsável de conversa de grupo para quem não tem `group.read`.~~ Corrigido na G2: a ponte de tempo real marca `group: true` a partir do banco e o SSE só repassa esses eventos a quem tem `group.read` (mesma função da RLS, reavaliada a cada recheck; erro = não repassa; Hub nunca).
- Down da 000209 recusa enquanto houver ticket ou sessão ligada a conversa de grupo.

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
  A linha pendente do pipeline do grupo para a mesma mensagem é removida na mesma transação (ainda invisível ao worker). Consequência até a G3:
  com a flag ligada, a aba Grupos e a visão de IA do grupo não têm a mídia das mensagens espelhadas.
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
- **RLS (migration 000210).** `messages.in_group_conversation`, mantida por gatilho BEFORE a partir da conversa (nunca pelo escritor), e guardas
  RESTRICTIVE em `messages`, `message_media`, `message_media_analysis` e nos encerramentos sem contato: só `group.read` (pessoa, sem Hub) ou
  sessão de sistema. SSE: ver Consequências.
- **API.** `ConversationItem`: `group_name`, `group_account_id`, `group_account_name` (só conversa de grupo). `MessageItem`:
  `author_participant_id`, `author_name`, `author_phone`, `reply_to_message_id` (só mensagem de conversa de grupo). Evento de tempo real: `group`.

## Agentes (decisão do dono, 2026-12-08)

O agente operacional (`tenant_agent`) atende grupos como canais normais, sem virar supervisor nem administrador.

- **Permissão.** Migration 000211: `group.read` ao papel de SISTEMA `tenant_agent` (`roles.tenant_id IS NULL`), `ON CONFLICT DO NOTHING`; o down remove só essa concessão. Papéis personalizados das empresas nunca são tocados. Nenhuma chave nova.
- **Conversa de grupo = conversa privada, pelo mesmo caminho.** Não há regra paralela: a lista do Inbox, a guarda de rota (`RefusesOutOfSectorScope`, que cobre `/conversations/{id}/...` e `/messages/{id}/...`, inclusive mídia de mensagem, assumir, transferir, ocorrências, chamados e finalizar), a atribuição (`assign.go`, que exige `group.read` de quem recebe) e o SSE usam as mesmas funções (`conversation_in_sector_scope`, `sector_scope_restricts`, RLS por empresa). `group_conversation_readable` (000209/000210) continua como barreira adicional: exige `group.read` na própria filiação e nenhum contexto de Hub. Resultado: com o escopo de setor desligado o agente vê todas as conversas da empresa, de grupo ou não; ligado, só as das filas de que é membro ativo, as atribuídas a ele, as sem fila e as de coatendimento, de grupo ou não.
- **Tempo real.** O evento `group: true` passa pelos dois filtros: `GroupsReadable` (group.read) E o filtro de setor (`ConversationVisible`), o mesmo do evento privado.
- **Arquivo bruto (aba Grupos: `GET .../groups`, `accounts-summary`, `.../messages`, `.../participants`, `.../media`).** Regra mínima escolhida: quem tem `group.manage` vê o arquivo inteiro (classifica os grupos); quem não tem é restrito exatamente quando o escopo de setor restringe suas conversas (`SectorScopeRestricts`), e então só vê os grupos cuja conversa de atendimento (a aberta, senão a mais recente) passa em `conversation_in_sector_scope`. Grupo sem conversa fica fora (fail closed). Fora do escopo = `404`, igual a grupo inexistente. Por quê: o arquivo nunca mostra ao agente mais do que o Inbox mostraria; sem escopo de setor o agente já vê toda conversa da empresa, então todo grupo habilitado também; um papel personalizado só com `group.read` continua funcionando como antes enquanto o escopo de setor está desligado. Papel personalizado com `group.read` + `group.manage` mantém o arquivo completo.
- **Mídia do arquivo.** A mensagem precisa pertencer ao grupo da URL (senão `404`); grupo `pending` só para `group.manage`; e a regra de escopo acima. Antes bastava o id da mensagem.
- **Administração continua com `group.manage`** (e as chaves `group.ai.*`): ativar/excluir grupo, configuração de ingestão, apagar histórico, IA observadora, canal de alerta, finalidade, vínculo com cliente, abrir atendimento (`POST .../attendance`) e a lista de grupos disponíveis. A tela já separa: "Ver atendimento" com `group.read`, "Abrir atendimento" só com `group.manage`. Não há razão operacional para o agente abrir o atendimento: a ingestão abre a conversa sozinha quando chega mensagem de grupo habilitado.
- **Hub (G4) continua fechado.** Teste: uma pessoa que é `tenant_agent` da empresa (logo, com `group.read` na própria filiação) e também agente de Hub com concessão viva incluindo `group.read` vê o mundo do grupo como membro e nada dele agindo pelo Hub. Para abrir a G4: escopo de grupo no contrato (quais grupos/filas), `group_conversation_readable` aceitar o contexto delegado só dentro desse escopo, `hub_inbox_items` aceitar conversa de grupo, SSE do Hub com o mesmo filtro e testes próprios de RLS, rota e tempo real.
- **Verificado em Postgres real** (RLS, modo enforce): `internal/groups/adapters` (TestAgentAttendsGroupConversationsUnderTheSameScopeAsPrivateOnes, TestMigration000211GrantsGroupReadToTheSystemAgentOnly e os testes antigos ajustados), `internal/hub/adapters` (TestHubDelegateWhoIsAlsoATenantAgentGetsNoGroupWhileActing e os de grupo), `internal/attendance/adapters` (finalizar), `internal/inbox/adapters` (SSE). Envio ao grupo segue para a G2b.
