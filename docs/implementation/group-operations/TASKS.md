# TASKS / agentes
| ID | Fase | Agente | Modelo | Resultado | Tokens obs. |
|---|---|---|---|---|---|
| T-F0a | F0 domínio/inbox | Explore | haiku | PASS | 127,9k |
| T-F0b | F0 ERP/IA/comunidades | Explore | haiku | PASS | 123,0k |
| T-F0c | F0 Hub/UI/testes | Explore | haiku | PASS | 88,3k |
Tentativas F0: 1 por tarefa. Concorrência máx. 3.
| T-F1 | F1 lifecycle | general-purpose | sonnet | PASS c/ ressalvas | 256,9k (85 tool uses, ~58 min) |
| T-F2b | F2 backend | general-purpose | sonnet | PASS c/ ressalvas | 215,4k (85 tool uses, ~103 min) |
| T-F3 | F3 backend | general-purpose | sonnet | PASS c/ ressalvas | 355,5k (100 tool uses, ~59 min) |
| T-F4 | F2-UI+F4 web | general-purpose | sonnet | PASS parcial | 212,4k (48 tool uses, ~17 min) |
| T-F5 | F5 backend | general-purpose | sonnet | PASS c/ ressalvas | 326,7k (72 tool uses, ~48 min) |
| T-F5ui | F5 UI web | general-purpose | sonnet | PASS (mock) | 150,1k (32 tool uses, ~11 min) |
| T-F6 | F6 backend | general-purpose | sonnet | PASS c/ ressalvas | 434,3k (104 tool uses, ~65 min) |
| T-F6ui | F6 UI web | general-purpose | sonnet | PASS (mock) | 218,0k (63 tool uses, ~17 min) |
| T-F7 | F7 backend | general-purpose | sonnet | PASS c/ ressalvas | 467,7k (139 tool uses, ~42 min) |
| T-F7ui | F7 UI web | general-purpose | sonnet | PASS (mock) | 141,2k (32 tool uses, ~8 min) |
| T-F8 | F8 + lacunas backend | general-purpose | sonnet | PASS c/ ressalvas | 616,4k (239 tool uses, ~75 min) |
| T-F8ui | F8 UI web | general-purpose | sonnet | PASS (mock) | 227,4k (57 tool uses, ~17 min) |
| T-CX1 | F9 revisão independente | codex exec (read-only) | gpt-6.1-terra | FAIL: 6 HIGH, 1 MEDIUM | 65,3k; 1 tentativa perdida (stdin) |
| T-C1 | F9 correção ciclo 1 (C1–C7) | general-purpose | sonnet | PASS (Postgres) | 325,6k (114 tool uses, ~72 min) |
| T-CX2 | F9 revisão Codex do delta | codex exec (read-only) | gpt-6.1-terra | FAIL: 4 resolvidos, 3 parciais, 1 HIGH + 3 MEDIUM novos | 44,3k |
| T-C2 | F9 correção ciclo 2 | orquestrador | sessão principal | PASS (Postgres) | não medido à parte |
| T-CX3 | F9 revisão Codex final | codex exec (read-only) | gpt-6.1-terra | FAIL para liberação; sem BLOCKER de código; 4 condições de piloto | 37,2k |
| T-C3 | F9 tentativa final (guarda ERP) | orquestrador | sessão principal | PASS (Postgres) | não medido à parte |
Opus: nenhuma escalada feita (nenhum conflito arquitetural exigiu parecer; o item de helpers DEFINER foi levado ao usuário como aceite de risco).
Consumo observável total de subagentes: ~4,5M tokens (soma das linhas acima); Codex ~147k. Consumo do orquestrador não é exposto pela ferramenta.
