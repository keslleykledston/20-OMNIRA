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
- Users: supervisor (`tenant_supervisor`, holds `group.read`), agent (`tenant_agent`, holds `group.read` since 000211), and a member whose
  custom role is `tenant_agent` minus `group.*` (every group guard evaluates both sides).
- Per-call cost of a policy helper: `SELECT count(*) FROM generate_series(1,10000) g WHERE fn(CASE WHEN g > 0 THEN $tenant END, ...)` as the
  application role in a tenant session; (median - median of the bare loop) / 10 000. The CASE keeps the call per row (no one-time filter).
- origin/main baseline: detached worktree of `origin/main` (a6782bf3, before 000208/000209) with the same test file; the file skips group
  seeding and group-only measurements when `conversations.wa_group_id` / `wa_groups.reading_state` do not exist.
- One run at a time. Host load (`uptime`, 1-min) at start/end of each run is listed with it. The host is shared and loaded: differences under
  ~20 % between runs are noise, not findings.

Runs (logs on the host, not in git): main `rls-bench-main.log` (load 5.2 / 5.1) and `rls-bench-main-2.log` (5.0 / 4.2, adds the jit=off row), branch before the fix `rls-bench-branch-before-clean.log`
(5.6 / 4.8), branch after 000213 `rls-bench-branch-after.log` (6.6 / 4.3), plus one diagnostic run with `auto_explain` (timing on) used only
for plan breakdown, never for the numbers below. A first branch run had `auto_explain.log_nested_statements=on`; its numbers are discarded
(instrumentation of every nested statement inflates them).

## Results

| Measurement (application role) | origin/main | branch before | branch after 000213 | owner (ref.) |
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

| Helper | before (supervisor / no group.read) | after 000213 |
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
2. **The service_sessions group guard (000209) paid it on every row**, private rows included:
   `conversation_id IS NULL OR group_conversation_readable(tenant_id) OR NOT conversation_is_group(...)` -> 10 000 x ~300 us = the 3.4 s.
   The same ordering (`group_conversation_readable(...) OR NOT ..._is_group(...)`) is used by the guards of service_case_sessions, service_cases,
   service_tasks, context_events, external_record_requests, service_external_links, service_command_receipts, service_session_episodes,
   message_media and message_media_analysis (000209/000210). Those tables are not seeded by this benchmark; their per-row cost is now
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

## Fix applied (migration 000213, same security meaning)

- `group_conversation_readable` rewritten as PL/pgSQL with the 000209 expression unchanged (same volatility, same `search_path`, still not
  SECURITY DEFINER). 295 -> 19 us per call; every group guard benefits, group rows included.
- `service_sessions.in_group_conversation`, kept by a BEFORE trigger from the conversation (the 000210 pattern for messages); the guard becomes
  `NOT in_group_conversation OR group_conversation_readable(tenant_id)`. Equivalent because a session's tenant/conversation never change
  (000150 update trigger), the conversation exists while the session does (FK), and a conversation never changes group-ness (000209 trigger).
  The trigger recomputes on any write naming the column, so it cannot be forged (test `TestGroupConversationSessionFlagCannotBeForged`).
- `service_session_is_group` reads the flag instead of joining conversations: 21.7 -> 11.4 us.
- No index added.

Result: count open service sessions 3 425 ms -> 53.6 ms (main 48.6 ms); group messages page 16.5 -> 2.85 ms; open conversations newest 50
9.9 -> 1.6 ms. The inbox list is unchanged by 000213 (it is JIT-bound, cause 3).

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
- `TestGroupConversationChannelSaysWhetherTheGroupCanBeAnswered` (inbox adapters) fails with AND without 000213: it expects `tenant_agent` to
  lack `group.read`, which 000211 granted (same stale assumption 99c4501f fixed in the hub test). Not changed here.
- Per-table cost of the group guards on cases, tasks, links, events, requests, receipts, episodes, media (not seeded).
- The origin/main plan for the inbox list (no auto_explain on the main runs).
- The mechanism behind cause 1 is inferred from measurements, not read in the PostgreSQL source.

## Final tree (integration branch, 000213 + inbox JIT off), 2026-12-08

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

Codex review of 000213: no CRITICAL/HIGH/MEDIUM; the LOW (forged-false INSERT on a group conversation) is covered by
`TestGroupConversationSessionFlagCannotBeForged`.
