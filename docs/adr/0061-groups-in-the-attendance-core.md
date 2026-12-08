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
| G2 | Mensagens novas do grupo também em `messages`; envio ao grupo pela entrega comum; finalizar sem contato | A fazer |
| G3 | groupai, observador e API externa leem `messages`; remover intake e mídia duplicados | A fazer |
| G4 | Escopo de grupo delegável ao Hub | A fazer, com teste próprio |

## Consequências

- Uma regra por capacidade: o que vale para conversa vale para grupo (lista, atribuição, transferência, sessão), sem segunda implementação.
- **Decisão de produto pendente:** o papel `tenant_agent` não tem `group.read`. Hoje só supervisor e admin veem e assumem grupos. Para agentes atenderem grupos, o tenant concede `group.read` ao papel (tela de papéis) ou o produto muda o padrão.
- Custo das funções por linha nas tabelas de serviço não medido (pendência de benchmark antes de produção).
- O SSE do tenant ainda pode emitir id, estado e responsável de conversa de grupo para quem não tem `group.read`. O conteúdo continua protegido pela RLS. Corrigir na etapa G2.
- Down da 000209 recusa enquanto houver ticket ou sessão ligada a conversa de grupo.
