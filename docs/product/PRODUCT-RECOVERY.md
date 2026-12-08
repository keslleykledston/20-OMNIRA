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
| K3G CRM (`k3gcrm` /api/crm/*, `k3g_ticketing` /api/support/*) | Contratos verificados contra o real (2026-09-20; 1 POST autorizado PRODUCT.6-H1); primeira integração operacional | FIX/EXTEND (identificação, contexto, chamados, eventos; grupo→empresa→id externo) | **P0** |
| OS externa do `servicectx` | Gateways nunca ligados (503) | MERGE no mecanismo de chamados (uma ação "registrar no CRM/ERP") | P0 |
| Outros ERPs/CRMs (IXC, SGP, MikWeb, HubSoft, MK-Auth, MK Solutions, Voalle, ISPFY, RouterBox) | IXC escrito pela doc pública, nunca validado, listado indisponível | DEFER; usar o contrato validado com o K3G CRM | P2 |
| IA de grupos (observador, copiloto) | Em produção, opcional | KEEP; ler só grupos `enabled` | H2 |
| Flow Builder | Implantado, flag | KEEP | H2 |
| API externa / headless | ADR-0048..0053 | KEEP; filtrar `kind='group'` até o escopo existir | H2 |
| Credenciais versionadas no Compose lab | Chave WAHA externalizada (`768cbc43`); chave de criptografia exposta | FIX com plano de recriptografia (sem rotação em produção sem ordem) | H1 |
| Canais novos, telefonia, campanhas, white-label, billing | — | DEFER | H3 |

### Prioridades (dono, 2026-12-08 — prevalece sobre a coluna H1/H2/H3 acima onde conflitar)

- **P0 — piloto K3G:** WhatsApp Oficial, WAHA, atendimento privado e em grupos, Workspace único, empresas e contatos, operações próprias e
  terceirizadas, **integração K3G CRM**, chamados, demandas, segurança, autenticação, onboarding, instalação/atualização, jornadas completas.
- **P1 — eficiência:** automações, Flow Builder (nó HTTP), inteligência contextual, indicadores, APIs/webhooks, assistência ao agente, UX.
- **P2 — expansão de integrações:** IXC, SGP, HubSoft, MikWeb e demais. Nunca dependência de P0. O núcleo não depende do K3G CRM: a
  organização pode operar sem CRM, com o K3G CRM, com outro CRM/ERP ou como backend headless; credencial e CRM por organização/operação.

## 5. Plano em fatias (cada uma aditiva, com flag e teste em Postgres real)

| # | Fatia | Estado |
|---|---|---|
| W1 | `GET /me/operations` (`OMNIRA_WORKSPACE_OPS_ENABLED`) | Feito (`0d21fe20`), teste em Postgres real com modo `enforce` |
| G0 | Leitura de grupo `pending/enabled/excluded`, captura opcional (`group_pending_capture`) | Feito e integrado (000208); 8 pacotes em Postgres real |
| G1 | Grupo como conversa (`conversations.wa_group_id`, RLS `group.read`, bloqueio do Hub), abrir atendimento sem enviar nada; botão na tela do grupo | Feito e integrado (000209, ADR-0061); Postgres real + Vitest |
| W2 | Operação por aba (sessionStorage) e troca sem reload, atrás de `OMNIRA_WORKSPACE_OPS_ENABLED` | Feito (`4e84a9d9`, `6b32be88`); Vitest + Playwright 3/3; revisão independente sem CRITICAL/HIGH |
| G2 | Mensagens de grupo também em `messages` (autor por mensagem), backfill, finalizar sem contato, SSE com `group.read` | Feito e integrado (000210); Postgres real |
| AG | `tenant_agent` com `group.read`, mesmo escopo de fila/setor (decisão do dono 2026-12-08) | Feito e integrado (000211) |
| G2b | Envio ao grupo pela entrega comum; tela da conversa de grupo (autor, composer) | Feito e integrado (000212); WAHA falso; falta WAHA real |
| D9 | Várias demandas por grupo (protocolo, tarefas, casos, manuais) | Feito e integrado (sem migration) |
| P7 | Custo RLS medido; guardas de 000209 e JIT da lista corrigidos | Feito (000213, `docs/perf/RLS-BENCHMARK.md`) |
| G3 | Uma cópia de mídia/análise para mensagem de grupo em atendimento | Parcial e integrado; G3b (FKs de `wa_group_messages`) a fazer |
| W3/W4 | Painel de operações na tela Conversas (agrupado por operação, contagem do que espera, lista expansível, troca sem reload); fan-out no cliente sobre as rotas existentes; SSE existente por operação (até 3) + poll de rede | Feito em `simp/workspace-w3` (escopo §5.1): Postgres real `TestWorkspaceFanOutReadsEachOperationOnlyInItsOwnContext`, Vitest (corridas troca×carregamento e evento SSE antigo), Playwright mock 3/3; sem endpoint novo |
| W5/W6 | `/inbox` aponta para o Workspace; remover pilha Hub inbox e autorização Go duplicada | Parcial em `simp/w5w6`: contador por operação em `/me/operations` (Postgres A/B), aba "Todas"/caixa agregada retiradas, painel recolhível; a visão de texto do Hub e suas rotas Go **ficam** para instâncias sem `full_context` (grant do painel de Acessos sem chaves): decisão do dono pendente (`docs/product/W5-W6-PARITY.md`) |
| ON1 | Checklist "Pronto para atender?" no Dashboard (só `tenant.manage`; `GET /dashboard/readiness`, sem tabela) e aba Configurações > Auditoria (`GET /audit` passou a devolver só fatos permitidos, com filtros período/ação/pessoa e cursor) | Feito em `simp/onboarding-ui` (sem migration): Postgres real A/B (audit 3, readiness 3), Vitest 21, Playwright mock 3/3 |

### 5.1 Escopo de W3/W4 (item 8 do dono: "Workspace unificado, agrupamento tipo comunidade por operação; não crie um terceiro Workspace")

- **Não há página nova.** Na tela Conversas (`ConversationsEntry`), com `OMNIRA_WORKSPACE_OPS_ENABLED` ligada e 2+ operações em `/me/operations`, a faixa de abas de instância vira um **painel de operações** à esquerda: uma seção por operação (nome, "via Hub X" quando delegada, quantas conversas esperam resposta, erro próprio), expansível com as conversas que esperam. O corpo continua sendo o `InboxWorkspace` (ou o `HubInboxPage` onde é hoje). Flag desligada ou uma operação só: exatamente a tela de hoje (abas).
- **W3 = fan-out no cliente, sem endpoint novo.** Cada operação é lida pela rota que já existe, `GET /tenants/{t}/inbox/conversations?waiting=true&limit=50`, com `X-Omnira-Acting-As` **explícito da própria operação** (`member` ou `hub:<id>`, nunca o da aba). Uma requisição = uma sessão de tenant no servidor (middleware + RLS); não existe consulta nem transação que atravesse tenants. Falha de uma operação mostra erro só nela. Chave de cache `['workspace-ops-inbox', <op.key>]` (a chave da operação já contém o acting). O número é o tamanho da lista filtrada pelo servidor (máx. "50+"), não uma soma no navegador. Por que não `/me/inbox`: faria o mesmo fan-out no servidor com mais superfície (transações por tenant dentro de uma requisição, erro parcial no contrato) e sem ganho de isolamento.
- **W4 = streams existentes.** Até 3 operações (fora a da aba, que já tem o stream do `InboxWorkspace`) abrem `GET /tenants/{t}/inbox/events` com o acting da operação; as demais e qualquer stream recusado ficam no poll de 30 s. Um evento só invalida a operação de onde veio. A da aba se atualiza quando a lista do `InboxWorkspace` é atualizada. Nenhum stream por usuário novo: o isolamento continua sendo o do stream por tenant (testado), e revogação encerra o stream no servidor (recheck) e tira a operação da lista em até 30 s.
- **Troca:** clicar numa conversa da operação X usa o mecanismo de W2 (`switchTenant`/`enterDelegatedInstance` + `goToContext`, sem reload) e abre `/inbox?instancia=X&conversation_id=…` (deep link que já existe); operação delegada leva `hub=<id>` na URL para que membro e delegado do mesmo tenant sejam duas operações também na tela. Testado: troca durante o carregamento e evento SSE da operação antiga depois da troca.
- **Grupos:** aparecem como qualquer conversa da operação (o servidor decide). Operações via Hub nunca mostram grupo (G4 não feito): o servidor já recusa, e o painel descarta `kind='group'` de operação delegada como segunda barreira.
- **Fora:** W5/W6 (aposentar `/hubs/{hub}/inbox` e `HubInboxPage`), contagem "não lidas" (o modelo não tem), busca agregada.
- **Conexões (medido no Playwright mock, 2 operações):** streams abertos = 1 do `InboxWorkspace` (operação da aba) + 1 do painel (a outra operação); com N operações, 1 + min(N−1, 3), mais o stream da conversa aberta. O servidor limita 10 streams por pessoa somando abas do navegador (`MaxPerUser`): duas abas com 4+ operações chegam a ~10; recusa vira poll de 30 s (o painel não depende do stream). Em HTTP/1.1 o navegador abre até 6 conexões por host; produção usa HTTP/2 (`listen 443 ssl http2`). Cada troca de operação limpa o cache (W2) e refaz N leituras `waiting=true&limit=50`; latência por leitura = a da lista do inbox (ver `docs/perf/RLS-BENCHMARK.md`), não medida para o fan-out.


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

## 8. Jornadas (seção 21 da missão) — cobertura automatizada

Inventário dos testes que existem (2026-12-08). "Rodado nesta missão" = executado nesta branch em Postgres real ou Vitest/Playwright. Nenhuma jornada foi validada com WhatsApp, CRM ou ERP reais.

| # | Jornada | Teste principal | Nível | Rodado nesta missão | Lacuna |
|---|---|---|---|---|---|
| 1 | Cliente inicia conversa privada | `internal/e2e/vertical_test.go` TestVerticalWhatsAppInboxFlow; `inbox/adapters/meta_e2e_test.go` | HTTP + Postgres | inbox (sim) | WhatsApp real só via `scripts/w3-smoke.sh` |
| 2 | Agente recebe e responde | vertical_test passos 3–6; `web/e2e/inbox.spec.ts` | HTTP + Postgres; Playwright real | — | — |
| 3 | Cliente escreve em grupo | `groups/adapters/groups_test.go` TestIntakeStoresOnlyEnabledGroups… | Postgres | sim | sem ponta a ponta webhook→inbox (G2) |
| 4 | Identifica grupo, remetente, empresa | groups_test (alias, vínculo de empresa) | Postgres | sim | sem tela integrada |
| 5 | Grupo pendente autorizado | `groups/adapters/reading_state_test.go`; intelligence pending jobs | Postgres | sim | — |
| 6 | Contato de duas empresas | `contacts/adapters/classification_test.go` | Postgres | não | sem escolha de empresa no atendimento |
| 7 | Operações no mesmo Workspace | `hub/adapters/operations_integration_test.go`, `workspace_fanout_integration_test.go`; `web/e2e/workspace-switch.mock.spec.ts`, `workspace-ops.mock.spec.ts` | Postgres; Playwright mock | sim | sem Playwright real |
| 8 | Acessa mídias | `media/adapters/repository_test.go`; group_media_test | Postgres | groups (sim) | sem HTTP/E2E de download |
| 9 | Consulta CRM | `tool/connectors/k3gcrm_test.go` | unit (HTTP falso) | não | sem CRM real |
| 10 | Abre chamado | `inbox/adapters/crm_handlers_evidence_test.go`; tickets store | HTTP com fakes; Postgres | inbox (sim) | Playwright não cria chamado |
| 11 | Ocorrência sem OS | `servicectx/adapters/cases_tasks_integration_test.go` | Postgres | sim | sem HTTP/UI |
| 12 | Encerra sem perder histórico | `attendance/adapters/*integration_test.go`; `attendance.mock.spec.ts` | Postgres; HTTP; mock | não | — |
| 13 | Nova demanda no grupo após encerrar | attendance TestTheNextMessageAfterFinalizing… (privado) | Postgres | não | versão de grupo depende de G2 |
| 14 | Demandas simultâneas no grupo | servicectx sessions (várias por conversa); intelligence routing | Postgres; unit | sim | sem ponta a ponta em grupo |
| 15 | IA desligada e atendimento funciona | `ai/adapters/http_security_test.go`; tenancy ai_integration | HTTP; Postgres | não | sem atendimento completo com IA off |
| 16 | Integração externa indisponível | connectors (erro de transporte); vertical passo 8 | unit; HTTP | não | sem WAHA timeout nem ERP |
| 17 | Webhook duplicado | vertical passos 2/7; meta_e2e; `worker/flows` redelivery | HTTP + Postgres | parcial | duplicidade em grupo: idempotência por provider id (groups_test) |
| 18 | Dois agentes no mesmo atendimento | vertical passo 4; `routing/engine` concorrência; hub distribution | Postgres | routing (sim) | — |
| 19 | Acesso não autorizado | vertical passo 9; attendance isolation; attendance_http_test (revogado) | HTTP + Postgres | sim | — |
| 20 | Concessão delegada revogada | `hub/adapters/reply_integration_test.go`; operations_integration_test (revogação) | Postgres | operations (sim); hub completo: ver handoff | sem UI |
| 21 | Integridade após migration | `scripts/test-migration-roundtrip.sh` (000208, 000209); `scripts/release/test-upgrade-n1.sh` | script | 208/209 roundtrip (sim) | roundtrip compara schema, não dados |
| 22 | Instalação/atualização isolada | `scripts/cleanroom-compose.sh`; `scripts/release/test-update-agent-compose.sh` | script | não | não executado nesta missão |
