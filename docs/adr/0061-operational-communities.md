# ADR-0061: Comunidades Operacionais (agrupador organizacional de grupos/conversas, por tenant)

## Status
Accepted (2026-12-07, pacote "OMNIRA — Operational Communities & Group Management" do dono do produto).
Decisões de reconciliação arquitetural validadas pelo dono via pergunta direta nesta sessão (ver "Decisão
2" abaixo). Relacionado: ADR-0015 (grupos somente leitura), ADR-0055/0056 (observador de grupo),
ADR-0059 (organizador de grupos no Hub), ADR-0060 (memória/copiloto de grupo), ADR-0018 (Account/Contact).

## Contexto

O pacote pede uma camada visual/organizacional ("Comunidade") para que o agente identifique rapidamente
qual operação, contratante, empresa atendida e cliente final cada grupo de WhatsApp (e, opcionalmente,
conversa 1:1) representa — inspirada nas Comunidades do WhatsApp, mas evoluída para gestão profissional
multi-tenant, com indicadores de pendência/SLA, classificação determinística + sugestão por IA, e uma
visão consolidada no Hub para operações autorizadas (ex.: K3G atendendo clientes da Eletrochip).

Levantamento (Fase 0, auditoria de código) encontrou que parte relevante do que o pacote pede **já existe**,
espalhada em features anteriores:

- `wa_groups.account_id` (cliente principal) + `wa_group_additional_accounts` (clientes secundários) +
  `purpose` (`client_management|client_support|internal_management|internal_team|partner|supplier|other`)
  já classificam "quem é atendido" e "tipo operacional" por grupo (ADR-0059's addendum e migrations
  relacionadas). `channel_participants` já carrega empresa/função/"cliente do cliente" por participante
  (ADR-0015, addendums "identificar quem fala" e "Cliente do Cliente").
- `tickets.Status` (`open|in_progress|waiting|resolved|closed`) e `conversation_sla`
  (`running|at_risk|breached`, `internal/routing/engine/sla.go`) já cobrem o vocabulário de indicadores
  pedido na seção 9 do pacote — para conversas 1:1. Não existe hoje nenhuma ligação entre `wa_groups` e
  `conversations`/`tickets`.
- A ADR-0059 já implementou (Gates 1-5, flag `OMNIRA_GROUP_ORGANIZER_ENABLED=false` em todo ambiente) um
  catálogo de grupos + vínculo grupo↔tenant + relação comercial tenant↔tenant + endpoint
  `resolve-context` (resolved/ambiguous/no_access) — mas é uma camada **do Hub**, cross-tenant, só
  metadados, para o admin do Hub (`/admin/grupos`), não uma visão do agente dentro do seu próprio tenant.

Dois pontos não tinham solução existente e exigiam decisão:

1. Como a nova camada de Comunidade (tenant-scoped, visível ao agente) se relaciona com a camada já
   construída pela ADR-0059 (Hub-scoped, cross-tenant, admin-only)?
2. A seção 9 do pacote pede indicadores de "aguardando agente"/SLA por grupo — mas a ADR-0015 decidiu,
   de forma deliberada, que grupo **não tem** fila, atribuição nem SLA (grupo não tem dono único, não é
   um cliente 1:1), e tecnicamente `Conversation.ContactID` é obrigatório (`internal/conversations/domain/
   conversation.go:19,43`) — um grupo não tem um `Contact` único. Reabrir essa exceção sem decisão
   explícita contrariaria a ADR-0015 e o motivo registrado nela (grupo entrando na fila de clientes).

## Decisão

### 1. Comunidade é uma camada nova, tenant-scoped; a ADR-0059 continua sendo a camada do Hub — sem duplicar

`OperationalCommunity` vive em `internal/communities` (novo bounded context), sempre dentro do
`tenant_id` do dono do grupo/conversa (seção 11 do pacote: "Para o MVP, persistir comunidades dentro de
escopos de tenant"). Ela organiza:
- grupos (`wa_groups`, por referência de id — nunca duplicando linhas);
- opcionalmente conversas 1:1 (`conversations`, por referência de id).

A Fase 5 (Hub) desta feature **reaproveita** o mecanismo já pronto da ADR-0059
(`hub_group_catalog`/`hub_group_tenant_links`/`hub_tenant_relationships`/`resolve-context`) como a
projeção autorizada da Comunidade no Hub, em vez de construir uma segunda família de tabelas
cross-tenant. Nenhuma tabela nova de "Comunidade no Hub" é criada; o Hub continua vendo metadados
mínimos pela ADR-0059, agora também podendo exibir o nome da Comunidade de origem quando o catálogo
apontar para um grupo vinculado a uma.

### 2. Atendimento a partir de um grupo: só por ação manual explícita do agente (decisão do dono, 2026-12-07)

Avaliadas três opções: (a) ação manual explícita; (b) manual, mas pré-preenchida por sugestão de IA;
(c) nenhum SLA/chamado para grupo nesta fase. **O dono escolheu (a).**

- Dentro da thread do grupo, o agente aciona "Abrir atendimento", escolhendo explicitamente **quem** está
  sendo atendido — um `Contact` real (novo ou existente), nunca sintetizado automaticamente do JID do
  grupo. Isso preserva a ADR-0015 à risca: nada no pipeline de ingestão de grupo (webhook, observador,
  sugestões) cria `Conversation`/`Ticket` por si só.
- A ação cria um `Ticket`+`Conversation` de verdade, reaproveitando 100% do `tickets.Status` e do motor
  de SLA existente (`conversation_sla`) — zero tabela nova de atendimento/SLA para grupo.
- O SLA só começa a contar no clique humano, nunca por volume de mensagem — elimina o risco central que
  a ADR-0015 rejeitou (grupo entrando na fila de atendimento como se fosse um cliente 1:1).
- O contexto operacional (empresa atendida, cliente final, referência de contrato) para preencher essa
  tela vem do binding derivado (Decisão 4) — o agente não digita isso do zero quando o grupo já tem
  `account_id`/comunidade resolvidos sem ambiguidade.
- Fatia futura (fora desta ADR, precisa de ADR própria se/quando pedida): pré-preencher o botão a partir
  de `suggested_action` (ADR-0056) ou de um item `request` da memória do grupo (ADR-0060) — hoje o botão
  abre em branco ou com o contexto resolvido, mas sem sugestão de conteúdo.

### 3. Modelo de domínio (reuso explícito vs. novo)

Reaproveitado, sem mudança de schema:
- `wa_groups` (grupo), `conversations`/`tickets`/`conversation_sla` (atendimento 1:1 e SLA),
  `customer_accounts` (empresa/cliente), `channel_participants` (quem fala), `audit_events` (histórico
  de alteração — nenhuma tabela de auditoria nova).

Novo, aditivo, `tenant_id` + `FORCE ROW LEVEL SECURITY` em tudo (migrations a partir de `000208`):

- **`operational_communities`** — a Comunidade: nome, descrição, ícone, cor, `operational_type`
  (`direct|outsourced_isp|client_group|monitoring|internal|unclassified` — mapeia os Cenários A-F do
  pacote), `primary_account_id` opcional (FK `customer_accounts`), `contract_reference` opcional (texto
  opaco, mesmo padrão de `hub_tenant_relationships.service_reference` da ADR-0059 — nunca dado sensível
  de contrato), `sort_order`, `status (active|archived)`.
- **`community_item_links`** — vínculo N:N comunidade↔(grupo OU conversa): exatamente uma das colunas
  `group_id`/`conversation_id` não-nula (`CHECK`), `classification (primary|secondary)`,
  `origin (manual|rule|import|ai_suggested_approved)`. Única comunidade principal por grupo/conversa:
  `UNIQUE (tenant_id, group_id, classification) WHERE classification='primary' AND status='active'`
  (idem para `conversation_id`) — satisfaz a regra "uma comunidade principal por conversa, associações
  secundárias autorizadas" sem impedir múltiplas secundárias. Remover um vínculo nunca apaga o grupo/
  conversa/mensagens (soft: `status active|removed`, nunca `DELETE` físico da linha associada).
- **`community_classification_rules`** — regra determinística: `match_channel`, `match_provider_group_id`
  (ou padrão), `match_name_pattern`, `match_account_id`, `target_community_id`, `priority`, `is_active`.
- **`community_classification_suggestions`** — saída estruturada da IA (distinta de
  `wa_group_message_suggestions` da ADR-0056, que é por mensagem): `suggested_community_id` opcional,
  `suggested_account_id`, `suggested_operational_type`, `confidence NUMERIC`, `evidence TEXT`,
  `reason TEXT`, `needs_review BOOLEAN DEFAULT true`, `status (pending|approved|rejected)`. Nunca aplica
  sozinha — só grava sugestão; aprovação humana grava em `community_item_links` com
  `origin='ai_suggested_approved'`.
- **`community_user_preferences`** — por usuário: favorito, expandido/recolhido, ordenação customizada.
  `UNIQUE (tenant_id, user_id, community_id)`.

"Não classificados" (Cenário F) **não é uma linha de tabela** — é a consulta derivada de todo grupo/
conversa elegível sem `community_item_links` ativo com `classification='primary'`. Ausência de
classificação nunca interrompe ingestão (ADR-0015 G3 continua intocado).

### 4. `OperationalContextBinding` é derivado, nunca uma tabela de autorização

Não existe tabela `operational_context_bindings`. O contexto operacional (comunidade, contratante,
empresa atendida, cliente final, referência de contrato/ERP) é resolvido em tempo de leitura por um
serviço (`internal/communities/application/resolve_context.go`, Fase 2), espelhando o mesmo contrato
de 3 estados da ADR-0059 (`resolved|ambiguous|no_access`): cruza `community_item_links` (principal) →
`operational_communities.primary_account_id` ou `wa_groups.account_id` → `customer_accounts`. Se as duas
fontes de conta divergirem, ou houver mais de um vínculo principal ativo (não deveria, pela constraint,
mas a função trata defensivamente), o resultado é `ambiguous` e nenhuma ação externa (ERP, criação de
atendimento) prossegue sem contexto explícito escolhido pelo agente — cumprindo a seção 4 do pacote.
Isso satisfaz literalmente "não permitir que um agrupamento visual conceda acesso a dados": o binding só
lê o que a RLS já deixaria o ator ler; não é uma concessão nova.

## Alternativas rejeitadas

- **Criar uma segunda família de tabelas cross-tenant para "Comunidade no Hub"**: rejeitada — duplicaria
  exatamente `hub_group_catalog`/`hub_group_tenant_links`/`hub_tenant_relationships` da ADR-0059, que já
  resolve o mesmo problema e já tem testes adversariais prontos.
- **Deixar o observador/IA de grupo criar `Ticket` automaticamente a partir de uma mensagem**: rejeitada
  — reabre exatamente o risco que a ADR-0015 rejeitou (grupo nunca teve fila/SLA por decisão deliberada);
  o dono confirmou abertura manual.
- **Sintetizar um `Contact` a partir do JID do grupo para satisfazer `Conversation.ContactID`**: rejeitada
  — é a mesma ideia que a ADR-0015 já rejeitou para o perfil de participante (JID de grupo não é uma
  pessoa; `@lid` nem sempre tem telefone real).
- **`OperationalContextBinding` como tabela mutável de autorização**: rejeitada — contrariaria a regra do
  pacote ("agrupamento visual não concede acesso a dados"); vira serviço de leitura derivado.

## Consequências

- Nenhuma mudança em `wa_groups`, `wa_group_messages`, `conversations`, `tickets`, `conversation_sla`,
  `customer_accounts`, `channel_participants`, `audit_events` — tudo aditivo.
- Nenhuma tabela nova de autorização; RLS das tabelas novas segue exatamente o padrão `has_active_
  membership(tenant_id, current_user_id())` (mesmo template de `migrations/000207_wa_group_proposals.
  up.sql`), nunca reabrindo RLS de `wa_groups`/`conversations`.
- Reversibilidade: todas as migrations com `down`; feature flag própria (`OMNIRA_OPERATIONAL_
  COMMUNITIES_ENABLED`, OFF por padrão, no mesmo padrão de `OMNIRA_GROUP_ORGANIZER_ENABLED` em
  `internal/platform/config/config.go`) controla toda API/UI nova; schema aditivo inerte com a flag
  desligada.
- Risco aceito: "abrir atendimento" a partir de um grupo exige o agente escolher/criar um `Contact`
  explicitamente — mais fricção que uma criação automática, mas é exatamente a salvaguarda que a ADR-0015
  exigia e o dono confirmou.

## Questões em aberto
- Pré-preencher a abertura de atendimento a partir de `suggested_action`/memória do grupo: fica para ADR
  futura, se pedido.
- Glossário de `operational_type` pode precisar de valor configurável por tenant além dos 6 fixos, se um
  tenant fora do perfil NOC/ISP pedir — mesma lógica da "Questão em aberto" da ADR-0056 (texto livre vs.
  enum fechado); por ora enum fechado é suficiente para os Cenários A-F do pacote.

## Addendum — Fase 5 (Hub & Integrations): nenhuma projeção cross-tenant construída, por decisão

A Decisão 1 original previa que a Fase 5 "reaproveitasse" a ADR-0059 como projeção da Comunidade no Hub.
Investigando a implementação real, essa frase precisa de uma correção: a ADR-0059 não dá um atalho de
leitura cross-tenant gratuito — `hub_group_catalog`/`hub_group_tenant_links`/`hub_tenant_relationships`
são tabelas **novas, do próprio Hub**, com RLS própria baseada em `has_hub_manage_access(...)`; elas nunca
teriam acesso de leitura às tabelas desta ADR (`operational_communities` etc.), cuja RLS é
`has_active_membership(tenant_id, current_user_id())` — uma concessão de Hub (`effective_access_grants`)
nunca satisfaz essa condição, só uma linha real em `memberships` satisfaz.

**Decisão:** não construir nenhuma função nova nem tabela de catálogo para projetar Comunidades no Hub
nesta fatia. Fazer isso corretamente exigiria o mesmo padrão que a própria ADR-0059 reservou para o seu
caso mais simples (vincular `wa_groups`) e ainda não construiu: "uma função SECURITY DEFINER estreita
(devolve só o id, nunca enabled/nome/mensagens)" — uma superfície nova de risco de segurança que não tem
justificativa para ser aberta sem um pedido real do dono. "Para o MVP, persistir comunidades dentro de
escopos de tenant" (seção 11 do pacote) é tratado literalmente: **nenhuma** leitura cross-tenant de
Comunidades existe nesta entrega, nem através do mecanismo de delegação mais forte que a ADR-0059 oferece.

Prova, em Postgres real (`internal/hub/adapters/communities_isolation_test.go`): um agente do Hub com a
delegação MAIS forte possível sobre um tenant (`management_scopes` com `'groups'` **e** `can_manage=true`
no grant — exatamente o suficiente para ler o catálogo da ADR-0059 daquele tenant) continua lendo **zero**
linhas de `operational_communities`, `community_item_links`, `community_classification_rules`,
`community_classification_suggestions` e `community_user_preferences` daquele mesmo tenant. Testado também
com delegação parcial (sem `'groups'`) e com delegação completa num tenant **diferente**.

**Se uma fatia futura pedir essa projeção**, o caminho correto é uma ADR própria descrevendo exatamente o
que cruza a fronteira (provavelmente só nome/id da comunidade, nunca os vínculos ou a lista de grupos) por
uma função estreita — nunca abrir as policies de RLS das tabelas desta ADR para o mecanismo de delegação do
Hub.
