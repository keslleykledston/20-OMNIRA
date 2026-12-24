# STATE — Group Operations (Conversation Lifecycle & Group Operations)

- Baseline: `e50f44bc` (origin/main, CI verde no commit). Branch: `feat/conversation-lifecycle-group-operations`. Worktree: `~/omnira-worktrees/group-ops`.
- Pacote: V2 (00-START, 01-PRODUCT, 02-IMPLEMENTATION, 03-GATES, 04-AGENT-ORCHESTRATION).
- Fase atual: F7 backend concluída -> F8 (comunidades + lacunas Hub/assunto sem sessão) e UI do Copiloto em andamento. Migration livre: 000257. Flags (todas off): group_lifecycle_policy, inbox_group_views, group_reply_obligations, group_case_subjects, group_erp_central, group_copilot_subjects.
- Migration livre: 000252. ADR livre: 0065.
- Autorização: sem push, deploy, merge, migration em banco real, WhatsApp/ERP reais. Flags novas desligadas por padrão.

## Fases
| Fase | Status | Commit |
|---|---|---|
| F0 | PASS (G0) | 6a5d3cc8 |
| F1 | PASS c/ ressalvas (G1) | 92d23353 |
| F2 backend | PASS parcial (G2) | f3768404 |
| F3 | PASS c/ ressalvas (G3) | dd5048b2 |
| F2-UI+F4 | PASS parcial (G4) | a2011dd6 |
| F5 (+UI caa370fe) | PASS c/ ressalvas (G5) | 71b97ef6 |
| F6 (+UI bdb1b11f) | PASS c/ ressalvas (G6, ERP falso) | 18e0c587 |
| F7 | PASS c/ ressalvas (G7, modelo simulado) | ver git log |
| F1-F9 | pendentes | - |

## Decisões
Ver DECISIONS.md. Mapa: MAP.md. Evidências: EVIDENCE.md. Tarefas/agentes: TASKS.md.

## Bloqueios
Nenhum. Codex (codex-cli 0.163.0, logado) disponível para revisão independente; ainda não executado.

## Próximos passos
F2: inbox paginado no backend com abas/filtro de tipo, janela 24h, alinhar projector do Hub (nota privada). Pendências F1: UI esconder Assumir/Finalizar (F4), SLA/distribuição automática/co-atendimento/FinalizeBySystem sem guarda, OpenAPI externo, revisão Codex.
