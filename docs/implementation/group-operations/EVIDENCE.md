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
- G1 ressalva resolvida: `routing/engine` `TestEndToEndFromIngest|TestConcurrentWorkers` reexecutados pelo orquestrador: ok (10,2s). O timeout de 600s foi carga do host.

## G3 — PASS com ressalvas (backend)
- Migration 000253: `conversation_read_cursors` (por agente, só avança), `group_reply_obligations` (open|resolved|dismissed, version, vínculo opcional a service_case/topic_thread), funções `group_ops_flag`, `group_reply_obligations_enabled`, `message_created_at_in_conversation`; RLS FORCE + pin RESTRICTIVE de delegado; down recusa com obrigações existentes.
- Flag nova `group_reply_obligations` (DefaultOff). Pacote `internal/grouptriage`. Rotas: POST read, GET inbox/counts, GET/POST reply-obligations, resolve/dismiss/reopen, PATCH.
- Regra da janela: mensagem válida no corte OU não lidas do chamador OU obrigação aberta OU (só com obrigações off) `w.since`. Ticket aberto sem ação nunca força.
- `capabilities` por conversa e `views_enabled` na lista (aditivo).
- Testes Postgres real PASS: 7 `TestF3_*` (inbox) + `TestF3GroupTriageOnTheHubDoors`; regressão inbox inteiro, views F2, lifecycle F1, contrato httpserver; validate-migrations e validate-specs OK.
- Ressalvas: custo de unread/counts sob RLS não medido; vínculo case/topic não checa pertencimento à conversa (F5); lista do Hub sem unread/capabilities por linha; API externa sem campos novos; down não exercitado; `message_created_at_in_conversation` é SECURITY DEFINER sem checagem do chamador (revisão Codex).

## G4 — PASS parcial (UNIT/MOCK VERIFIED; NOT WIRED contra backend real) — commit a2011dd6
- Abas, não lidas, leitura por agente, "Respostas pendentes", grupo sem ações de sessão por `capabilities`, grupo sem empresa sem ERP; vazamento A→B no ChatPane corrigido.
- vitest: groupOpsModel 8, GroupOpsUi 11, arquivos de inbox existentes verdes; build (tsc+vite) OK; eslint 0 erros; Playwright `group-ops.mock.spec.ts` 5/5. Suíte vitest completa NÃO rodada.
- Lacunas: Hub sem abas/capabilities (HubItemView ainda mostra Assumir/Finalizar); sem marcador de pendência por linha; primeira carga refaz a lista uma vez.

## G5 — PASS com ressalvas (backend)
- D3 mantida: assunto = `service_case`. Migration 000254: `service_case_message_links` (evidências N:N, guarda de pertencimento), `service_cases.classification`, `sla_policies.demand_seconds`, gatilho que valida caso/tópico da obrigação na mesma conversa (fecha ressalva F3), `group_ops_flag` atualizada. Flag `group_case_subjects` (DefaultOff).
- SLA por demanda calculado na leitura (origem → calendário do setor via `sectors.DueAfter`), sem política = `none`.
- Testes Postgres real PASS: 6 `TestF5_*` (cenário 3, evidências, isolamento A/B, permissões, flag, SLA com relógio, concorrência 409), `TestF5GroupSubjectsOnTheHubDoors` (3); regressão servicectx completo, F3, views, lifecycle; build/vet/validate-migrations/validate-specs/contrato httpserver.
- Ressalvas: delegado do Hub com política `business` recebe SLA `none/calendar_unavailable`; sem rota admin para `demand_seconds`; não-membro recebe 403 (flag antes da visibilidade) em vez de 404; down não exercitado; evento `reason=case` sem teste; `service_case_in_conversation` duplica em parte `case_in_conversation`; sem UI; sem worker de alerta.

## G5 (UI) — UNIT/MOCK VERIFIED — commit caa370fe
- Seção Assuntos, evidências, vínculo de obrigação. vitest 20 novos + regressão (GroupOpsUi 11, ChatPane 30, ContextPane 18, GroupDemands 6); Playwright group-ops 7/7; tsc/build/eslint OK. Pendência: criar assunto em grupo sem sessão.

## G6 — PASS com ressalvas (backend; ERP FALSO, nada validado contra o K3G real)
- Flag `group_erp_central` (DefaultOff). Migration 000255 (`erp_write_intents`: só hashes, expira em 10 min). Rotas: GET erp/capabilities, GET erp/tickets?scope=, POST subjects/{case}/erp-ticket/link, POST erp/preview, POST erp/followup. Escrita reutiliza `add_external_ticket_followup`; retry de arquivo e reconciliação pelas rotas existentes.
- Token de confirmação: aleatório 32 bytes, sha256 persistido + hash do payload; 409 `confirmation_mismatch|expired|already_used|invalid`; envio incerto pendente bloqueia novo envio (`write_outcome_uncertain`).
- Testes Postgres real + fake: `TestF6ERPCentralScenarios4And5` (12 subtestes: cenários 4 e 5, 1 única escrita no fake no timeout, retomada só do anexo, empresa não resolvida, empresa B 404, A/B, membership revogada, token), `TestF6ERPCentralOnTheHubDoors`, `TestF6OpenInTheERPFollowsTheTenantsConfiguration`, unitários; regressão F1–F5, tickets, connectors, contrato httpserver; build/vet/validate-migrations/validate-specs.
- Ressalvas: `crm_url` depende de `web_url` na credencial (não existe em nenhuma conexão; caminho da URL não verificado no CRM real); empresa exige vínculo único (mais restritivo); delegado do Hub precisa de `contact.read` para resolver a empresa; anexos pelo Hub não testados; cache em memória 20s; down não exercitado; edit_fields não suportado; testes em internal/hub/adapters (fora da allowlist, aceito: é onde mora o fake).

## G6 (UI) — UNIT/MOCK VERIFIED — commit bdb1b11f
- vitest GroupErp 14 + GroupErpChat 8; regressão inbox; Playwright group-ops 8/8; build/eslint OK. Lacunas: criar assunto em grupo sem sessão (falta rota), "Abrir no ERP" sem URL na lista, comentário pelo assunto não leva evidências.

## G7 — PASS com ressalvas (backend; MODELO SIMULADO, nenhum provedor real)
- Flag `group_copilot_subjects` (DefaultOff) + consentimentos de IA de grupo existentes. Migration 000256 (`group_copilot_suggestions`, fila `group_copilot_jobs` com 1 pendente por conversa). Debounce 45s / máx. 3 min (env `OMNIRA_GROUP_COPILOT_IDLE_SECONDS`, `..._MAX_WAIT_SECONDS`), relógio injetável, orçamento via aiusage. Runner só sobe com `OMNIRA_GROUP_MEMORY_ENABLED`.
- Rotas: GET copilot/suggestions, POST accept/reject. Aceitar é comando humano; estado mudou → `superseded`.
- Testes Postgres real: 10 `TestF7*` (rajada 20 → 1 job/1 chamada; debounce/prazo; A/B separados; resposta a A não baixa nada; assunto de 72h retomado; evidência inventada descartada; resposta atrasada superseded; injeção de instrução sem efeito; sem IA/orçamento/provedor → manual segue; custo 1x; A/B 404, membership revogada, Hub, sem group.read); regressão F1–F6, groupai inteiro; build/vet/gofmt/validate-migrations/validate-specs/contrato.
- Ressalvas: fila própria em vez de `intelligence_jobs` (justificado; revisar); `new_subject` exige sessão (409 `subject_needs_session`); watermark pode pular mensagem commitada com atraso; delegado do Hub pode ver superseded por hash divergente; down não exercitado; TTL/`Maintain` sem teste; sem UI.
