# READINESS — Conversation Lifecycle & Group Operations (pacote V2)

Data: 2026-12-25. Baseline `e50f44bc` (origin/main). HEAD local `2dda8dfa` + commit de documentação. Branch `feat/conversation-lifecycle-group-operations`, worktree `~/omnira-worktrees/group-ops`.
**Nada foi enviado ao remoto, nenhum PR, nenhum deploy, nenhuma migration em banco real, nenhuma chamada a WhatsApp/ERP/IA reais.**

## Veredito
- Código: IMPLEMENTED nas fases F0–F8; F9 executada.
- Gate G9 (revisão independente): **NÃO APROVADO**. Três rodadas do Codex; a última não aponta bloqueador de código, mas mantém FAIL para liberação e lista condições de piloto. Limite de ciclos do pacote atingido (2 correções + tentativa final).
- Não usar "pronto", "produção" nem "E2E passou": nada foi validado contra backend real pela tela, ERP real, provedor de IA real ou WhatsApp real.

## Fases
| Fase | Entrega | Estado | Commits |
|---|---|---|---|
| F0 | baseline, mapa de reuso | PASS | 6a5d3cc8 |
| F1 | política de lifecycle de grupo | POSTGRES/HTTP VERIFIED, ressalvas | 92d23353 |
| F2 | abas Todos/Individuais/Grupos, janela 24h | POSTGRES/HTTP VERIFIED; escala não resolvida | f3768404, a2011dd6 |
| F3 | leitura por agente, obrigação de resposta, capabilities | POSTGRES/HTTP VERIFIED | dd5048b2 |
| F4 | conversa de grupo na tela por capabilities | UNIT/MOCK VERIFIED, NOT WIRED | a2011dd6 |
| F5 | assuntos, evidências, SLA por demanda | POSTGRES/HTTP VERIFIED; UI MOCK | 71b97ef6, caa370fe |
| F6 | central de ERP com prévia e confirmação | POSTGRES/HTTP VERIFIED com ERP FALSO; UI MOCK | 18e0c587, bdb1b11f |
| F7 | Copiloto de assuntos | POSTGRES VERIFIED com MODELO SIMULADO; UI MOCK | 8fc9308f, aa482da6 |
| F8 | comunidades na visão de grupos + lacunas | POSTGRES/HTTP VERIFIED; UI MOCK | ccfcd62f, a080a964 |
| F9 | migrations up/down, regressão, Codex, correções | executada; G9 não aprovado | 80df8c65, 94e509c2, 9d979a45, 2dda8dfa |

## Tamanho
147 arquivos, +22.936/−151 (web: 32 arquivos, +5.052/−65). Migrations 000252–000258 (7, todas aditivas, com down).

## Flags (todas desligadas por padrão, por empresa)
`group_lifecycle_policy`, `inbox_group_views`, `group_reply_obligations`, `group_case_subjects`, `group_erp_central`, `group_copilot_subjects`, `group_communities_inbox`.
Env: `OMNIRA_INBOX_GROUP_WINDOW_HOURS` (24), `OMNIRA_GROUP_COPILOT_IDLE_SECONDS` (45), `OMNIRA_GROUP_COPILOT_MAX_WAIT_SECONDS` (180); o runner do Copiloto só sobe com `OMNIRA_GROUP_MEMORY_ENABLED`.

## O que foi verificado, e como
| Nível | O quê |
|---|---|
| Testado localmente, Postgres real | F1–F8 e correções: Tenant A/B, membership revogada, Hub delegado, flags off; cenários 1–7 do pacote por fase. |
| Testado localmente, simulador | ERP (fake HTTP), modelo de IA (simulado). |
| Testado localmente, mock de API | Toda a tela: vitest por arquivo e Playwright `group-ops.mock.spec.ts` 12/12. |
| Migrations | up/down/up de 000252–000258 em Postgres descartável VAZIO: esquema idêntico ao baseline. |
| Build | `go build`, `go vet`, `tsc`, `npm run build`, validate-migrations, validate-specs. |
| Regressão | Pacotes inteiros: inbox, groupai, tickets, servicectx, sectors, httpserver, hubprojector, hub/adapters (854 s). Dois testes de RLS do Hub ficam a 47–59 s de um limite de 60 s neste host; no baseline dão 47 s e 60 s (falha): pré-existente, não piorou. |
| NÃO validado | Tela contra backend real; ERP K3G real; provedor de IA real; WhatsApp real; suíte Go completa; suíte vitest completa; `routing/engine` inteiro; downs com dados; carga. |

## Revisão independente (Codex, somente leitura)
1. FAIL — 6 HIGH, 1 MEDIUM (CODEX-REVIEW-1.md). Todos conferidos e corrigidos (94e509c2).
2. FAIL — 4 resolvidos, 3 parciais, 1 HIGH + 3 MEDIUM novos (CODEX-REVIEW-2.md). HIGH e 1 MEDIUM corrigidos (9d979a45).
3. FAIL para liberação — os dois corrigidos confirmados, nenhuma regressão nova; condições de piloto (CODEX-REVIEW-3.md). Guarda do ERP endurecida (2dda8dfa).

## Riscos e limitações abertos
1. **Helpers SECURITY DEFINER** (`message_created_at_in_conversation`, `topic_in_conversation`, `service_case_message_in_scope`, `group_open_subject_pending`, `group_calendar_spec`): checam que o chamador é da empresa (ou delegado/Hub com alcance), não que enxerga aquela conversa. Quem é da empresa e conhece os UUIDs obtém um booleano, um timestamp ou o calendário da fila. Mesmo padrão de `conversation_is_group` (000212). **Precisa de aceite explícito ou de correção antes do piloto.**
2. **Escala da lista sob RLS**: 50k conversas abertas levaram 16–89 s em teste aproximado (custo pré-existente da RLS de mensagens). Remédio: projeção `last_message_at`. Não lidas no Hub custam ~11 ms/linha (teto 20).
3. **Copiloto**: mensagem gravada com mais de 10 min de atraso, ou abaixo do piso após 500 analisadas na janela, pode nunca ser analisada. Não é mecanismo completo de captura. Overflow do teto sem teste automatizado.
4. **`queued` reposiciona** a conversa (D9); com `inbox_group_views` ligada, saída falha deixa de reposicionar também em conversa individual.
5. **Referência de não lidas (D8)**: para empresa que já tinha a linha de entitlement, o instante é o `updated_at` atual; religar a flag reinicia.
6. **Hub**: comunidades não expostas (não delegável); grupo legado fechado fora da janela do projector não reaparece; capabilities não vêm no detalhe do item.
7. **ERP**: `crm_url` depende de `web_url` na credencial, que nenhuma conexão tem; anexos pelo Hub não testados.
8. **Pré-existente, não corrigido**: `AcceptInvite` de coatendimento falha na constraint `check_role_dates` (000032).
9. Fila própria `group_copilot_jobs` em vez de `intelligence_jobs` (justificada, não reavaliada por Opus).

## Plano de piloto (proposto; nada executado)
1. Você lê o PR (quando autorizar criá-lo). CI completo no PR cobre o que o host não deixou rodar (suítes inteiras).
2. Decidir o item 1 dos riscos.
3. Homologação: aplicar 000252–000258 em cópia do banco, repetir down com dados, medir a lista com volume real.
4. Deploy com TODAS as flags desligadas: comportamento atual preservado (provado por teste em cada fase).
5. Ligar em UMA empresa interna, nesta ordem, um passo por vez com observação: `inbox_group_views` → `group_reply_obligations` → `group_lifecycle_policy` → `group_case_subjects` → `group_communities_inbox` → `group_erp_central` (só com credencial e ticket de teste no ERP) → `group_copilot_subjects` (só com consentimento de IA e orçamento).
6. Validar na tela os 7 cenários do 03-GATES com WhatsApp e ERP reais de teste.

## Rollback
- **Primeiro recurso: desligar a flag da empresa.** Imediato, sem deploy, sem perda de dado; as tabelas novas ficam ignoradas.
- Código: a versão anterior ignora colunas e tabelas novas (migrations aditivas).
- Banco: `down` de 000258 → 000252 nessa ordem. O da 000257 RECUSA se houver assunto preso diretamente a conversa (correção para a frente). Downs não exercitados com dados.
- Contador para observar: `omnira_group_session_operation_refused_total`.

## Pendências que dependem de você
- Autorizar (ou não) push e PR.
- Aceitar ou mandar corrigir o risco 1.
- Rever D9 (`queued`).
- Decidir a projeção `last_message_at`.
