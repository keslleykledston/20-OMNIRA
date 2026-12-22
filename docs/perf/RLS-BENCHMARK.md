# RLS benchmark (owner item 7)

Status: measured on a disposable PostgreSQL 16 (no production data, no production server). Branch `simp/rls-perf`. Nothing here is deployed.

## Method

- Test: `internal/inbox/adapters/rls_bench_integration_test.go`, run with
  `OMNIRA_RLS_BENCH=1 VERBOSE=1 TIMEOUT=40m scripts/test-integration-one.sh ./internal/inbox/adapters TestRLSCostOnRepresentativeVolumes`.
  Throwaway `postgres:16-alpine` with the production migrator, signed session context in mode **enforce**, default server settings (JIT on).
- Volumes, per tenant, 2 tenants of the same size: 20 000 contacts and private conversations (half open), 10 messages each (200 000),
  10 000 open service sessions (one per open conversation); on schemas that have group conversations also 30 enabled WhatsApp groups with an
  open group conversation and 3 000 messages each (90 000). Totals: main 400 000 messages / 40 000 conversations; branch 580 000 / 40 060;
  20 000 sessions in both.
- Every product number is the **application role under RLS**: HTTP through the real handler + authorization middleware (25 requests, p50/p95),
  and `EXPLAIN (ANALYZE, BUFFERS)` execution time inside a tenant session (median of 7). The table owner (bypasses RLS) is printed only as the
  reference that isolates what the policies cost on the same plan input; it is never the product's number.
- Users: supervisor (`tenant_supervisor`, holds `group.read`), agent (`tenant_agent`, holds `group.read` since 000214), and a member whose
  custom role is `tenant_agent` minus `group.*` (every group guard evaluates both sides).
- Per-call cost of a policy helper: `SELECT count(*) FROM generate_series(1,10000) g WHERE fn(CASE WHEN g > 0 THEN $tenant END, ...)` as the
  application role in a tenant session; (median - median of the bare loop) / 10 000. The CASE keeps the call per row (no one-time filter).
- origin/main baseline: detached worktree of `origin/main` (a6782bf3, before 000211/000212) with the same test file; the file skips group
  seeding and group-only measurements when `conversations.wa_group_id` / `wa_groups.reading_state` do not exist.
- One run at a time. Host load (`uptime`, 1-min) at start/end of each run is listed with it. The host is shared and loaded: differences under
  ~20 % between runs are noise, not findings.

Runs (logs on the host, not in git): main `rls-bench-main.log` (load 5.2 / 5.1) and `rls-bench-main-2.log` (5.0 / 4.2, adds the jit=off row), branch before the fix `rls-bench-branch-before-clean.log`
(5.6 / 4.8), branch after 000216 `rls-bench-branch-after.log` (6.6 / 4.3), plus one diagnostic run with `auto_explain` (timing on) used only
for plan breakdown, never for the numbers below. A first branch run had `auto_explain.log_nested_statements=on`; its numbers are discarded
(instrumentation of every nested statement inflates them).

## Results

| Measurement (application role) | origin/main | branch before | branch after 000216 | owner (ref.) |
|---|---:|---:|---:|---:|
| HTTP inbox list, agent, first page (p50) | 2 139 ms | 4 687 ms | 4 682 ms | |
| HTTP inbox list, supervisor, first page (p50) | 982 ms / 2 137 ms (two runs) | 4 664 ms | 3 626 ms | |
| HTTP inbox list, member without group.read (p50) | 1 004 ms | 3 515 ms | 3 533 ms | |
| HTTP inbox list, supervisor, first page, **jit=off** (p50) | **768 ms** | not measured | **764 ms** | |
| HTTP inbox list, supervisor, status=open (p50) | 981 ms | 3 537 ms | 3 562 ms | |
| HTTP inbox list, supervisor, search (p50) | 126 ms | 140 ms | 133 ms | |
| HTTP messages of a private conversation (p50) | 7.6 ms | 5.1 ms | 4.9 ms | |
| HTTP messages of a group conversation (p50) | n/a | 4.8 ms | 4.9 ms | |
| SQL open conversations, newest 50 | 0.88 ms | 9.90 ms | 1.62 ms | 0.04 ms |
| SQL count open conversations | 53.9 ms | 62.4 ms | 56.5 ms | 2.5 ms |
| SQL messages page, private conversation | 0.69 ms | 0.65 ms | 0.61 ms | 0.03 ms |
| SQL messages page, group conversation | n/a | 16.5 ms | 2.85 ms | 0.04 ms |
| SQL service session of a conversation | 0.38 ms | 0.71 ms | 0.39 ms | 0.02 ms |
| SQL count open service sessions (supervisor) | 48.6 ms | **3 425 ms** | **53.6 ms** | 1.0 ms |
| SQL count open service sessions (no group.read) | 50.7 ms | **3 228 ms** | **55.4 ms** | 1.0 ms |
| SQL message search (body ILIKE), 50 | 548 ms | 603 ms | 584 ms | 0.03 ms |

The first agent request of a run carries warm-up (main agent p50 2.1 s vs supervisor 0.98 s on the same statement); compare supervisor rows.

### Per-call cost of the helpers (application role, tenant session, enforce mode)

| Helper | before (supervisor / no group.read) | after 000216 |
|---|---:|---:|
| `has_active_membership` (tenant policy, pre-existing) | 4.9 / 5.0 us | 4.5 / 5.0 us |
| `actor_has_permission(.., 'group.read')` | 10.8 / 13.7 us | 10.2 / 14.1 us |
| `group_conversation_readable` | **294.6 / 293.5 us** | **18.7 / 23.7 us** |
| its parts: `is_system_admin()`, `ctx_acting_present()`, `acting_hub()`, `current_user_id()` | 2.2-2.9 us each (diagnostic run) | 2.3-2.8 us each |
| `conversation_is_group` (private conversation) | 10.7 / 11.0 us | 11.1 / 11.3 us |
| `service_session_is_group` (private session) | 21.7 / 21.8 us | 11.4 / 11.6 us |
| `service_case_is_group` (case that does not exist) | 59.0 / 58.2 us | 57.1 / 57.7 us |

## Root causes

1. **`group_conversation_readable` cost ~295 us per call although its parts add up to ~21 us.** It is a SQL function that cannot be inlined
   (`SET search_path`) and whose body calls another SQL function that runs a query (`actor_has_permission`). On a throwaway database
   (mode off, owner session, JIT on and off: same result) the same expression measured 165 us as SQL, 16 us as PL/pgSQL, 15 us inlined (no
   `SET`); a SQL wrapper around `actor_has_permission` alone already cost 155 us, a SQL wrapper around `is_system_admin()` alone 1.2 us. So the
   cost is the SQL-function-inside-SQL-function call, not the checks. Likely mechanism (not proven from the PostgreSQL source): the outer SQL
   function's body gets a fresh execution state per call, so the inner function is set up again on every row; PL/pgSQL keeps its plans.
2. **The service_sessions group guard (000212) paid it on every row**, private rows included:
   `conversation_id IS NULL OR group_conversation_readable(tenant_id) OR NOT conversation_is_group(...)` -> 10 000 x ~300 us = the 3.4 s.
   The same ordering (`group_conversation_readable(...) OR NOT ..._is_group(...)`) is used by the guards of service_case_sessions, service_cases,
   service_tasks, context_events, external_record_requests, service_external_links, service_command_receipts, service_session_episodes,
   message_media and message_media_analysis (000212/000213). Those tables are not seeded by this benchmark; their per-row cost is now
   ~19-24 us (readable) instead of ~295 us, not measured per table.
3. **The inbox list (`ListConversations`) is dominated by JIT compilation, not by RLS checks.** Diagnostic plan (branch, supervisor, timing on):
   execution of the plan ~2.0 s, of which the `w` lateral (first unanswered inbound message: two scans of ~10 messages per open conversation,
   10 000 loops) ~1.5 s; plus **JIT 2.7-3.0 s per call** ("Functions: 868; Optimization ~1.5 s, Emission ~1.2-1.4 s"). The policies inline
   dozens of InitPlans/SubPlans per table reference, which inflates the plan cost estimate (569 724 in the diagnostic run, 592 144 in an earlier one) above `jit_optimize_above_cost` /
   `jit_inline_above_cost` (500 000), so PostgreSQL JIT-compiles hundreds of functions for every request. With `jit=off` for the same handler and
   data: 764 ms vs 3 626 ms. With JIT off, origin/main and the branch cost the same (768 vs 764 ms): the structure (all open conversations,
   three LATERAL lookups each, then top-N) and the per-row RLS work are not made worse by the branch. With JIT on, main measured 0.98-2.2 s
   across runs and the branch 3.5-4.7 s: the branch's extra policy expressions (`conversations_group_guard` is repeated inside every policy
   SubPlan that reads conversations; 868 JIT functions) make the compilation longer. The main plan was not captured, so its JIT breakdown is
   **not verified**.

## Fix applied (migration 000216, same security meaning)

- `group_conversation_readable` rewritten as PL/pgSQL with the 000212 expression unchanged (same volatility, same `search_path`, still not
  SECURITY DEFINER). 295 -> 19 us per call; every group guard benefits, group rows included.
- `service_sessions.in_group_conversation`, kept by a BEFORE trigger from the conversation (the 000213 pattern for messages); the guard becomes
  `NOT in_group_conversation OR group_conversation_readable(tenant_id)`. Equivalent because a session's tenant/conversation never change
  (000150 update trigger), the conversation exists while the session does (FK), and a conversation never changes group-ness (000212 trigger).
  The trigger recomputes on any write naming the column, so it cannot be forged (test `TestGroupConversationSessionFlagCannotBeForged`).
- `service_session_is_group` reads the flag instead of joining conversations: 21.7 -> 11.4 us.
- No index added.

Result: count open service sessions 3 425 ms -> 53.6 ms (main 48.6 ms); group messages page 16.5 -> 2.85 ms; open conversations newest 50
9.9 -> 1.6 ms. The inbox list is unchanged by 000216 (it is JIT-bound, cause 3).

## Proposal (not done in this task): inbox list

1. **Turn JIT off for the inbox list's transaction** (`SELECT set_config('jit','off',true)` before the statement), exactly as the Hub already
   does (`internal/hub/adapters/http.go` `noJIT`, ADR-0040, migration 114 for the delegated context). Expected effect, measured with the same
   handler on a `jit=off` pool: 3.6 s -> 0.76 s at 10 000 open conversations (origin/main: 0.98-2.2 s with JIT, 0.77 s without). Risk: low; transaction-local, no
   semantic change; long analytic statements in the same transaction would also run without JIT (there are none in that handler). Alternative
   with wider reach: `ALTER ROLE omnira_app SET jit = off` (affects every statement of the app role; needs its own measurement).
2. **Then the structure** (pre-existing on main): the list evaluates all open conversations with three LATERAL lookups and only then takes the
   top 50. Keeping the last activity on the conversation (a `last_message_at` column maintained by the message insert path, or the existing
   `updated_at` if it is proven to track it) would let the list read 50 rows through an index on `(tenant_id, status, last_activity DESC)` and
   compute the LATERALs only for those. Expected: from O(open conversations) to O(page). Risk: medium (a new write path on every message,
   backfill, a new index that must be justified by this measurement, unread/"waiting since" semantics must stay identical). Needs its own ADR
   note and a before/after run of this benchmark.
3. `message search (body ILIKE)` ~580-600 ms is pre-existing (main 548 ms) and is a sequential scan with the policy per row; out of scope.

## Not verified

- Production data distribution and production hardware; the host was shared and loaded during every run.
- `TestGroupConversationChannelSaysWhetherTheGroupCanBeAnswered` (inbox adapters) fails with AND without 000216: it expects `tenant_agent` to
  lack `group.read`, which 000214 granted (same stale assumption 99c4501f fixed in the hub test). Not changed here.
- Per-table cost of the group guards on cases, tasks, links, events, requests, receipts, episodes, media (not seeded).
- The origin/main plan for the inbox list (no auto_explain on the main runs).
- The mechanism behind cause 1 is inferred from measurements, not read in the PostgreSQL source.

## Final tree (integration branch, 000216 + inbox JIT off), 2026-12-08

Load 5.6–7.0. Same benchmark, app role, enforce.

| Measurement | Result |
|---|---|
| HTTP inbox list, supervisor, first page (p50 / p95) | 820 ms / 1950 ms |
| HTTP inbox list, member without group.read (p50) | 786 ms |
| HTTP inbox list, supervisor, status=open (p50) | 789 ms |
| HTTP inbox list, agent, first page (p50) | 1912 ms — measured FIRST in the run (cold cache); not isolated, not concluded |
| SQL count open service sessions | 50.5 ms (owner 1.1 ms; origin/main 48.6 ms) |
| SQL messages page, group conversation | 2.2 ms |
| SQL message search ILIKE | 596 ms (pre-existing, same on origin/main) |

Codex review of 000216: no CRITICAL/HIGH/MEDIUM; the LOW (forged-false INSERT on a group conversation) is covered by
`TestGroupConversationSessionFlagCannotBeForged`.

## Hub delegado (agente do Hub agindo pela empresa), 2026-12-08

Branch `simp/hub-bench` (base 45e2c481). Item 7 do dono e a pendência MEDIUM do ADR-0062 G4 ("a guarda de grupo chama
`actor_has_permission` por linha no contexto delegado"). Nada implantado.

**Método.** `internal/hub/adapters/hub_rls_bench_integration_test.go` (`TestHubDelegatedRLSCost`), com
`OMNIRA_RLS_BENCH=1 VERBOSE=1 TIMEOUT=90m HUB_BENCH_COMPARE=1 HUB_BENCH_REPS=5 scripts/test-integration-one.sh ./internal/hub/adapters TestHubDelegatedRLSCost`.
Postgres 16 descartável, migrator de produção, papel de aplicação, contexto assinado em modo **enforce**. HTTP pelos handlers reais
(`Delegable` → `AuthorizationMiddleware` → handler, `X-Omnira-Acting-As: hub:<id>`, `WithGroupConversations(true)`); 1 aquecimento + 5 medições por rota
(o p95 de 5 amostras é praticamente o máximo). SQL: `EXPLAIN (ANALYZE, BUFFERS)` no contexto delegado (`lock_served_tenant`, a mesma porta do
middleware), mediana de 5. Custo por chamada: o laço de 10 000 linhas do benchmark do membro. `HUB_BENCH_COMPARE=1` desfaz a 000224 com o próprio
`.down.sql`, mede o "antes", reaplica o `.up.sql` e mede o "depois" **no mesmo banco semeado e na mesma sessão do host**.

**Volume (ISP / terceirização).** 1 hub atendendo 4 empresas; por empresa 4 filas (Suporte, Financeiro, Comercial, Cobrança), 10 000 conversas
privadas (metade abertas, espalhadas nas filas) com 10 mensagens, 1 sessão de atendimento a cada 2 abertas, 20 grupos `enabled` com conversa aberta
(espalhados nas filas) e 1 500 mensagens cada, 1 sessão por conversa de grupo, projeção do Hub (`hub_inbox_items`) com todas as conversas. Total:
520 000 mensagens, 40 080 conversas, 10 080 sessões. Contrato modo **all** e modo **listed** (2 das 4 filas). Sujeitos: supervisor e agente
membros da empresa (referência), delegado com `group.read` (teto e concessão) e delegado sem `group.read`; chaves comuns
`conversation.read/.reply/.claim, contact.read, media.read, service.read/.create/.update`.

**Carga do host (1 min, início/fim):** exploratório `hub-bench-1.log` 22,7 / 23,6 (interrompido, ver abaixo); antes×depois `hub-bench-3.log`
28,3 / 22,2; depois completo `hub-bench-4.log` 35,7 / 48,3. Host compartilhado com outros agentes rodando testes de integração ao mesmo tempo: só
diferenças muito acima de 20 % são achados. Logs em `/data/cafegpt/tmp/claude-1000/s/206104445057/scratchpad/` (`hub-bench-{1,3,4}.log`,
`list-plan-delegate.txt`, `gates.log`), fora do git.

### Gargalo achado (provado) e causa

A lista do Workspace delegado levava **~45 s** por página (supervisor membro, mesmos dados: ~3,8 s). Plano capturado
(`list-plan-delegate.txt`, delegado, jit off): 49,1 s de execução, quase tudo no LATERAL `w` ("esperando desde"): para cada conversa de grupo aberta
ele lê todas as mensagens inbound (1 500, grupo não tem saída), e cada uma dessas 30 000 linhas pagava a guarda de `messages`
(`group_conversation_readable`) **e**, pela política delegada de `messages`, a de `conversations` (`group_conversation_access`, 55 000 laços de
0,44 ms). Custo por chamada no contexto delegado: `actor_has_permission` **756 µs** (membro 12,6 µs), `group_conversation_readable` **829 µs**
(membro 26 µs), `delegated_permissions` sozinho 137 µs: função SQL chamando função SQL (`actor_has_permission` → `delegated_permissions`),
montada de novo a cada linha (mesmo mecanismo da causa 1 acima). As guardas que testam `group_conversation_readable` primeiro
(`service_tasks`, `service_cases`, `context_events`, ...) pagavam isso também nas linhas privadas.

### Correção: migration 000224 (mesmo significado)

O CONJUNTO de empresas cujas conversas de grupo o contexto pode ler é calculado **uma vez por comando** (sub-select sem correlação = InitPlan, o
padrão de `acting_scope()` da 000114) e cada linha só testa `tenant_id = ANY(conjunto)`. `group_readable_tenants(p_reach)` avalia, para cada
candidata, as MESMAS funções de antes (`actor_has_permission`, `group_conversation_hub_reach`); candidatas = empresas onde a pessoa tem filiação ou
concessão (`group_candidate_tenants`, SECURITY DEFINER, só ids da própria pessoa) ou a empresa do contexto delegado; sessão de sistema = termo
`(SELECT is_system_admin())`. A guarda de `conversations` mantém por linha só o alcance da aba do Hub com a fila (`group_conversation_hub_reach(t,
fila, true)`), que depende da linha. As 14 guardas de grupo mudam; `group_conversation_readable/access` ficam (SSE e Go). Nada é guardado entre
comandos. Down restaura as expressões exatas. Equivalência provada por `TestGroupReadableSetAnswersLikeThePerRowPredicate` (10 sujeitos × 3
empresas × 3 filas, em 6 estados da cadeia: viva, concessão revogada, chave fora da concessão, fora do teto, fila fora do contrato, filiação
inativa; mais leitura/escrita, tenant B, sistema); vermelho sem a 000224 (função inexistente), verde com ela.

### Resultados (papel de aplicação, enforce; antes×depois na mesma sessão, `hub-bench-3.log`)

| Medida | membro supervisor antes | membro depois | delegado +group.read antes | delegado +group.read depois | delegado −group.read antes | depois | owner (ref.) |
|---|---:|---:|---:|---:|---:|---:|---:|
| HTTP lista, 1ª página (p50) | 3 820 ms | 589 ms | **45 626 ms** | **376 ms** | 213 ms | 207 ms | |
| HTTP lista, página 2 (cursor) | 1 163 ms | 452 ms | 289 ms | 340 ms | 339 ms | 242 ms | |
| HTTP lista, filtro de fila | 1 199 ms | 279 ms | **11 147 ms** | **242 ms** | 210 ms | 135 ms | |
| HTTP lista, busca q= | 194 ms | 78 ms | 122 ms | 106 ms | 119 ms | 63 ms | |
| HTTP histórico (status=closed) | 1 071 ms | 445 ms | 288 ms | 328 ms | 272 ms | 213 ms | |
| HTTP lista, só grupos | 2 676 ms | 173 ms | **42 362 ms** | **166 ms** | 40 ms | 79 ms | |
| HTTP mensagens, conversa privada | 30 ms | 9 ms | 39 ms | 111 ms | 48 ms | 66 ms | |
| HTTP linha do tempo, privada | 18 ms | 5 ms | 35 ms | 31 ms | 106 ms | 48 ms | |
| HTTP mensagens, conversa de grupo | 19 ms | 11 ms | 134 ms | 32 ms | **1 160 ms** (vazia) | **67 ms** (vazia) | |
| HTTP mensagens de grupo, página 2 | 27 ms | 12 ms | 109 ms | 28 ms | | | |
| SQL conversas abertas, 50 mais novas | 33 ms | 35 ms | 23 ms | 13 ms | 27 ms | 10 ms | 0,05 ms |
| SQL contar conversas de grupo | 1,5 ms | 1,4 ms | 22 ms | 7,6 ms | 20 ms | 5,4 ms | 0,02 ms |
| SQL página de mensagens, grupo | 3,2 ms | 1,7 ms | 85 ms | 10 ms | **1 099 ms** | **3,3 ms** | 0,04 ms |
| SQL contar mensagens de 1 grupo (1 500) | 45 ms | 12 ms | **2 296 ms** | **12 ms** | 1 212 ms | 3,5 ms | 0,15 ms |
| SQL contar mensagens de grupo da empresa (30 000) | 1 722 ms | 1 079 ms | **23 937 ms** | **76 ms** | 23 524 ms | 55 ms | 36 ms |
| SQL contar sessões abertas | 17 ms | 17 ms | 13 029 ms | 12 218 ms | 12 952 ms | 12 491 ms | 0,4 ms |

Modo **listed** (2 das 4 filas, depois, `hub-bench-3.log`): delegado +group.read lista 186 ms, filtro de fila 177 ms, só grupos 89 ms, mensagens de
grupo 41 ms; −group.read lista 166 ms. Rodadas diferentes de p50 abaixo de ~100 ms variam com a carga (ex.: mensagens privadas do delegado 39 → 111 ms na mesma rodada: ruído, não regressão: numa mensagem privada a guarda já parava em `NOT in_group_conversation` antes e depois). Rodada completa só "depois" (`hub-bench-4.log`, carga maior): delegado +group.read lista 325 ms, supervisor
1 519 ms (a primeira medida do supervisor oscilou 589–1 519 ms entre rodadas: carga, não concluído).

| Outras medidas (depois, `hub-bench-4.log`) | Resultado |
|---|---|
| `GET /me/operations?include=waiting,limited` (4 operações delegadas com contagem) | delegado +group.read 1 054 ms (listed 956), −group.read 689 ms; membro sem operação de Hub 7,7 ms (não equivalente) |
| SSE delegado, ciclo de recheck (AuthorizeServing + ScopeUnrestricted + GroupsReadableServing, 3 transações) | p50 27 ms / p95 36 ms (all); 47 / 89 ms (listed) — a cada `DelegatedRecheck − DatabaseTimeout` (padrão 15 s) |
| SSE delegado, filtro por evento (`ServingConversationVisible`) | p50 15,5 ms (all), 25 ms (listed) |
| Revogação: concessão revogada → próxima requisição (lista e mensagens de grupo) | 404 em 2,5–2,8 ms (p50, 5 tentativas cada); recheck do SSE recusa em 1,6 ms |
| `group.read` tirado da concessão / do teto, fila fora do contrato → mensagens do grupo | próxima requisição já vazia (200 com 0 itens, a mesma resposta de uma conversa inexistente) em 20–26 ms |
| Tempo até o stream SSE cair após revogação | limitado pelo intervalo do recheck (padrão 15 s, código `sse.go`); não medido de ponta a ponta |

### Ficou aberto (medido, não corrigido aqui)

- **Sessões de atendimento no contexto delegado (pré-existente, 000154).** `service_sessions_acting_scope` chama
  `service_conversation_visible()` por linha: **5,0 ms por chamada** no delegado (membro 0,23 ms; cada chamada refaz a consulta de conversas com
  as InitPlans de `acting_scope()` da política delegada). Lista de sessões abertas no formato da rota `GET .../service-sessions` (50 mais novas):
  281 ms delegado × 20 ms membro; painel (sessão de uma conversa) 11 ms × 0,4 ms; contar todas as abertas 12–14 s (nenhuma rota faz isso hoje). Não
  tem relação com grupos e a correção exige reestruturar as políticas da 000154 (calcular a visibilidade por comando, como a 000224): fica proposta,
  com este benchmark como prova de antes/depois.
  **Impacto em jornada real (verificado 2026-12-08):** o front só usa sessões por conversa/por id (`web/src/lib/serviceContext.ts`: abrir,
  status, encerrar, linha do tempo com `limit: 50`) — o caminho de 11 ms; nenhuma tela lista ou conta todas as sessões do delegado, e os
  jobs do worker rodam como sistema, fora da política delegada. Sem evidência de jornada afetada: não corrigido (não otimizar o
  hipotético). Gatilho para corrigir: qualquer rota nova que liste/conte sessões no contexto delegado — usar paginação por cursor e não
  contar o total.
- `GET /me/operations?include=waiting` ~1 s para 4 empresas × 10 000 itens da projeção (opt-in, contagem). Sem referência equivalente de membro.
- `actor_has_permission` no contexto delegado continua 756 µs por chamada; depois da 000224 nenhuma guarda de grupo o chama por linha, mas
  qualquer política nova que o chame por linha paga isso.
- Supervisor membro: contar 30 000 mensagens de grupo ainda 1 079 ms (outras políticas de membro por linha; não investigado).
- Gates: `internal/groups/adapters`, `internal/servicectx/adapters`, `internal/inbox/adapters`, `internal/attendance/adapters` ok;
  `internal/hub/adapters`: `TestMyOperationsWaitingPerOperation` falha COM e SEM a 000224 (pré-existente, não tocado);
  `TestHubEvents_ABurstIsOneSignal...` falhou uma vez no pacote inteiro sob carga ~30 e passou 3× isolado com a 000224 (instável sob carga).

## Observador de IA dos grupos — migration 000248 (2026-12-22)

O observador (ADR-0055) roda `Claim` como sistema a cada 5 s sobre todo o histórico de grupos. As políticas de leitura de `wa_groups`,
`wa_group_messages`, `wa_group_message_suggestions` e `wa_group_message_analysis` chamavam `has_active_membership()`, `current_user_id()` e
`is_system_admin()` por linha. A 000248 aplica o padrão da 000114/000224 (parte que não depende da linha em InitPlan, termo de sistema primeiro).

`TestObserverClaimDoesNotPayThePolicyPerMessage`, 8 000 mensagens, papel de aplicação, contexto em `enforce`, host carregado (load ~14):

| Medida | antes | depois |
|---|---:|---:|
| Chamadas de função de política por passada | 48 018 | 9 |
| Tempo de uma passada (1 amostra) | 2 180 ms | 373 ms |

O que sobra cresce com o histórico: a passada ainda relê todas as mensagens dos grupos observados. Gatilho para mexer nisso: a passada voltar a
custar mais de ~1 s.
