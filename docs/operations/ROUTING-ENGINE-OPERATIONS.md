# Motor de roteamento (ADR-0044) — guia de operação

Estado: **LAB**. Mesclado em `main` e implantado em 2026-10-13 (api/worker/web `sha-1f30046`, migrations 124–133); `OMNIRA_ROUTING_ENGINE_ENABLED=true` com `OMNIRA_ROUTING_ENGINE_SINCE=2026-10-13T12:50:53Z` no `.env` (só conversas criadas depois entram). Este guia vale para operar, reverter e para outros ambientes.

> **Branch `simp/routing` (2026-12-08, NÃO implantada):** o rodízio legado e a flag foram retirados; o motor é o único distribuidor e as variáveis `OMNIRA_ROUTING_ENGINE_*` deixam de existir (ADR-0044 §11.12). Os §1, §2.6–2.7, §6 e §8 abaixo valem para o código de `main`; para a branch valem §10 (homologação) e §11 (piloto).

## 1. O que muda quando a flag liga
Com a flag **desligada** nada muda: o rodízio legado continua atribuindo, nenhuma tela nova altera comportamento, nenhum aviso é enviado. Com ela **ligada** (API e worker, mesmo valor):
- toda conversa nova passa por **uma só decisão** (`internal/routing/engine`): horário do setor → escala do atendente → presença → capacidade;
- fila **manual** também passa pelo motor (ele não atribui, mas aplica horário, aviso, SLA e transbordo);
- timers duráveis (`routing_engine_timers`) cuidam de abertura do setor, esperas de etapa e SLA — sobrevivem a reinício do worker.

## 2. Pré-requisitos e ordem de implantação
1. Ordem do dono (merge/implantação não são automáticos). Confirmar que `main` não ganhou migrations novas; se ganhou, **renumerar 124–133** antes de mesclar (`tools/validate-schema.sh`, `scripts/test-hub-migrations.sh`).
2. `scripts/backup-omnira-db.sh` e tags de volta `rollback-pre-*` (padrão dos deploys anteriores).
3. Gate completo da branch (`scripts/test-integration.sh`, de `git archive HEAD`) e `web`: `vitest run`, `tsc --noEmit`.
4. Implantar **api + worker + web juntos** (imagens de `git archive HEAD`, `docker compose up -d --no-deps --no-build --force-recreate`), migrations pelo serviço `migrate` com o diretório da árvore arquivada.
5. Com a flag ainda **desligada**: conferir `/healthz`, abrir *Atendimento* nas configurações (as telas leem e gravam; nada roteia).
6. *(Só para o código de `main` anterior a esta branch; nesta branch a flag não existe e este passo não se aplica.)* Ligar `OMNIRA_ROUTING_ENGINE_ENABLED=true` no `.env` do compose (o `docker-compose.yml` repassa o mesmo valor à API e ao worker; padrão `false`) e **recriar os dois juntos** (`docker compose up -d --no-deps --no-build --force-recreate api worker`). **Nunca** manter worker legado e worker do motor ao mesmo tempo numa fila: o SQL legado conta capacidade antes de travar a linha e dois workers no mesmo instante podem estourar a capacidade em 1 (achado pré-existente, `docs/delivery/ROUTING-ENGINE-STATE.md` §3b).
7. *(Só `main` anterior a esta branch; aqui o `routing_retry_at` substitui o `SINCE`, ver §11.)* **Janelas que já estavam abertas NÃO entram no motor** (ordem do dono, 2026-10-13): junto com a flag, definir `OMNIRA_ROUTING_ENGINE_SINCE=<instante da ligação, RFC 3339>` no `.env`. A varredura de segurança só recupera conversa de fila **manual** que o motor nunca viu se ela foi **criada a partir desse instante**; sem a variável essa recuperação fica desligada. Só o worker lê a variável. Não rodar a retroalimentação do §6.

## 3. Padrões entregues (decisão do dono, 2026-10-13)
Todos os atendentes ficam **disponíveis 24 h** (sem escala = sempre de turno) e entram no **Suporte** (fila padrão de transbordo; capacidade 5 — a confirmar). Depois se ajusta, caso a caso, horário, plantão e setor por atendente. Os setores Comercial, Financeiro e Suporte já existem (migration 123) e viram setores homônimos (124).

## 4. Configuração (Configurações › Atendimento)
| Tela | Para quê |
|---|---|
| **Setores** | agrupar grupos (filas); horário do setor; “Aviso fora do expediente” por grupo (opt-in; `{{proxima_abertura}}`) |
| **Horários** | comercial / 24 h / personalizado; fuso IANA (horário de verão automático); faixas por dia (faixa que termina antes de começar atravessa a meia-noite); feriados; exceções por período; **suspensão de emergência** (vence tudo) |
| **Escalas e plantões** | escala do atendente (global, por setor ou por grupo); listas de plantão/contingência com períodos de até 31 dias |
| **Transbordo e SLA** | cadeia de etapas por grupo (gatilhos, espera, destino fila/setor/plantão/atendente/Hub/fluxo), “quem pode atender agora”, metas de SLA (empresa/setor/grupo) e relógios |

Na conversa: painel **Roteamento e SLA** (setor, grupo, responsável, por que espera, próxima tentativa, SLA, histórico). Permissões: `agent.read` vê, `agent.manage` altera, `routing.override` libera “entregar com destino fechado / atendente fora da escala”, `tenant.manage` define o horário padrão da empresa. **Operador do Hub não administra nada disso** (404 — rotas não delegáveis); só vê o painel da conversa que já pode ler.

## 5. Monitorar (consultas somente leitura, como dono do banco)
```sql
-- onde estão as conversas
SELECT state, count(*) FROM routing_engine_state GROUP BY 1;
-- timers atrasados (deveria ser 0 por mais de alguns minutos)
SELECT kind, state, count(*), min(due_at) FROM routing_engine_timers
 WHERE state IN ('pending','leased') AND due_at < now() - interval '5 minutes' GROUP BY 1,2;
-- timers que desistiram (precisam de uma pessoa)
SELECT count(*) FROM routing_engine_state WHERE state = 'manual_required';
-- decisões recentes de uma conversa
SELECT created_at, trigger, decision, reason, destination, attempts
  FROM routing_engine_decisions WHERE conversation_id = '<id>' ORDER BY created_at;
-- SLA em risco / violado agora
SELECT metric, state, count(*) FROM conversation_sla WHERE state IN ('running','breached') GROUP BY 1,2;
```
Logs do worker: `routing: no eligible agent ... outcome=no_eligible_agent` aparece também para fila **manual** e para conversa que espera a abertura — é um resultado de negócio (a decisão foi gravada e a sessão confirmada), não uma falha; `routing engine: timer ... attempt N failed` (falha de timer; reentrega automática, desiste após o limite e a conversa vira `manual_required`), `routing: closed notice not sent` (aviso não saiu; a decisão não é afetada), `routing: flow ... could not be started` (etapa de fluxo pulada).

## 6. Retroalimentar conversas abertas ao ligar (requer aprovação do dono; escreve no banco)
Conversas abertas e sem dono só entram no motor quando algo as toca. Para colocá-las já, em janela combinada:
```sql
INSERT INTO outbox_events (id, tenant_id, event_type, aggregate_type, aggregate_id, correlation_id, payload)
SELECT uuid_generate_v4(), c.tenant_id, 'job.routing.assign.v1', 'conversation', c.id::text, uuid_generate_v4(), '{}'::jsonb
  FROM conversations c
 WHERE c.status = 'open' AND c.assigned_to_user_id IS NULL AND c.queue_id IS NOT NULL AND c.internal_user_id IS NULL
   AND NOT EXISTS (SELECT 1 FROM routing_engine_state s WHERE s.tenant_id = c.tenant_id AND s.conversation_id = c.id);
```
Não usar quando a decisão for "só conversas novas" (é o caso da implantação de 2026-10-13). Idempotente (o motor recusa o que já tem dono e repete a mesma decisão para o mesmo gatilho).

## 7. Diagnóstico rápido
| Sintoma | Causa provável | O que fazer |
|---|---|---|
| Conversa “aguardando abrir” depois do horário | timer atrasado ou worker parado | consulta de timers (§5); worker em pé? o timer tem lease de 2 min e é retomado por outro worker depois que ele expira; após 8 tentativas a conversa vira `manual_required` |
| Ninguém recebe, setor aberto | ninguém elegível: escala, offline, capacidade | tela *Transbordo e SLA* › “Situação agora” lista o motivo de cada atendente |
| Cliente não recebeu aviso fora do expediente | grupo sem texto, ou janela de 24 h da Meta fechada, ou fluxo já avisa | “Aviso fora do expediente” do grupo; o envio é melhor esforço e idempotente por episódio |
| Etapa de fluxo pulada | já havia fluxo em execução (`flow_busy`), fluxo despublicado ou filtro de canal | histórico da conversa mostra o motivo |
| Transbordo para Hub não ocorre | contrato inativo/fora do escopo ou nenhum operador do Hub apto a responder (`hub_not_ready`) | a empresa vê o contrato, não os operadores; falar com o Hub |
| `Menor carga` recusado (409) | motor desligado nesse ambiente (só código de `main`) | ligar o motor (API e worker); na branch `simp/routing` não há mais recusa |

## 8. Reverter
Desligar a flag (API e worker) e reiniciar: o rodízio legado volta a atribuir. **Grupos em `Menor carga`** continuam recebendo conversas com a flag desligada, mas distribuídas por **rodízio** (o legado não conhece o modo; tratá-los como rodízio evita deixar conversas paradas). Volte-os para `Rodízio` antes ou logo depois de desligar. Dados e telas permanecem (nada é apagado); conversas esperando abertura deixam de ter timer, mas continuam na fila e visíveis. Reverter a implantação: tags `rollback-pre-*`. **Não** rodar `down` de migration em produção sem o dono: os `down` existem para provar o ciclo up/down/up em banco descartável e são destrutivos em dados reais (apagam histórico de decisões e SLA, o aviso fora do expediente, etapas de fluxo e a permissão `routing.override` com suas concessões).

## 9. Limites conhecidos
- Feriados são cadastro manual (sem calendário nacional) — decisão do dono pendente.
- `operational_failure` não é gatilho de cadeia: presença (Valkey) fora do ar é reenfileirada, nunca transbordada.
- O corte de “conversa já atribuída ao fechar o expediente” é: nada muda (só conversas sem dono seguem `after_hours`).
- O motor decide uma conversa por vez (uma transação por decisão); candidatos por consulta limitados a 2000 pessoas (reportado como `candidates_truncated`). Na branch `simp/routing` a janela segue o rodízio (quem pode receber primeiro, depois o atendido há mais tempo), então todos recebem a vez; resta o caso extremo de mais de 2000 membros offline à frente.

## 10. Homologação local da retirada do caminho antigo (branch `simp/routing`)
Banco e NATS descartáveis; nunca o ambiente de produção.
1. `scripts/test-integration-one.sh` (com `VERBOSE=1`) nos pacotes `./internal/routing/engine`, `./internal/routing/adapters`, `./internal/worker/routing`, `./internal/sectors/adapters`, `./internal/inbox/adapters`, `./internal/flows/adapters`, `./internal/flows/application`, `./internal/tenancy/adapters`, `./internal/conversationcontrol`, `./internal/external/adapters`, `./internal/groups/adapters`, `./internal/hub/adapters`; depois o gate completo `scripts/test-integration.sh` (sem argumentos) e `scripts/test-migration-sequence.sh` (a fatia não tem migration).
2. Conferir que o binário não lê mais a flag: `grep -rn OMNIRA_ROUTING_ENGINE apps internal docker-compose*.yml` vazio.
3. Stack local (compose de desenvolvimento, `.env` **sem** `OMNIRA_ROUTING_ENGINE_*`), empresa de teste com 2 atendentes:
   - fila `round_robin` sem calendário: 4 conversas novas → 2 para cada, alternando (`assignment_events.reason='round_robin'`, `actor_source='system'`);
   - capacidade 1 num atendente e 0 no outro: o de 0 continua recebendo;
   - atendente “indisponível” na fila ou com perfil desativado: não recebe; reativado: recebe na próxima;
   - `routing_require_presence=true` com Valkey parado: nada atribuído, log `presence_unavailable`, job reentregue; Valkey de volta: atribui;
   - fila manual com calendário fechado e aviso: a conversa nova recebe o aviso uma vez, fica `waiting_open`, ninguém é atribuído; ao abrir, aviso de abertura (se configurado);
   - transbordo `no_eligible_agent` → outra fila: a conversa muda de fila e é distribuída lá;
   - conversa “antiga”: `UPDATE conversations SET routing_retry_at=NULL` numa conversa manual aberta sem estado → a varredura não a pega (`routing_engine_state` continua sem linha); transferi-la de fila → o motor a assume; conversa antiga com dono → nunca troca de dono;
   - conversa de grupo: nenhum estado/timer/atribuição;
   - criar fila `least_loaded` pela tela: aceita (antes 409 com o motor desligado).
4. Consultas do §5 sem timers atrasados nem `manual_required` inesperado.

## 11. Plano de piloto controlado na K3G (não executar sem ordem do dono)
Contexto: produção já roda o motor para conversas criadas depois de 2026-10-13 12:50Z; a retirada muda pouco na prática (o legado não roda lá). O risco real é a imagem nova e as conversas anteriores ao motor.
1. **Antes:** backup (`scripts/backup-omnira-db.sh`), tag de volta das imagens atuais; levantar, como dono do banco e só leitura: conversas abertas sem dono por modo de fila, quantas sem linha em `routing_engine_state`, quantas com `routing_retry_at IS NULL` em fila manual (essas continuam fora da varredura) e quantas `least_loaded`.
2. **Implantar** api + worker juntos (de worktree limpo), removendo `OMNIRA_ROUTING_ENGINE_ENABLED`/`_SINCE` do `.env` (sobrando, são ignoradas). Sem migration.
3. **Janela de observação** (horário comercial, um dia, dono acompanhando): K3G_Solutions como empresa piloto; olhar a cada hora: §5 (timers atrasados = 0, `manual_required` estável), log do worker sem erro novo de roteamento, `assignment_events` de sistema com contagem coerente com o volume, nenhuma conversa antiga mudando de dono (`assignment_events` de conversas com `created_at < '2026-10-13 12:50Z'` = 0 além das transferências feitas por pessoas).
4. **Testes reais** (número de teste, sem cliente): conversa nova em cada setor padrão dentro e fora do horário; transferência entre filas; atendente indisponível.
5. **Critério de sucesso:** nenhuma conversa sem destino que antes teria, nenhum aviso duplicado, nenhuma atribuição a quem estava indisponível/offline. **Reverter:** voltar às imagens ANTERIORES pela tag do passo 1 (só elas leem a flag) e `OMNIRA_ROUTING_ENGINE_ENABLED=true` + `_SINCE` de volta no `.env` (o código antigo volta a ler); dados não precisam de reversão (a fatia não altera schema).
