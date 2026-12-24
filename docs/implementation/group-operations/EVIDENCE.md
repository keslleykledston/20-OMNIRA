# EVIDENCE
## G0 — PASS
- Baseline/worktree: `git worktree` em e50f44bc; branch criada de origin/main; CI do commit: todos os jobs success (API checks, consultado 2026-12-24).
- Contratos/consumidores inventariados: MAP.md (3 explorações Haiku + conferência do orquestrador de projector.go:85-105 e write_http.go).
- Regressões pré-existentes: 9 falhas Playwright mock no main (copilot-visual 6, external-apps, http-destinations, hub.mock:233). Registradas, sem alteração nesta fase.
- Lacunas: ver MAP.md (ADAPTAR/NOVO). Testes não executados nesta fase (sem mudança de produto).

## G1 — PASS com ressalvas (implementador Sonnet; diff revisado pelo orquestrador)
- Flag `group_lifecycle_policy` (entitlements, DefaultOff), política `internal/conversationcontrol/policy.go`; guardas em conversationcontrol, attendance.Finalize, routing assign/participant, servicectx OpenOnClaim/EnsureForFinalize, Hub (delegated_writes/http), mapeamento 409 na API externa; OpenAPI v1 com `GroupSessionProblem`.
- Testes Postgres real: policy_test (3/3); `TestGroupLifecycle*` conversationcontrol (4 testes/12 subtestes: flag off igual ao antes, flag on individual igual, grupo recusa claim/transfer/release/takeover/assign/route-queue/finalize, legado intacto, tenant B isolado, membership revogada, 409 problem+json); Hub `TestGroupLifecyclePolicyOnTheHubDoors`; regressão verde em conversationcontrol, attendance, routing/adapters+application, servicectx, external TestWrite, subconjunto Hub.
- Orquestrador: `go build ./...` e `go vet` dos pacotes tocados sem erro; gofmt sem apontar arquivos alterados (apontados são pré-existentes).
- Ressalvas: `routing/engine` com timeout 600s em teste de fiação não tocado (não reexecutado isolado; investigar se pré-existente); sem guarda em SLA (OpSLA), distribuição automática, co-atendimento, FinalizeBySystem; sem teste direto do guard de servicectx; sem teste HTTP externo (API externa já devolve 404 a grupos); OpenAPI external/attendance não atualizados; UI ainda mostra Assumir/Finalizar (F4).

## G2 (backend) — PASS parcial (UI/tempo real pendentes em F2-UI)
- `view=all|private|group` no tenant e no Hub, flag `inbox_group_views` (DefaultOff), janela `OMNIRA_INBOX_GROUP_WINDOW_HOURS` (24h, cutoff inclusivo, relógio injetável), ponto de extensão `groupPendingExceptionSQL` para F3. Projector do Hub ignora nota privada. Migration 000252 (função SECURITY DEFINER de 1 booleano; orquestrador restringiu o delegado a `acting_tenant()` e tirou o DELETE do down).
- Testes Postgres real: `TestListViews_*` (4: cenários 1 e 2 do pacote, fronteira 24h/24h+1µs, paginação com empate, flag off, tenant B, acesso cruzado, membership revogada), `TestHubInbox_ViewsFollowTheCompanysSwitch`, `TestProjector_LastActivityIgnoresPrivateNotesAndRegressiveMessages` — PASS; reexecutados pelo orquestrador após ajustes (inbox/adapters ok, hub/adapters ok). `go build ./...`, vet, validate-migrations OK.
- EXPLAIN 50k conversas/500k mensagens: sem RLS 0,4–2,3s usando `idx_messages_tenant_conversation_created`; views não somam custo. Sob RLS (host carregado, SQL aproximado) 16–89s — custo PRÉ-EXISTENTE da lista, não da F2. RISCO de escala registrado: projeção `last_message_at` seria o remédio (não feito; decisão arquitetural).
- Limites: Hub usa `last_activity_at` projetado (atraso ≤1 min) e pendência = `unread_count>0`; `include=counts` do Hub ignora view; janela do Hub fixa em 24h (RegisterHubHandlers não recebe cfg).
- Ressalva F1 revista: o "timeout" de routing/engine não foi reproduzido de forma limpa (reexecução colidiu com edição em curso); reexecutar.
