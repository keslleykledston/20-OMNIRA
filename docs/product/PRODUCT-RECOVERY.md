# Recuperação do produto — decisões, domínio e plano

Fonte de verdade técnica da missão de simplificação (Codex até `ced6e051`, Claude Code a partir de 2026-12-07).
Branch `refactor/omnira-product-simplification`, baseline `950514ce`. Benchmark: [MARKET-BENCHMARK.md](MARKET-BENCHMARK.md).
Estado e próximos passos executáveis: [../AI_HANDOFF.md](../AI_HANDOFF.md). Nada aqui foi implantado.

## 1. Decisão estrutural: B — refatoração incremental do núcleo

| Alternativa | Esforço | Risco aos dados | Manutenção resultante | Evidência |
|---|---|---|---|---|
| A: recuperar sem mudar estrutura | Menor | Menor | Mantém três caminhos paralelos (privado, grupo, Hub) | grupos fora de `conversations`; duas inboxes; autorização Hub em Go **e** SQL |
| **B: refatorar o núcleo existente** | Intermediário | Controlável (migrations aditivas, flags) | Uma regra por capacidade | `conversations`, RLS, `delegated_permissions`, `servicectx` já servem de núcleo |
| C: reconstruir | Maior e incerto | Alto (195+ migrations, produção ativa) | Benefício não demonstrado | nenhum bloqueio tecnológico; Go/PostgreSQL/React adequados |

Go, PostgreSQL+RLS, React e monólito modular permanecem. NATS permanece enquanto fluxos dependem dele.

## 2. Modelo de domínio (alvo)

| Conceito | Representação | Regra |
|---|---|---|
| Organização (tenant) | `tenants` | Fronteira SaaS de dados e RLS. **Não** é CNPJ nem empresa atendida. |
| Hub / organização operadora | `service_hubs` + contrato + grant | Atua por concessão explícita, revogável; nunca é dona dos dados. |
| Operação | par `(tenant, acting)` — `member` ou `hub:<id>` | Onde o agente trabalha. Navegação, **não** hierarquia de tenants. Membro e delegado do mesmo tenant = duas operações. |
| Empresa cliente | `customer_accounts` do tenant (+ `account_external_links` ao ERP) | CNPJ é atributo; o mesmo CNPJ pode existir em tenants diferentes; não autoriza nada. |
| Contato | `contacts` + `contact_account_links` (N:N) | Uma pessoa pode representar várias empresas; vínculo nunca é automático. |
| Identidade de comunicação | `channel_participants` | Número/LID por canal; o remetente não é o titular do contexto. |
| Canal / conexão | `channel_connections` | Particularidades WAHA/Meta só no adaptador. |
| Conversa | `conversations` com `conversation_kind` | Thread com contato, colaborador interno **ou grupo**. Existe sem atendimento ativo. |
| Grupo | `wa_groups` (metadados, empresa: `account_id` + `wa_group_additional_accounts`, leitura) + conversa `kind='group'` | Canal de negócio completo: fila, responsável, atendimento, várias demandas. Autor por mensagem. |
| Mensagem | `messages` (grupos: `wa_group_messages` até a migração das mensagens) | Deduplicada por id do provedor. |
| Atendimento | `service_sessions` (1 ativo por conversa) + fechamento | Ciclo humano: fila, responsável, abertura, finalização; histórico preservado. |
| Ocorrência | `service_cases` | Demanda ou registro; várias simultâneas por conversa (grupos). Não exige chamado. |
| Tarefa / chamado | `service_tasks`, `tickets`, vínculo ERP | Atividade a executar; chamado externo é referência ao sistema de origem. |
| Setor / fila | `sectors` (possui filas) / `queues` | Setor agrupa filas e calendário; fila recebe e distribui. |

Não forçar toda mensagem a virar ticket. IA nunca é obrigatória para atender.

## 3. Arquitetura-alvo

```mermaid
flowchart LR
  WS[Workspace único: lista por operação, conversa, contexto] --> API
  CRM[CRM headless: API externa + webhooks] --> API
  WH[Webhooks verificados] --> AD[Adaptadores WAHA / Meta]
  AD --> API[API Go: /tenants/{t}/... + X-Omnira-Acting-As]
  API --> AUTH[Contexto efetivo: membro ou delegated_permissions]
  AUTH --> DB[(PostgreSQL + RLS)]
  API --> WORK[Worker / outbox]
  WORK --> ERP[Adaptadores ERP]
```

- **Uma API**: rotas `/tenants/{t}/...` com `X-Omnira-Acting-As`. A pilha `/hubs/{hub}/inbox/*` (lista, leitura, envio, claim, mídia, SSE) é duplicação a remover depois da paridade.
- **Uma autorização**: `delegated_permissions`/`lock_served_tenant` em SQL. `ResolveHubAccess`/`queueAllowed` em Go espelham a mesma regra e serão removidos quando `replying.Authorize` usar o caminho SQL.
- **Um Workspace**: operação explícita por aba (URL), chaves de cache prefixadas pela operação, sem autoridade em `localStorage`, sem reload.
- **Grupos dentro do núcleo**: conversa `kind='group'` com política RLS restritiva `group.read` e bloqueio estrutural do Hub até existir escopo de grupo delegado.

## 4. Matriz de decisão

| Módulo | Estado real / evidência | Decisão | Prioridade |
|---|---|---|---|
| Inbox privada, filas, atribuição, finalizar | Em produção na K3G; testes unitários e RLS | KEEP | H1 |
| Grupos fora do núcleo (`wa_groups`/`wa_group_messages`) | Sem fila, responsável, atendimento ou chamado (`inbox/http.go:271`, `attendance/service.go:185`) | MERGE (conversa `kind='group'`, em etapas) | H1 |
| Ingestão de grupos | 1ª mensagem de grupo novo sempre perdida; classificar reativa grupo excluído (`intake.go:100`, `groups/http.go:769`) | FIX (`pending/enabled/excluded`) | H1 |
| Ingestão privada WAHA | `@lid` sem `SenderAlt` e tipos não suportados → 400 até o WAHA desistir (`waha/webhook.go:209,213`) | FIX | H1 |
| Hub inbox (`/hubs/{hub}/inbox/*`, `HubInboxPage`) | Duplica listar/ler/enviar/SSE da inbox do tenant | MERGE no Workspace único | H1 |
| Troca de contexto com reload | `ConversationsEntry.tsx`, `lib/tenants.ts` `location.assign`; 133 `getTenantId()` | SIMPLIFY (operação por aba) | H1 |
| Autorização Hub Go + SQL | `authorization.go:141` "espelha" o SQL | MERGE (SQL único) | H1/H2 |
| `servicectx` (ocorrências/tarefas) | Testes Postgres de concorrência e isolamento | KEEP, núcleo de demandas | H1 |
| Meta Cloud API | Implementado e congelado; grupo Meta seria ingerido como 1:1 | FIX (ignorar grupo Meta até suporte) | H2 |
| Templates/interativos WAHA | Ausentes | DEFER | H2 |
| Conectores ERP (IXC etc.) | IXC sem validação real | FIX só o requerido pelo piloto | H1/H2 |
| IA de grupos (observador, copiloto) | Em produção, opcional | KEEP; ler só grupos `enabled` | H2 |
| Flow Builder | Implantado, flag | KEEP | H2 |
| API externa / headless | ADR-0048..0053 | KEEP; filtrar `kind='group'` até o escopo existir | H2 |
| Credenciais versionadas no Compose lab | Chave WAHA externalizada (`768cbc43`); chave de criptografia exposta | FIX com plano de recriptografia (sem rotação em produção sem ordem) | H1 |
| Canais novos, telefonia, campanhas, white-label, billing | — | DEFER | H3 |

## 5. Plano em fatias (cada uma aditiva, com flag e teste em Postgres real)

| # | Fatia | Estado |
|---|---|---|
| W1 | `GET /me/operations` (`OMNIRA_WORKSPACE_OPS_ENABLED`) | Feito (`0d21fe20`), teste em Postgres real com modo `enforce` |
| G0 | Leitura de grupo `pending/enabled/excluded`, captura opcional (`group_pending_capture`) | Feito e integrado (000208); 8 pacotes em Postgres real |
| G1 | Grupo como conversa (`conversations.wa_group_id`, RLS `group.read`, bloqueio do Hub), abrir atendimento sem enviar nada; botão na tela do grupo | Feito e integrado (000209, ADR-0061); Postgres real + Vitest |
| W2 | Operação por aba (sessionStorage) e troca sem reload, atrás de `OMNIRA_WORKSPACE_OPS_ENABLED` | Feito (`4e84a9d9`, `6b32be88`); Vitest + Playwright 3/3; revisão independente sem CRITICAL/HIGH |
| G2 | Mensagens de grupo também em `messages` (autor por mensagem), backfill, finalizar sem contato, SSE com `group.read` | Em execução (branch `simp/group-messages`, migration 000210 se necessária) |
| G2b | Envio ao grupo pela entrega comum; tela da conversa de grupo (autor, composer) | Depois de G2 |
| W3/W4 | `/me/inbox` agregada (fan-out por operação, nunca transação cross-tenant) e SSE por usuário | Depois de W2 |
| W5/W6 | `/inbox` aponta para o Workspace; remover pilha Hub inbox e autorização Go duplicada | Após paridade |

## 6. Evidências (Codex, confirmadas ou atualizadas)

- 39 diretórios em `internal`, 195+ migrations, 35 páginas TSX. Contagem não mede qualidade.
- ADR-0015 separou grupos por "não ter fila/ticket"; premissa revogada pelo produto.
- Vitest completo nesta branch: **1347/1347** (a falha de data/hora foi corrigida em `a5097cd2`).
- RLS do Hub com 10 testes em Postgres descartável; `servicectx` com 7 testes de concorrência/idempotência/isolamento.

| Aspecto | Antes | Depois nesta branch |
|---|---|---|
| WAHA no Compose lab | chave fixa versionada | variáveis obrigatórias |
| Grupo habilitado sob limite de disco | confirmação sem guardar | 503 para reentrega |
| Callback com troca de tenant | relia o tenant global | preserva contexto explícito |
| Operações do agente | só via troca com reload | listadas por `/me/operations` (frontend ainda não usa) |
| Cliques e tempo operacional | não medidos | não alegar melhora quantitativa |

## 7. Benchmark — conclusão para o produto

Nenhum dos nove concorrentes documenta atendimento de clientes **dentro de grupos de WhatsApp**, nem várias operações/ISPs num só workspace, nem contato ligado a várias empresas. Os "só oficial" (ChatMix, SZ.chat, Mundiale) não conseguem atender grupos B2B comuns (a Groups API da Meta é por convite, até 8 participantes). O diferencial do OMNIRA é real e depende do núcleo de grupos (G0–G2) e do Workspace único (W1–W5). Table stakes H1/H2 e "onde vencer" estão no benchmark.
