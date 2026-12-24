# STATE — Group Operations (Conversation Lifecycle & Group Operations)

- Baseline: `e50f44bc` (origin/main, CI verde no commit). Branch: `feat/conversation-lifecycle-group-operations`. Worktree: `~/omnira-worktrees/group-ops`.
- Pacote: V2 (00-START, 01-PRODUCT, 02-IMPLEMENTATION, 03-GATES, 04-AGENT-ORCHESTRATION).
- Fase atual: F0 concluída (aguardando commit) -> próxima F1.
- Migration livre: 000252. ADR livre: 0065.
- Autorização: sem push, deploy, merge, migration em banco real, WhatsApp/ERP reais. Flags novas desligadas por padrão.

## Fases
| Fase | Status | Commit |
|---|---|---|
| F0 | PASS (G0) | este commit |
| F1-F9 | pendentes | - |

## Decisões
Ver DECISIONS.md. Mapa: MAP.md. Evidências: EVIDENCE.md. Tarefas/agentes: TASKS.md.

## Bloqueios
Nenhum. Codex (codex-cli 0.163.0, logado) disponível para revisão independente; ainda não executado.

## Próximos passos
F1: política de lifecycle centralizada (capacidades por tipo de conversa) aplicada em tenant, Hub e API externa; flag por tenant default off.
