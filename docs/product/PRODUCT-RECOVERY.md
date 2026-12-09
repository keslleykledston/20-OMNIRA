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

Estado auditado e evidências por funcionalidade: [FEATURE-MATRIX.md](FEATURE-MATRIX.md). Para o piloto K3G, P0 bloqueado é homologação real de WhatsApp/WAHA e K3G CRM, seleção da empresa no atendimento multiempresa e decisão sobre concessões legadas do Hub. Esses itens não alteram a decisão de que o núcleo pode operar sem CRM; definem o caminho de validação do piloto K3G.

| Prioridade | Trabalho remanescente | Estado atual |
|---|---|---|
| P0 | Homologar conversa privada e grupos com WAHA/Meta real | NÃO EXECUTADO (homologação real depende do dono). J22 resolvida: a imagem WAHA fixada era recusada pelo WhatsApp (`Client outdated (405)`); com `gows-2026.11.1` passa 41/41 |
| P0 | Homologar consulta e abertura de chamado no K3G CRM | Simulador local usado; credencial/dados de teste aguardam o dono |
| P0 | Selecionar empresa relacionada ao contato dentro do atendimento | J06 (vínculos) + J23 (escolha na tela, navegador real) |
| P0 | Fechar transição do inbox Hub legado | Equivalência local testada; contagem de grants em produção somente leitura e decisões de teto aguardam o dono |
| P0 | Gate final Go/Postgres/migrations | Bloqueado nesta retomada por acesso ao Docker socket; ver handoff |
| P1 | Ligar e limitar nó HTTP, completar decisão de allowlist privada | Implementado atrás de flag; limites/allowlist aguardam o dono |
| P1 | Definir teto global/preços de IA e validar uso | Código/testes existem; valores aguardam o dono; IA real não executada |
| P1 | Aplicar 2FA administrativa e restringir console Keycloak | Código/testado em isolamento; produção exige autorização do dono |
| P2 | Homologar IXC, SGP, HubSoft, MikWeb, MK-Auth, MK Solutions, Voalle, ISPFY e RouterBox | Fora do piloto K3G; connectors não comprovados em uso real |

## 5. Plano em fatias (cada uma aditiva, com flag e teste em Postgres real)

| # | Fatia | Estado |
|---|---|---|
| W1 | `GET /me/operations` (`OMNIRA_WORKSPACE_OPS_ENABLED`) | Feito (`0d21fe20`), teste em Postgres real com modo `enforce` |
| G0 | Leitura de grupo `pending/enabled/excluded`, captura opcional (`group_pending_capture`) | Feito e integrado (000211); 8 pacotes em Postgres real |
| G1 | Grupo como conversa (`conversations.wa_group_id`, RLS `group.read`, bloqueio do Hub), abrir atendimento sem enviar nada; botão na tela do grupo | Feito e integrado (000212, ADR-0062); Postgres real + Vitest |
| W2 | Operação por aba (sessionStorage) e troca sem reload, atrás de `OMNIRA_WORKSPACE_OPS_ENABLED` | Feito (`4e84a9d9`, `6b32be88`); Vitest + Playwright 3/3; revisão independente sem CRITICAL/HIGH |
| G2 | Mensagens de grupo também em `messages` (autor por mensagem), backfill, finalizar sem contato, SSE com `group.read` | Feito e integrado (000213); Postgres real |
| AG | `tenant_agent` com `group.read`, mesmo escopo de fila/setor (decisão do dono 2026-12-08) | Feito e integrado (000214) |
| G2b | Envio ao grupo pela entrega comum; tela da conversa de grupo (autor, composer) | Feito e integrado (000215); WAHA falso; falta WAHA real |
| D9 | Várias demandas por grupo (protocolo, tarefas, casos, manuais) | Feito e integrado (sem migration) |
| P7 | Custo RLS medido; guardas de 000212 e JIT da lista corrigidos | Feito (000216, `docs/perf/RLS-BENCHMARK.md`) |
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

A revisão conservadora e as fontes consultadas estão em [FEATURE-MATRIX.md](FEATURE-MATRIX.md) e [MARKET-BENCHMARK.md](MARKET-BENCHMARK.md). A documentação do Zendesk declara que seu canal WhatsApp não suporta mensagens de grupo; para Chatwoot, Freshdesk Omni, Intercom, Respond.io e Blip não foi possível confirmar suporte ou ausência de suporte a grupos nas páginas consultadas. Não declarar liderança geral, suporte a BPO multiempresa ou equivalência com a Groups API da Meta sem evidência específica. O diferencial de grupos e Workspace do OMNIRA só vira afirmação operacional após homologação K3G real.

## 8. Jornadas (seção 21 da missão) — execução ponta a ponta

**Como reproduzir (um comando):** `scripts/e2e-journeys.sh` (todas, ~25–40 min com carga 45–140 no host) · `--ref <commit>` roda contra outro commit (só o harness vem desta árvore) · `--no-scripts` pula J21/J22 · `--keep` deixa a pilha de pé para `-g 'J00|J01|Jnn'` (as jornadas compartilham estado: J01 precisa de J00; J04/J13/J14/J17 de J03; J10/J16 de J09). Saída: uma linha por jornada + `journeys-summary.txt`.

**Pilha (isolada, descartável, `jrn-<pid>-*`, removida com `-v` no fim):** PostgreSQL 16 (migrator de produção, papel `omnira_app`, RLS + contexto assinado em `enforce`), NATS JetStream, Keycloak 25 com o realm de produção e as 7 pessoas do roteiro criadas pelo script (dados do Keycloak em Postgres: o H2 do modo dev corrompeu sob carga), `omnira-api` e `omnira-worker` compilados da árvore, web (`vite build` + `vite preview`), Chromium via Playwright, login **sempre** OIDC real. **Simulado e identificado** (`web/e2e-journeys/fake-providers.mjs`): WAHA (recebe a criação da sessão com URL de webhook e chave HMAC como o real e envia eventos assinados HMAC-SHA512; registra envios; modos queda/rejeição), CRM K3G (P0; formatos de `k3gcrm.go` e `k3g_ticketing.go`), clamd (`zINSTREAM`). Nenhum WhatsApp, CRM, ERP ou produção. IA desligada. Valkey ausente (presença não testada).

Classes: **1** ponta a ponta com componentes reais · **2** idem com provedor externo simulado · **3** parcial (diz o que falta) · **4** depende de homologação externa · **5** reprovada.

| # | Jornada | Classe | O que a execução prova |
|---|---|---|---|
| J00 | Conectar linha WhatsApp (pré-requisito) | 2 | admin A cria a conexão WAHA pela API real; o simulador recebe a sessão com webhook + chave HMAC |
| J01 | Cliente inicia conversa privada | 2 | webhook assinado → contato, conversa e mensagem; agente vê no navegador (login Keycloak) |
| J02 | Agente recebe e responde | 2 | assume e responde pela tela; worker entrega ao WAHA simulado; acks atualizam o status |
| J03 | Cliente escreve em grupo | 2 | grupo habilitado, atendimento aberto, mensagem do participante na conversa do grupo (navegador) |
| J04 | Identifica grupo, remetente e empresa | 2 | empresa vinculada ao grupo; autor da mensagem identificado |
| J05 | Grupo pendente autorizado | 2 | operadora liga a captura; 1ª mensagem de grupo novo fica guardada e aparece ao habilitar |
| J06 | Contato de duas empresas | 3 | só o vínculo a duas empresas pela API; a escolha da empresa no atendimento é a J23 |
| J07 | Operações no mesmo Workspace | 3 | membro de B + delegado do Hub em A vê as duas operações no painel; **falta** a troca sem recarregar (só no Playwright mock) |
| J08 | Acessa mídias | 2 | imagem: worker baixa do WAHA simulado, clamd simulado libera, bytes baixados iguais, imagem visível |
| J09 | Consulta CRM | 2 | conecta o CRM K3G simulado (P0) e lista empresas dele |
| J10 | Abre chamado | 2 | chamado criado no CRM K3G simulado a partir da conversa e ligado a ela (Idempotency-Key) |
| J11 | Ocorrência sem OS | 1 | service case registrado na conversa sem chamado |
| J12 | Encerra sem perder histórico | 2 | finaliza; mensagens e histórico do contato continuam; nova mensagem abre outro atendimento |
| J13 | Nova demanda no grupo após encerrar | 2 | após finalizar, a próxima mensagem do grupo abre **sozinha** um atendimento novo; o finalizado continua encerrado; a mensagem está no novo (ADR-0062 “ciclo de vida igual ao 1:1”) |
| J14 | Demandas simultâneas no grupo | 1 | duas ocorrências abertas no mesmo atendimento de grupo |
| J15 | IA desligada | 2 | rotas de IA respondem indisponível (503/404); responder e finalizar seguem |
| J16 | Integração externa indisponível | 2 | CRM fora → erro claro, conversa intacta; WAHA fora → envio pendente e sai quando volta |
| J17 | Webhook duplicado | 2 | mesmo evento (privado e grupo) entregue 2× grava 1 mensagem |
| J18 | Dois agentes no mesmo atendimento | 1 | assumem ao mesmo tempo, só um ganha, o outro não responde |
| J19 | Acesso não autorizado | 1 | B não lê/escreve A (lista, leitura, escrita); sem vínculo → “Sem Acesso” (navegador) |
| J20 | Concessão delegada revogada | 1 | delegado do Hub lê A; revogação pela API corta leitura e escrita |
| J23 | Empresa do atendimento | 2 | navegador real: uma empresa já selecionada; duas (aviso, escolhe, recarrega, permanece); sem vínculo (busca por nome, limite 10); empresa fora dos vínculos (vínculos idênticos, caso anterior intacto, auditoria de/para + `outside_contact_links`); grupo com empresa (sessão somente leitura, demanda com outra empresa, grupo e sessão intactos); outra organização não vê nem seleciona. Classe 2: as conversas chegam pelo WAHA simulado |
| J21 | Migrations sem perda | 1 | digest de 8 tabelas igual antes/depois de down/up das 3 últimas + `migrate verify` + sequência limpa (`test-migration-sequence.sh`) |
| J22 | Instalação limpa (Compose) | 1 | instalação prova: build, 212 migrations pelo serviço migrate, papel `omnira_app` com senha gerada, api/worker/web saudáveis, SPA + proxy `/api`, `/internal` 404 pelo web, CSP/nosniff/frame em HTML e assets; suíte `web/e2e` **40/41**. **Falta:** parear WhatsApp com QR real — o WAHA fixado (`gows-2026.8.2`) é recusado pelo WhatsApp (`Client outdated (405)`), depende de atualizar a imagem (homologação externa) |

**Resultado real (2026-12-08, árvore 4219b6e8, base d68b7ff4):** J00–J20 **21/21 passed** em 4,2 min de Playwright (`results.json`: 21 expected, 0 unexpected, 0 flaky); J21 PASS (digest das 8 tabelas idêntico após down/up de 000226–000228, `migrate verify` OK, sequência limpa OK). J22 no run completo: FAIL no build (ver achados); após as correções, rodado à parte 2× (`CR_PROJECT=jrn-j22c-… scripts/cleanroom-compose.sh`): 1× a corrida de montagem do media (achado), 1× instalação inteira OK e a suíte `web/e2e` 21 passed / 20 failed. Depois da atualização da suíte (fresco, carga ~20): **40/41**, a única falha é o QR real do WAHA (externo). Carga do host no início: 44,9 (24 CPUs); migrations 429 s sob essa carga. Contagem por classe (23 linhas, J00 é preparação): 1 = 6, 2 = 14, 3 = 2, 4 = 1, 5 = 0.

**Medição antes/depois:** não feita. d68b7ff4 difere de 293c6cf7 só em docs (nada a medir); origin/main (a6782bf3) é anterior à simplificação e o hubctl de lá não tem `--queues` (o script cai para o contrato antigo), mas a comparação não foi rodada: a carga 45–140 do host torna tempos incomparáveis. `scripts/e2e-journeys.sh --ref <commit>` roda quando houver janela.

**Achados:**
- **Corrigido (25d7a6fb):** não havia `web/.dockerignore`; um `web/node_modules` local (binários do host, ou link) entrava no contexto e o `COPY . .` colidia com o `npm ci` → build do web quebrava na instalação limpa.
- **Corrigido (25d7a6fb):** `web/e2e/fixtures.sql` criava a fila padrão com id fixo, mas o serviço `seed` (`tools/seed-dev.sql`) já cria a "Default" com outro id → fila pulada, FK em `queue_members`. Agora o fixture usa a fila padrão existente.
- **Corrigido no harness:** o override do clean room não zerava `container_name` do `valkey` (dependência nova da api) → o clean room criava um `omnira-valkey` real publicando 127.0.0.1:6379 (colide com uma pilha local).
- **Aberto (fatia Compose), corrida na instalação limpa:** a api monta `media_data` **somente leitura** e `media_outbound` dentro dele (`/var/lib/omnira/media/outbound`); num volume novo o ponto de montagem só existe depois que o worker (rw) sobe. Se a api sobe antes: `make mountpoint … read-only file system`, api não inicia. Visto em 3 de 7 subidas (2026-12-08). Correção provável: criar `outbound` na imagem/volume ou `depends_on: worker` na api.
- **Resolvido na árvore (2026-12-09), aberto em produção:** `gows-2026.8.2` recebia `Client outdated (405) connect failure (client version: 2.3000.1045649367)` do WhatsApp (log do próprio WAHA, engine gows) e não gerava QR. Com `gows-2026.11.1` a J22 passa 41/41, incluindo o QR real (evidência em `/data/cafegpt/tmp/omnira-evidence/j22-run1*` e `j22-run2*`). Padrão do compose/scripts: `${WAHA_IMAGE:-devlikeapro/waha:gows-2026.11.1}`. A imagem em produção NÃO foi verificada nem alterada: se ainda for `gows-2026.8.2`, parear linha nova falha igual. Homologação real do canal continua NÃO EXECUTADA.
- **Observação (não investigada a fundo):** a api registra muitas vezes `tenancy: erro pós-resposta ao commitar sessão: failed to deallocate cached statement(s): conn closed` (`internal/tenancy/adapters/http.go`). Provável cancelamento da requisição (SSE/navegação) depois da resposta; não vi efeito nos testes.
- **Resolvido (d38c9377, 55609071), suíte `web/e2e` atualizada para a UI atual sem afrouxar asserção:** linha da conversa é botão de lista, cabeçalho `h3`, detalhes do atendimento abrem pelo cabeçalho, layout de 2 painéis desde `md` (768), ficha da pessoa em abas (cada verificação na sua aba; o teste do admin prova presente o que o do supervisor prova ausente), título "Pessoas", texto de 403 de canais. Sem atendente a UI não oferece composer: o teste agora também prova 409 do backend e nada gravado. Chamado: desde PRODUCT.6-M a API valida o pedido (400) e quem age (403/404/409) **antes** de resolver o conector (503, comentário no `CreateExternalTicket`: credencial nunca é resolvida para quem não pode agir) — não é regressão; o teste manda pedido válido numa conversa que o agente detém: 503 e nenhum chamado. Atividade CRM: formulário removido de propósito (PRODUCT.7B1B); o teste prova que não há como criar. Convite: o clean room não configurava SMTP e o firewall do host impede container→host; usa o Mailpit do compose (perfil dev). Fixtures: nomes dos tenants prevalecem sobre o seed.
- J13 fixado ao ADR-0062: a mensagem depois de finalizar abre um atendimento **novo** (o finalizado nunca é reaberto). Rodado: J00–J20 21/21 com o J13 novo (2026-12-08, carga ~25).
- Contrato Hub sem `--queues` cobre **nenhuma** fila (000219, intencional): o delegado não via nada até `contract scope --queues all`. Vale para o roteiro de implantação.
- Harness: o Keycloak em modo dev (H2) corrompe o arquivo sob carga alta (`MVStoreException` → todo login vira `invalid_user_credentials`); `locator.click` no botão de SSO espera o `load` do Keycloak e estoura sob carga (o harness usa clique de DOM + `commit`).
- Fora do alcance desta pilha (classe 4 se forem exigidos): WhatsApp/WAHA real (pareamento, `scripts/w3-smoke.sh`), CRM K3G real, ClamAV real (`scripts/test-clamd-real.sh`), TLS/DNS/Nginx de produção.

## Empresa do atendimento (P0, branch simp/company-context)

Escolher/corrigir a empresa cliente (`customer_accounts`) da sessão de atendimento, no painel lateral existente (seção "Protocolo e tarefas").

- **Regra do `PATCH /service-sessions/{id}`** (decisão registrada em `Service.Patch`; revista pelo dono em 2026-12): sessão de grupo aceita só a empresa do grupo (`wa_groups.account_id`) e não a limpa; grupo sem empresa aceita qualquer empresa visível ao ator, só na sessão; demais sessões aceitam **qualquer empresa visível ao ator no contexto efetivo** (RLS do tenant; para agente Hub, só a instância da concessão), **escolhida de forma explícita**: as vinculadas ao contato são oferecidas primeiro e uma empresa fora dos vínculos permanentes é aceita e marcada `outside_contact_links=true` no evento e na auditoria (ids apenas, sem PII). Empresa inexistente/invisível (outro tenant, outra instância do Hub, concessão revogada, Hub sem `contact.read`) é 400 `invalid` (o módulo todo mapeia referência recusada para 400, não 422). `clear_customer: true` volta a "sem empresa". Pedir o que já é igual não gera versão nem evento. O participante/telefone nunca decide a empresa.
- **Autoridade sobre o grupo (correção de segurança, 2026-12):** mudar a empresa de uma sessão **de grupo** (PATCH, `clear_customer` ou `customer_id` na abertura) e abrir uma demanda com empresa própria exigem `group.read` efetivo (papel do membro, ou concessão E teto do contrato no Hub) **e** a linha de `wa_groups` legível pelo ator (`ConversationFacts.GroupID`/`GroupReadable`). Antes, quem lia a conversa mas não a linha do grupo recebia `group_account_id` vazio, e o PATCH tratava isso como "grupo sem empresa" e aceitava qualquer uma; agora a empresa desconhecida é recusa (403, falha fechada), nunca "sem restrição". Sem novo motor de autorização: `actor_has_permission` (via `Authorizer.Has`) + RLS.
- **Demanda de grupo com empresa própria:** a empresa padrão do grupo continua a da SESSÃO do grupo (não troca na sessão). Um caso (ocorrência) aberto dentro do grupo pode ter outra empresa visível e autorizada ao ator; `wa_groups.account_id`, a sessão e os casos já abertos não mudam; o evento e a auditoria do caso levam `customer_id_from`/`customer_id_to` e `outside_group_company=true`. Tarefas não têm empresa própria no modelo (herdam do caso/sessão): nada a mudar nelas.
- **Jornada J23 (2026-12-09, `scripts/e2e-journeys.sh --no-scripts -g J23`, árvore 1237b740+dirty, carga ~16):** PASS [2], 18 s; as seis cenas A–F passam sozinhas (a jornada prepara a própria linha WAHA e os dados, não depende das outras). Evidência em `/data/cafegpt/tmp/omnira-evidence/j23-out` e `j23-run2.log`. Não prova WhatsApp real nem o Hub pelo navegador (o Hub é provado em `internal/hub/adapters/servicectx_company_*_integration_test.go`).
- **Só a sessão muda:** vínculos do contato, vínculo do grupo, titularidade da conversa, casos/tarefas já abertos e permissões ficam como estavam (testes comparam as tabelas antes/depois). Evento `service_session.classified` e auditoria levam `customer_id_from`/`customer_id` (ids).
- **Abertura:** contato com UMA empresa abre a sessão já com ela; várias ou nenhuma, a sessão abre sem empresa. `POST /service-sessions` com `customer_id` aplica a mesma regra do PATCH.
- **UI:** `CompanyPicker` (lista das vinculadas, principal primeiro; sempre "Selecionar outra empresa autorizada" = busca por nome, limite 10, a mesma do contato sem vínculo, que abre a busca direto) usado no painel da sessão e no formulário de nova ocorrência (padrão = empresa da sessão; em grupo, a do grupo, substituível só na demanda, sem "Remover"). Aviso "Escolha a empresa deste atendimento." enquanto há várias e nenhuma escolhida. O formulário de chamado externo passa a pré-selecionar a empresa do atendimento (o servidor continua revalidando).
- **Tempo real:** não há evento SSE próprio de sessão; o painel recarrega por poll de 20 s enquanto o atendimento está ativo e o SSE da conversa invalida `service-session`.
- **Limitações:** busca de empresa fora dos vínculos no painel do Workspace do Hub (`hub` explícito) usa o endpoint de contas com o cabeçalho do Hub, mas o nome de uma empresa já escolhida só aparece se ela estiver na lista de vínculos; um delegado Hub sem `contact.read` não enxerga empresas (a escolha é recusada com 400).
