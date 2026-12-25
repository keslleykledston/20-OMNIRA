# STATE — Group Operations (Conversation Lifecycle & Group Operations)

- Baseline: `e50f44bc` (origin/main, CI verde no commit). Branch: `feat/conversation-lifecycle-group-operations`. Worktree: `~/omnira-worktrees/group-ops`.
- Pacote: V2 (00-START, 01-PRODUCT, 02-IMPLEMENTATION, 03-GATES, 04-AGENT-ORCHESTRATION).
- Fase atual: F0–F9 executadas. Gate G9 (Codex) NÃO APROVADO após 3 rodadas; limite de ciclos atingido. Ver READINESS.md.
- Flags (todas off): group_lifecycle_policy, inbox_group_views, group_reply_obligations, group_case_subjects, group_erp_central, group_copilot_subjects, group_communities_inbox.
- Migrations 000252–000258. Migration livre: 000259. ADR livre: 0065.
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
| F7 (+UI aa482da6) | PASS c/ ressalvas (G7, modelo simulado) | 8fc9308f |
| F8 (+UI a080a964) | PASS c/ ressalvas (G8) | ccfcd62f |
| F9 | executada; G9 NÃO APROVADO pelo Codex | 80df8c65, 94e509c2, 9d979a45, 2dda8dfa |

## Decisões
Ver DECISIONS.md. Mapa: MAP.md. Evidências: EVIDENCE.md. Tarefas/agentes: TASKS.md.

## Bloqueios
G9: aceite de risco dos helpers SECURITY DEFINER (decisão do usuário). Push/PR: aguardam autorização.

## Próximos passos
Ver READINESS.md (plano de piloto, rollback, pendências do usuário).

2026-12-25: risco dos helpers corrigido (000259); PR aberto para leitura do dono, sem mesclar nem implantar.
