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

## G7 (UI) — UNIT/MOCK VERIFIED — commit aa482da6
- vitest GroupCopilotSuggestions 12; regressão GroupCopilot 37, GroupErp 14, GroupSubjects 15; Playwright group-ops 9/9; build/eslint OK. Incidente: o implementador sobrescreveu `GroupCopilot.test.tsx`, restaurou do git (conferido sem diff). Limitação: trecho da evidência só para mensagens já carregadas.

## G8 + lacunas F1–F7 — PASS com ressalvas (backend) — commit ccfcd62f
- Flag `group_communities_inbox` (DefaultOff) + `inbox_group_views` + `community.read`. `view=group&group_by=community&community_id=<uuid>|none`; `GET inbox/communities/summary` (totais de grupos distintos; `groups_in_more_than_one_community`). Hub não expõe comunidades (`community.read` não delegável; sem nova delegação).
- Migration 000257: `service_cases.conversation_id` (só grupo, imutável; guarda, policies de grupo e de Hub, `service_case_in_conversation`), `group_calendar_spec` (DEFINER), `message_created_at_in_conversation` passa a checar chamador, `group_ops_flag` com a 7ª chave.
- Lacunas fechadas: assunto sem sessão (`POST inbox/conversations/{c}/subjects`, idempotente, auditado; accept `new_subject`); `open_reply_obligations` por linha; Hub com `views_enabled`/`capabilities`/unread (cap 20); `crm_url` por linha e `include_subject_evidence` preso ao token; SLA business para delegado; `demand_seconds` na rota de sla-policies; coatendimento e FinalizeBySystem recusam grupo com a flag.
- Testes Postgres real: `TestF8_CommunitiesInTheGroupsView` (7 subtestes: tenant B 404, membership revogada, sem community.read, sem group.read, flags off), `TestF8_ASubjectOfAGroupWithoutASession`, oracle B5, `TestF8Hub*`, `TestF8ERPCentralCrmURLAndSubjectEvidence`; regressão F3–F7; build/vet (reexecutado pelo orquestrador: BUILD_VET_OK), validate-migrations (244 OK), validate-specs OK.
- Ressalvas: unread no Hub custa ~11 ms/linha sob RLS (cap 20); `group_calendar_spec` não checa visibilidade da conversa (só devolve calendário); guarda de grupo em `service_cases` chama função por linha (não medido); `AcceptInvite` de coatendimento falha na constraint `check_role_dates` da 000032 (PRÉ-EXISTENTE, não corrigido); `/inbox/counts` sem recorte por comunidade.

## Migrations 000252–000257 — up/down/up em Postgres descartável (orquestrador)
- Script: up até 000251 (dump A) → up tudo (B) → down 257→252 um a um (C) → up tudo (D). Resultado: C == A e D == B (PASS).
- Achado e corrigido (commit 80df8c65): o down da 000254 recriava a check de `sla_policies` com nome já ocupado (`sla_policies_check`); o original é `sla_policies_check1`.
- Limite: banco VAZIO. Downs com dados (recusas da 000257, linhas só com `demand_seconds`) não exercitados.

## G8 (UI) — UNIT/MOCK VERIFIED — commit a080a964
- vitest 202 em 14 arquivos (GroupCommunities 18, HubGroupOps 7), tsc, build, Playwright group-ops 12/12 (mock, Vite do worktree na porta 3100). Dois testes de `GroupErpChat` do caminho antigo de "Novo assunto" foram substituídos. Lacunas: capabilities não vêm no detalhe do item do Hub (só na linha); `HubContextPane` intocado; criação de assunto só com título.

## G9 — revisão independente Codex nº 1: FAIL (6 HIGH, 1 MEDIUM)
- `codex exec -s read-only` (codex-cli 0.163.0, modelo gpt-6.1-terra, 65.274 tokens), sobre e50f44bc..a080a964, sem alterar arquivos. Íntegra em CODEX-REVIEW-1.md. 1ª tentativa ficou 19 min parada esperando stdin (descartada, nada revisado); relançada com stdin fechado.
- Achados conferidos no código pelo orquestrador (todos procedem): não lida some após a janela sem cursor; grupo legado fechado fora das visões; ação operacional pendente não segura em Todos; confirmações concorrentes de prévias equivalentes no ERP; watermark do Copiloto pula mensagem atrasada; saída falha reposiciona; helpers DEFINER sem checar chamador. Ciclo de correção 1 aberto (T-C1).

## Regressão de integração no HEAD a080a964 (orquestrador)
- Execução única com vários pacotes num mesmo banco (`-p 1`): 4 testes falharam e 2 pacotes estouraram o timeout de 10 min (hub/adapters, routing/engine). Os 4 (`TestFinalizeRefusesBadInputAndChangesNothing`, `TestHTTPSuggestClosing...`, `TestPlatformOperator_GrantRevokeAndVisibility`, `TestRunPublishesFreshnessMetrics`) PASSAM isolados em banco limpo: contaminação entre pacotes do meu modo de execução, não regressão. Passaram inteiros: inbox, groupai, tickets, servicectx, sectors, httpserver, routing/adapters, hub/distribution.
- NÃO concluídos inteiros nesta rodada: hub/adapters e routing/engine (timeout do go test sob carga do host).

## G9 — ciclo de correção 1 — commit 94e509c2 (migration 000258)
- C1–C7 corrigidos; testes Postgres reais `TestReviewC1..C7` (inbox) e `TestReviewHub*`, `TestReviewC4EquivalentConfirmationsWriteOnce` (2 confirmações simultâneas → 1 escrita no ERP falso + 409), `TestReviewC5LateCommittedMessageIsNotSkipped`, `TestProjector_FailedSendDoesNotMoveLastActivity`. Reexecutados pelo orquestrador: TestReviewC1/2/3/6/7 PASS; build/vet OK; roundtrip 000252–000258 idêntico ao baseline.
- Mudança fora dos grupos: `hub/companies/service.go` só move `updated_at` do entitlement quando `enabled` muda.

## G9 — revisão Codex nº 2 (delta): FAIL — CODEX-REVIEW-2.md
- Resolvidos: 1, 2, 3, 4. Parciais: 5 (atraso > 10 min), 6 (`queued`), 7 (visibilidade da conversa). Novos: HIGH `analyzed_floor` reaberto após overflow; MEDIUM backfill; MEDIUM oráculos DEFINER; MEDIUM regra de saída falha valendo com flags desligadas.

## G9 — ciclo de correção 2 — commit 9d979a45
- `analyzed_floor` monotônico; filtro de saída falha atrás de `inbox_group_views` (tenant e projector). Testes: hubprojector e groupai inteiros PASS; inbox `TestReview|ListViews|TestF3|TestF8` PASS (C6 agora prova flag off = comportamento antigo). SEM teste próprio para overflow do teto de 500.

## G9 — revisão Codex nº 3 (final): FAIL para liberação — CODEX-REVIEW-3.md
- `analyzed_floor` RESOLVIDO; atendimento individual RESOLVIDO (com flag ligada a regra alcança individuais). Nenhuma regressão nova demonstrável. Condições de piloto: aceite/correção dos helpers DEFINER; confirmar que 000256 nunca foi implantada sozinha; aceitar limites do Copiloto e `queued`; flags off por padrão com procedimento de desativação.
- Tentativa final (commit 2dda8dfa): `erp_write_equivalent_guard` só responde a quem tem o intent daquele token (fecha o único helper que devolvia mais que booleano/timestamp). `TestReviewC4`, `TestF6*`, `TestF8ERP*` PASS.
- STATUS DO GATE G9: NÃO APROVADO pelo revisor independente. Limite de ciclos atingido (D10). Pendente de decisão do usuário: aceite de risco dos helpers DEFINER restantes.

## Regressão final — `internal/hub/adapters` inteiro (orquestrador)
- 1ª rodada (com outras duas baterias em paralelo): 2 FAIL por timeout de 60 s (`TestHubRLS_DirectAndDelegatedMatrix`, `TestHubRLS_ContractBookkeepingRequiresLiveAccess`); isolados passam em 2,0 s e 0,7 s.
- 2ª rodada, host sem outras cargas de teste, árvore com os ciclos 1 e 2: PASS, 854 s; os dois levaram 47,3 s e 58,9 s (limite 60 s).
- Mesmo pacote no BASELINE `e50f44bc` (worktree temporário, removido): 47,5 s PASS e 60,0 s FAIL. Conclusão: a lentidão desses dois testes quando rodam depois dos outros do pacote é PRÉ-EXISTENTE neste host e não aumentou com a branch. No CI do GitHub o baseline é verde.
- Não reexecutado inteiro após 2dda8dfa (mudança só na função `erp_write_equivalent_guard`; `TestReviewC4|TestF6|TestF8ERP` PASS). `routing/engine` inteiro não concluído neste host.

## 000259 — visibilidade dos helpers (2026-12-25)
- `TestGroupHelpersAnswerOnlyWhoSeesTheConversation`: membro sem `group.read`, outra empresa e delegado de Hub de outra fila recebem falso/nulo nos seis helpers.
- Pacotes inbox, groupai, grouptriage, tickets, servicectx, sectors e platform/db: ok. up/down/up 000252–000259: idêntico.
- hub/adapters inteiro: 1 falha por limite de 60 s (`ContractBookkeeping...`), que passa isolado em 0,6 s.

## Homologação em cópia descartável do banco (2026-12-25)
Cópia restaurada de um backup, em rede Docker interna, sem worker e sem saída externa; anonimizada antes das capturas de tela. Cópia apagada ao final.
- Migrations 000252–000259 sobre dados reais: ~17 s; nenhuma contagem existente mudou.
- `main` x branch com as chaves desligadas: 18 usuários, 4 empresas, 0 diferenças (só os campos novos). `main` sobre o esquema novo com dados criados pela branch: 0 diferenças.
- Fluxos pela API com as chaves ligadas: 34/35; o item restante é a lista vazia (200) para conversa inexistente ou de outra empresa, igual na `main`. Nenhum vazamento entre empresas.
- Rollback com dados: down de 000259 e 000258 ok; 000257 recusa quando há assunto preso direto à conversa, e esse assunto não pode ser apagado (FK de `context_events`). Depois do primeiro assunto direto, o esquema não volta além de 000257: usar chaves desligadas e correção para a frente. Sem dados novos: up/down/up ok, esquema igual ao anterior.
- Desempenho com 3.274 conversas sintéticas e chaves ligadas: lista padrão/Todos levava 4,1–4,2 s (anterior 1,4 s). Corrigido calculando as contagens só para as linhas da página: 1,6 s (anterior 1,4–1,6 s); aba Grupos ~0,4 s. Comparação com chaves desligadas repetida: 0 diferenças. Testes de integração de `internal/inbox` em Postgres real: ok. `hub/adapters` estourou o limite de 10 min neste host (limitação já registrada acima).
- Tela contra o backend real da cópia: abas, grupo sem Assumir/Finalizar, conversa individual com Assumir, pendências, vínculo com assunto, celular sem rolagem horizontal. Encontrado e corrigido: um rótulo oculto no painel do ERP fazia a área inteira rolar ao clicar numa ação da mensagem.
- NÃO exercitado: ERP e Copiloto na cópia; WhatsApp, ERP e provedor de IA reais.
