# OMNIRA Copilot — consolidação e prontidão operacional (CP.01–CP.07)

**Posição Git (atualizada em 2026-12-10, após a ordem do dono):** a branch do CP.09, `feat/omnira-copilot-product-experience` (preservada), foi integrada **localmente, por fast-forward**, em `integ/omnira-copilot-ops-readiness` (de `fdcc712e` para `4732c812`; ancestralidade, árvore limpa, ausência de trabalho concorrente, integridade dos objetos e identidade do código testado verificadas — 14.14). Commits posteriores a `4732c812` nas duas branches são **só de documentação**. **Sem push, sem merge na main (`950514ce`), sem tag, sem deploy.** Qualquer frase histórica abaixo que diga "integrada" sem data refere-se ao CP.08.

**Vocabulário de estado (usar só estes; um item pode ter vários):** `Implementado` (código existe) · `Testado` (unit/PG/HTTP/E2E em ambiente descartável, simuladores) · `Homologado em laboratório` (pilha real isolada, dados sintéticos) · `Homologado com fornecedor real` (Gemini/CRM/WhatsApp reais) · `Aprovado visualmente` (só o responsável do produto) · `Liberado em piloto` · `Liberado em produção`. **Hoje, para o Copiloto: Implementado + Testado + Homologado em laboratório; os demais, nenhum.** Execuções reais anteriores (CRM K3G e Gemini em testes de integração, homologação de grupos) são registradas à parte em 14.13 e **não** equivalem à homologação completa.

Antes (histórico CP.07): branch integradora `integ/omnira-copilot-ops-readiness` (a partir de `integ/omnira-copilot-consolidation`, que consolidou `feat/omnira-copilot-workspace` sobre a main atual).
**Sem push, sem merge na main, sem tag, sem deploy, sem alteração de produção.** Vocabulário do ADR-0036: IMPLEMENTED / NOT WIRED / UNIT, POSTGRES, HTTP, E2E VERIFIED / BLOCKED.
Complementa `COPILOT-WORKSPACE-STATUS.md` (história da homologação 2026-12-09), `COPILOT-RETENTION-POLICY.md` e `COPILOT-WORKSPACE-API-CONTRACT.md`.

> **O Copiloto NÃO está declarado "integralmente homologado".** Falta, por ordem de importância: (1) uma passagem com **WhatsApp real** e dados de cliente (nunca feita); (2) Gemini real
> **sobre o laço do navegador** (o Gemini real foi exercitado por testes de integração com dados sintéticos; as jornadas de navegador usam o simulador); (3) CRM real com a credencial de
> escopo mínimo (a credencial usada na homologação tem origem desconhecida — ver "Credencial dedicada"); (4) ~~medição com várias réplicas da API~~ **feita em CP.08** (13.5). Ver a seção 13 (fechamento) e a lista única de dependências (13.11). Ver "Pendências externas".

## 1. O que mudou nesta missão

| Item | Resultado |
|---|---|
| CP.01 consolidação | Branch integradora a partir da main; migrations 208–242 sem número duplicado (Copilot = 237 workspace, 238 `copilot.use`, 239 retenção, 240 varreduras de mídia, 241 acesso delegado, 242 prazo de mídia explícito); teste de integração completo no commit final (seção 5). |
| CP.02 retenção única | Varreduras de mídia (inbound, grupos, saída enviada) passam a ler o prazo **da política do tenant** quando `OMNIRA_RETENTION_MEDIA_FROM_POLICY=true` **e** a organização salvou o prazo de mídia explicitamente (migration 242; ver "Retenção de mídia — decisão do dono"); **desligada** (padrão), ou sem prazo explícito, o prazo legado de 60 dias é exatamente o de antes. Retenção legal protege **sempre**, nos dois modos. Cada arquivo é reconferido sob o lock consultivo por tenant (`PurgeFile`) imediatamente antes de remover (achado HIGH do Codex, corrigido com teste que falha sem a correção). Nenhuma exclusão é propagada ao CRM. **Não ativado em produção.** |
| CP.03 Copiloto no Hub | O mesmo Copiloto, por delegação (`X-Omnira-Acting-As: hub:<id>`): chave `copilot.use` delegável (migration 241), políticas RLS próprias do contexto delegado + trava restritiva por tenant, revalidação a cada linha (inclusive na confirmação), auditoria com agente + Hub + tenant efetivo. Sem segundo Copiloto, sem membership artificial, sem bypass de RLS. Preset `copiloto` no Hub. Padrão **desligado** (`OMNIRA_COPILOT_DELEGATED_ENABLED`). |
| CP.04 multimodal sob demanda | Ferramenta `inspect_media`: o modelo pede UM arquivo da conversa atual (máx. 2 por resposta); só arquivo liberado (limpo); recusa quarentena/infectado/outra conversa; tetos de MIME/tamanho; vai ao provedor só naquela resposta, nunca ao cliente; conteúdo tratado como dado. Padrão **desligado** (`OMNIRA_COPILOT_MEDIA_ENABLED`). **Achado da jornada de navegador, corrigido:** essa chave tinha campo e consumidor mas **nenhuma linha que a lesse do ambiente** — a mídia nunca poderia ser ligada (teste `TestCopilotAndRetentionSwitches…`). |
| CP.05 jornadas | 24 jornadas (CJ00–CJ23) em navegador real (Chromium) contra backend real (CJ21–CJ23 executadas em CP.08) + 9 casos de 2 réplicas (R1–R9); seção 4 e 13. |
| CP.06 segurança e capacidade | Medido (seção 6). Corrigidos: **resposta do Copiloto >15 s era cortada pelo `WriteTimeout` do servidor** (ver 6.2) e **conexões presas durante o CRM** agora têm teto por processo (6.1). |
| CP.07 Codex | Rodada 1 (HIGH: corrida entre retenção legal e varredura → corrigido). Rodada 2 sobre o delta final (1 HIGH + 3 MEDIUM → corrigidos). Seção 7. |

## 2. Matriz de funcionalidades (estado)

| Funcionalidade | Chave/padrão | Estado | Evidência |
|---|---|---|---|
| Painel Copiloto (Contexto \| Chamados \| Copiloto), painel antigo preservado | `localStorage omnira.copilot.panel` / `VITE_COPILOT_PANEL` · desligado | E2E VERIFIED (navegador + backend real; IA/CRM/WhatsApp simulados) | CJ01–CJ09, CJ19, CJ20 |
| Assistente de atendimento (perguntas, fontes citadas, incerteza) | `OMNIRA_COPILOT_WORKSPACE_ENABLED` · desligado | POSTGRES + HTTP + E2E VERIFIED; Gemini real só por teste de integração (sintético) | CJ03, CJ04; `copilot_live_gemini_integration_test.go` |
| Consulta de chamados do CRM (lista, detalhe, timeline) | sem flag (`ticket.read`/`ticket.create`) | E2E VERIFIED contra CRM simulado; CRM real homologado em 2026-12-09 (leituras e escritas privadas no chamado 28677) | CJ06, CJ07; relatório de 2026-12-09 |
| Propostas com confirmação humana (nota privada, novo chamado, status) | idem | E2E VERIFIED; segunda confirmação não duplica; incerto nunca repete sozinho | CJ08, CJ09, CJ12 |
| Copiloto delegado pelo Hub | `OMNIRA_COPILOT_DELEGATED_ENABLED` + preset `copiloto` · desligado | E2E VERIFIED no workspace da instância (agente do Hub no navegador; revogação fecha leitura e escrita) · **UNIT VERIFIED** na caixa do Hub (mesmo painel, alvo = empresa do item; opções do navegador + chave + admissão) · CJ21–CJ23 (lista "Todas as operações", grupo, revogação com a aba aberta, resposta em voo) escritas, **NOT RUN** | CJ02, CJ17; `CopilotPanelDelegated.test.tsx`, `HubInboxCopilot.test.tsx` |
| Mídia sob demanda | `OMNIRA_COPILOT_MEDIA_ENABLED` · desligado | UNIT + POSTGRES + E2E VERIFIED (simulador recebe exatamente 1 arquivo; nada ao cliente) | CJ10, CJ11 |
| Retenção por tenant (política, simulação, hold, apagamento só da memória do Copiloto) | `OMNIRA_RETENTION_EXECUTE_ENABLED` · desligado | POSTGRES + HTTP + E2E VERIFIED (apagamento recusado com a chave desligada) | CJ18 |
| Varreduras de mídia pelo prazo da política | `OMNIRA_RETENTION_MEDIA_FROM_POLICY` · desligado | POSTGRES VERIFIED (corrida com hold provada) | `retention_hold_race_test.go` |
| Limite de CRM simultâneo do assistente | `OMNIRA_COPILOT_CRM_CONCURRENCY` · 2 | UNIT + medição em stack real | seção 6.1 |
| Cartão "Retenção de dados" (`media_sweep` / `automatic_sweep`) | — | UNIT (Vitest); mostra prazo efetivo de mídia, origem, se a varredura segue a política e o aviso de retenção legal | `RetentionCard.test.tsx` |

## 3. Matriz de autorização (Tenant × Hub)

| Aspecto | Membro do tenant (direto) | Agente do Hub (delegado) |
|---|---|---|
| Quem vale | `current_user_id()` + `has_active_membership` | `acting_hub()` + `acting_tenant()`; **sem** membership |
| Chave | `copilot.use` (migration 238: todo papel que atende) | `copilot.use` delegável (migration 241): grant **e** teto do contrato, avaliados a cada linha |
| Conversa visível | RLS de conversas + escopo de fila do membro | mesmas regras da caixa do Hub: escopo de fila do contrato, `group.read` para grupos, sem contatos internos |
| Sessão/mensagens/propostas | só do autor (FORCE RLS; system admin não lê) | só do autor, só do tenant efetivo (política restritiva `*_acting_pin`) |
| Mesma pessoa membro e delegado | uma conversa privada por (tenant, pessoa, conversa) | idem: o histórico não se mistura |
| Confirmar proposta | reautoriza pelos serviços de chamado | idem; grant revogado ⇒ nada a confirmar (provado em CJ17) |
| Auditoria | agente + conversa | agente + `hub_id` + tenant efetivo (`metadata->>'hub_id'`) |
| Rotas | `Delegable(copilot.use, …)` com `DelegationGate`; lista de rotas delegáveis em `delegable_routes_test.go` | idem; chave desligada ⇒ `503 disabled` |
| Onde o painel web aparece | `InboxWorkspace` da empresa (membro) | (a) o `InboxWorkspace` da instância em que o agente entrou pelo Hub — inclusive vindo da lista "Todas as operações" (CJ02; CJ21–CJ23 escritas); (b) **a caixa do Hub (`HubInboxPage`), no item aberto, para a empresa DO ITEM** (`detail.tenant.id`, nunca o tenant da sessão): o mesmo `CopilotPanel` com `target = {hubId, tenantId}`, cada requisição com `X-Omnira-Acting-As: hub:<id>` e a empresa na URL, caches por Hub + empresa + conversa |
| Quando o painel é oferecido no item do Hub | — | **todas**: (1) as duas opções do navegador (`omnira.copilot.panel` **e** `omnira.copilot.delegated`, ou `VITE_COPILOT_PANEL`/`VITE_COPILOT_DELEGATED`); (2) o servidor disse que a concessão tem `copilot.use` (`access.keys` do item: concessão **e** teto do contrato); (3) `copilot/status` da conversa responde 200 (chave do servidor, contrato, concessão e visibilidade da conversa). Qualquer outra coisa mantém o painel "Detalhes do atendimento" de antes. Concessão perdida/servidor que deixa de admitir ⇒ o painel fecha e o que ele carregou daquela empresa sai da memória (próxima leitura, até 15 s). O frontend nunca concede `copilot.use` nem escolhe empresa |
| Abas no item do Hub | — | **Contexto** guarda as seções que o item já tinha (`HubContextPane` / `DelegatedSections`, só as que as chaves permitem) · **Chamados** exige `ticket.read` **ou** `ticket.create` (a regra do servidor) · **Copiloto** mostra `desabilitado` / `sem autorização` / `indisponível` / `sem orçamento` (nunca erro cru: 404 do `DelegationGate` lê-se "desabilitado") |
| Grupo da empresa | `group.read` do papel | `group.read` delegado (concessão **e** teto): sem ele a conversa do grupo não existe para o agente (nem o Copiloto); com ele o painel abre com o contexto do grupo (nome, "Grupo", empresa do grupo). Preset `copiloto` **não** inclui `group.read` |
| Fora de escopo | — | Uma lista única que misture itens de várias empresas **dentro do painel** (a lista "Todas as operações" abre cada linha na sua operação; não há painel multiempresa). O painel só trabalha numa empresa por vez, a do item aberto |

## 4. Evidência das jornadas (CP.05)

Harness: `scripts/e2e-journeys.sh --copilot` (PostgreSQL, NATS, Keycloak, `omnira-api`, `omnira-worker`, bundle web **reais e descartáveis**, Chromium real) + simuladores de WhatsApp/CRM/Gemini/clamd
(`web/e2e-journeys/fake-providers.mjs`). Duas fases: com todas as chaves ligadas (CJ00–CJ19) e depois com a API reiniciada com **todas desligadas** (CJ20, reversão por chaves).
O harness recusa rodar fora do alvo descartável (loopback + marcador `jrn-<pid>`) e grava a saída com permissão privada (Codex r2).

Resultado do commit `36b67023`: 21/21 PASS (`…/cp05/final/journeys-summary.txt`). Categorias de evidência (nada abaixo é "WhatsApp real"):

| Categoria | O que é real | O que é simulado |
|---|---|---|
| Infra real | PostgreSQL (RLS FORCE, migrador de produção), NATS, Keycloak (OIDC), api, worker, bundle web | — |
| Navegador real | Chromium dirigindo a UI (login OIDC, painel, confirmação, responsivo 1920/1280/1024/390) | — |
| Provedores simulados | — | WhatsApp (WAHA), CRM K3G, Gemini, clamd |
| Provedores reais | **nenhuma** jornada de navegador | Gemini real e CRM real foram exercitados por testes de integração com portão por variável (2026-12-09), fora destas jornadas |
| WhatsApp real | **nunca executado** | — |

| # | Jornada | Classe |
|---|---|---|
| CJ00 | preparação (linha, conversa, CRM conectado, chamado, empresa) | 2 |
| CJ01 | atendimento na operação: painel, status do servidor (modalidades) | 2 |
| CJ02 | Hub delegado: mesmo Copiloto, auditoria agente+Hub+tenant | 2 |
| CJ03 | conversa individual + pergunta contextual com fonte citada | 2 |
| CJ04 | grupo com participantes | 2 |
| CJ05 | seleção de empresa (estranha recusada antes de gastar IA) | 2 |
| CJ06/07 | consulta de chamado e timeline | 2 |
| CJ08/09 | proposta de nota privada; confirmação humana (diálogo nativo) e 2ª confirmação sem duplicar | 2 |
| CJ10/11 | anexo autorizado sob demanda; mídia recusada | 2 |
| CJ12 | resultado incerto e reconciliação | 2 |
| CJ13 | CRM indisponível | 2 |
| CJ14/15/16 | Gemini indisponível; orçamento esgotado; limite de 20/min | 2 |
| CJ17 | revogação de acesso | 2 |
| CJ18 | retenção desabilitada por padrão | 2 |
| CJ19 | layout responsivo (4 resoluções) | 2 |
| CJ20 | rollback por chaves (API reiniciada com tudo desligado) | 2 |
| CJ21 | caixa unificada: agente do Hub abre o atendimento privado da empresa A na lista "Todas as operações"; pergunta com fonte, consulta de chamado, aba Chamados; a **escrita sem deter o atendimento é recusada** (card "Falhou", nada chega ao CRM) | 2 — **EXECUTADA** (CP.08) |
| CJ22 | grupo empresarial delegado: sem `group.read` recusado; com `group.read` abre com o contexto do grupo | 2 — **EXECUTADA** (CP.08) |
| CJ23 | revogação com a aba aberta (leitura e escrita fecham) e troca de atendimento com resposta em voo (não vaza) | 2 — **EXECUTADA** (CP.08) |

Capturas: `/data/cafegpt/tmp/omnira-evidence/copilot/cp05/final/screens/` (14 imagens, incluindo `cj20-painel-legado-com-chaves-desligadas.png` = "depois" do rollback e `cj01-…` = "antes/depois" do painel).

## 5. Gates de teste (resultado real)

Logs e hashes em `/data/cafegpt/tmp/omnira-evidence/copilot/cp01/` (`gate-final.log`, `gate-unit.log`, `gate-head.txt`) e `…/cp05/final/` (jornadas).

| Gate | Commit testado | Resultado |
|---|---|---|
| Integração Go (`scripts/test-integration.sh`, sem argumentos, PostgreSQL/NATS reais descartáveis, 50 pacotes) | `36b67023` | **49 de 50 PASS**; falhou `internal/tenancy/adapters` (`TestListRolesReturnsFixedPermissionMatrixReadOnly`: a matriz de papéis HTTP não listava `copilot.use`, mesma causa do `4cdaa549`). Corrigido no teste (`copilot.use` concedido pela migration 238 a todo papel que atende) e o **pacote inteiro reexecutado: PASS (62,9 s)**. Os outros 49 pacotes **não foram reexecutados** depois dos commits seguintes, que mudam só: validação de `OMNIRA_COPILOT_CRM_CONCURRENCY` em `Validate()` (+teste), `vitest.config.ts`, docs e o teste acima. |
| `go build ./...`, `go vet ./...`, `go test ./internal/... ./apps/... -short` | `36b67023` | PASS (sem saída de falha) |
| `tsc --noEmit` | `36b67023` | PASS |
| Vitest completo | `7525b114` (depois de excluir `e2e-copilot`, que é Playwright) | **144 arquivos, 1544 testes PASS** (na rodada de `36b67023`, 2 arquivos Playwright eram coletados por engano e falhavam ao importar: configuração, não produto) |
| Jornadas de navegador (`--copilot`, duas fases) | `36b67023` | **21/21 PASS** (CJ00–CJ19 com chaves ligadas; CJ20 com a API reiniciada com tudo desligado) |
| Config (`internal/platform/config`) | `7525b114` | PASS (chaves lidas do ambiente, padrão desligado; limite negativo recusado na subida) |
| Chaves desligadas preservam o comportamento | — | CJ20 (navegador) + testes de unidade; triggers/funções das migrations 237–241 não dependem de chave (seção 8) |

Os commits posteriores a `36b67023` não tocam código de produto além da validação de configuração; mesmo assim, **quem for mesclar deve reexecutar o gate completo no commit que vai mesclar**.

## 6. CP.06 — segurança e capacidade

### 6.1 Conexões presas durante chamadas ao CRM (HIGH, medido)

Auditoria estática achou: as duas ferramentas de leitura do CRM e a execução de uma proposta confirmada seguram **uma conexão do pool** enquanto o CRM responde. Medição em stack real
(`web/e2e-copilot/cp06-capacity.spec.ts`, CRM simulado com 6 s de atraso, `COPILOT_CAPACITY=1`; resultados em `…/copilot/cp06/capacity-*.json`):

| Pool da API | Limite do assistente | 2 perguntas/confirmações simultâneas | Requisição sem relação (sonda) |
|---|---|---|---|
| 4 | (sem limite) | 2 conexões `idle in transaction` durante o CRM | 22–29 ms (normal) |
| 2 | (sem limite) | 2 conexões presas | **22 057 ms** (pergunta) / **3 429 ms** (confirmação) — pool esgotado |
| 2 | 1 | 1 conexão presa; a outra operação espera vaga | 14–25 ms (normal); confirmação 266 ms no pior caso |

Conclusão: cada operação do assistente presa ao CRM custa exatamente 1 conexão; esgotar o pool exige tantas operações simultâneas quanto conexões. **Correção:** teto por processo
(`OMNIRA_COPILOT_CRM_CONCURRENCY`, padrão **2** = metade do menor pool padrão, 0 = sem limite). Leitura sem vaga em 8 s → o modelo recebe "consulta ao CRM indisponível agora" (lacuna, nunca erro cru);
confirmação sem vaga → `503 busy` com `Retry-After`, **antes** de sair de `proposed` (pode ser repetida). Testes: `crm_capacity_test.go`.
**Em produção:** conferir o tamanho real do pool (`pool_max_conns` na URL do banco; padrão `max(4, NumCPU)`) e manter `CRM_CONCURRENCY` ≤ metade dele.

### 6.2 `WriteTimeout` de 15 s cortava respostas longas (achado novo, corrigido)

Com o CRM a 6 s e duas consultas na mesma pergunta, a pergunta levou 48 s e respondeu **500** (a resposta já estava gravada, mas a conexão tinha sido fechada). O servidor tem `WriteTimeout: 15s` para todas as rotas.
As rotas `messages` e `proposals/{id}/confirm` agora estendem o próprio prazo de escrita (4 min). Teste: `TestLongRequestsExtendTheServerWriteDeadline`. Medido depois: 24 s → 200.
**Atenção ao proxy:** o Nginx público precisa de `proxy_read_timeout` ≥ 120 s para essas rotas (o padrão de 60 s ainda cortaria uma resposta de 60–120 s). Ver `docs/architecture/DEPLOYMENT-NGINX.md`.

### 6.3 Desligar o Copiloto

- Pergunta nova: `503 disabled`. Confirmar/editar proposta existente: também `503 disabled` (`ConfirmProposal` checa a chave; corrigido nesta missão — antes só a pergunta checava). Cancelar continua possível.
- **Em voo:** uma confirmação que já começou a executar termina e grava o resultado (`context.WithoutCancel`, teto de 2 min); uma pergunta em andamento termina de responder. A chave é lida **na subida**: desligar exige reiniciar a API (reinício encerra em até 10 s; uma confirmação cortada pelo desligamento fica `executing` e é recuperada preguiçosamente para `uncertain` — o CRM é conferido por uma pessoa, nada é repetido).
- SIGTERM/SIGKILL durante a confirmação: **medido em CP.08** (13.5).

### 6.4 Outras verificações

| Item | Resultado |
|---|---|
| Limite de perguntas (20/min/usuário) e `ErrBusy` | **por processo**: com N réplicas vira N×20 (**medido** com 2 réplicas: 20+20 passam, 2 limitadas em cada; nunca apresentar como limite global). O teto real é o orçamento de IA (reservas em PostgreSQL, compartilhadas) — CJ15/CJ16/R2. |
| Orçamento entre processos | reservas em `ai_budget_*` no PostgreSQL ⇒ compartilhado entre réplicas (**medido**: R2, esgotado no banco as duas réplicas recusam antes de chamar o provedor) |
| `SECURITY DEFINER` | `retention_report` e `retention_copilot_purge` (migration 239) autorizam **no corpo** (`tenant.manage` no próprio tenant ou system admin) e fixam `search_path`; as de 240 são `SECURITY INVOKER`. O teste `definer_hardening_test` cobre `search_path`; as concessões e a autorização no corpo são cobertas por `retention_integration_test.go` (outro tenant recusado). Pendência: qualificar `public.*` no estilo da casa e `statement_timeout` no purge (LOW). |
| Credencial do CRM | ver abaixo |

### 6.5 Credencial dedicada de escopo mínimo para o CRM (procedimento — não executado)

A credencial usada em 2026-12-09 tem origem desconhecida e não pode ser considerada de escopo mínimo. Antes de ligar o Copiloto em produção:

1. Pedir ao dono do CRM K3G uma chave **somente do OMNIRA**, só para o tenant/empresa piloto, com: ler chamados e timeline; criar acompanhamento **privado**; (opcional) alterar status. **Sem** exclusão, sem leitura de outras empresas, sem usuários/administração.
2. Cadastrar por `POST /channels/connections` (provedor `k3g_crm`, canal `erp`) e validar com `POST …/{id}/test`. Um único ativo por tenant (duplicado ⇒ estado `credential_invalid`).
3. A chave nunca é impressa, logada ou colocada em fila; fica cifrada (AES-256-GCM, ADR-0009). Rotação: criar nova conexão, testar, desativar a antiga.
4. Prova: `GET` de uma empresa fora do escopo deve falhar no CRM; tentativa de exclusão deve ser recusada pelo CRM.

## 7. Revisão independente (CP.07)

| Rodada | Veredito | Achados | Destino |
|---|---|---|---|
| Codex r1 (delta de retenção) | needs-attention | HIGH: criação de retenção legal não serializada com as três varreduras de mídia | Corrigido (`PurgeFile` sob lock + reconferência), 3 testes que falham sem a correção |
| Codex r2 (delta final `a2754010..HEAD`) | needs-attention | HIGH: Playwright aceitava alvo arbitrário · MED: colisão id de conta × id externo · MED: status anunciava mídia sem leitor · MED: artefatos com permissão aberta | Todos corrigidos: `assertDisposableTarget` (+ teste), `ResolveCompany` recusa valor ambíguo (+ teste), `copilotMediaReady` só após abrir o leitor, `umask 077`/`chmod 700` e traces desligados por padrão |
| Codex r3 (delta `4577a2b2..HEAD`: prazo de escrita, limitador de CRM) | needs-attention | MED: valor negativo em `OMNIRA_COPILOT_CRM_CONCURRENCY` desligava o limite em silêncio | Corrigido: `Validate()` recusa negativo (0 = único "sem limite" explícito); teste. Sem achado em `extendWriteDeadline`/`acquireCRM` |
| Codex r4 | **não executado** sobre o último commit (só testes de configuração/teste mudaram depois da r3) | | `CODEX_PLUGIN_NOT_EXECUTED` para esse delta mínimo |

Evidência: `/data/cafegpt/tmp/omnira-evidence/copilot/codex/`. Revisões anteriores (rodadas 1–5 de 2026-12-09) estão no STATUS.

## 8. Impacto das migrations e independência das chaves

Migrations 237–242 são aditivas (`up`/`down` com roundtrip). **Mesmo com todas as chaves desligadas** ficam ativos: tabelas `copilot_*` (vazias), RLS FORCE e políticas (membro, delegada e `*_acting_pin`),
triggers `copilot_proposals_guard_session`, `retention_legal_holds_*` e `tenant_retention_policies_*` (lock por tenant), funções `retention_*` (`SECURITY DEFINER` as de 239; `INVOKER` as de 240),
a chave `copilot.use` concedida a todo papel que atende e a delegável em `permission_domains`. Nada disso muda a leitura ou a escrita das tabelas existentes. O preset `copiloto` só vale para contratos novos.
Antes de qualquer deploy: `scripts/migrate-sql.sh status` (somente leitura) contra o ledger do alvo. Se um banco de dev/homologação já aplicou versões renomeadas, ajustar o ledger daquele banco (não o de produção).

## 9. Procedimento de ativação (somente após ordem do dono)

1. Backup do banco; `migrate-sql.sh status`; aplicar 208–242 (as que faltarem).
2. Deploy com **todas** as chaves desligadas; conferir `GET …/copilot/status` = `disabled` e o painel antigo.
3. Credencial dedicada do CRM (6.5); orçamento de IA e preço do modelo definidos (`ai_budget_limits`, `ai_model_prices`).
4. Conferir `pool_max_conns` e `OMNIRA_COPILOT_CRM_CONCURRENCY`; Nginx com `proxy_read_timeout` ≥ 120 s nas rotas do Copiloto.
5. Ligar `OMNIRA_COPILOT_WORKSPACE_ENABLED=true` (e IA da plataforma pronta) **só no tenant de teste**; opt-in no navegador (`omnira.copilot.panel`).
6. Uma pergunta real com chave Gemini autorizada e **sem dados de cliente**; conferir fontes e orçamento.
7. (Opcional, depois) `OMNIRA_COPILOT_DELEGATED_ENABLED` + preset `copiloto` num contrato de teste; `OMNIRA_COPILOT_MEDIA_ENABLED`; `OMNIRA_RETENTION_MEDIA_FROM_POLICY` só depois de a K3G salvar o prazo de mídia de 180 dias explicitamente (as demais organizações seguem em 60).

## 10. Procedimento de rollback

- Desligar `OMNIRA_COPILOT_WORKSPACE_ENABLED` (e as demais) e reiniciar a API: perguntas e confirmações recusadas, painel antigo volta (CJ20). Sem perda de dados.
- Retenção: `OMNIRA_RETENTION_EXECUTE_ENABLED` e `enforcement_enabled` desligados ⇒ nada apaga. `OMNIRA_RETENTION_MEDIA_FROM_POLICY` desligado ⇒ prazo legado de 60 dias.
- Migrations: `*.down.sql` (237–242) provados em roundtrip; as tabelas podem permanecer vazias.

## 11. Pendências externas e riscos residuais

| # | Item | Quem |
|---|---|---|
| P1 | Passagem com WhatsApp real e número de teste (nunca feita) | dono |
| P2 | Gemini real no laço completo do navegador, sem dados de cliente | dono (chave/orçamento) |
| P3 | Credencial dedicada de escopo mínimo do CRM (6.5) | dono do CRM |
| P4 | Ligar `OMNIRA_RETENTION_MEDIA_FROM_POLICY` e salvar 180 dias na K3G (decidido: 60 dias nas demais; ver abaixo); `MEDIA_BACKUP_RETENTION_DAYS` (90) ≥ prazo + margem; apagar análises/transcrições | dono |
| P5 | `proxy_read_timeout` ≥ 120 s **só** em `messages` e `proposals/{id}/confirm` no Nginx público (arquivo pronto: `deploy/nginx/omnira-copilot-timeouts.conf`; cadeia provada em `scripts/test-web-nginx-copilot-timeout.sh`; produção **não** foi alterada) | infra |
| R1 | Duração de áudio/vídeo só é limitada por tamanho em bytes | aceito |
| R2 | Limite de 20/min por processo (N réplicas ⇒ N×) | aceito; orçamento é o teto |
| R3 | **(corrigido no CP.09)** A conclusão do CP.08 de que o agente do Hub não podia assumir pela lista "Todas as operações" estava **errada**: `POST …/inbox/conversations/{id}/assign` é delegável com a chave `conversation.claim` (`Delegable("conversation.claim")`, reaproveita o claim do Hub: `FOR UPDATE` no atendimento). O CP.08 testou uma concessão **sem** essa chave. Provado em Go (`delegated_claim_unified_integration_test.go`) e em navegador (CJ24, CJ25); ver seção 14.3 | — |
| R4 | (resolvido) O cartão mostra o bloco `media_sweep` | — |
| R5 | (resolvido) 2 réplicas, SIGTERM e SIGKILL durante a confirmação **medidos** (seção 13.5). Resta: limite de 20/min é por processo (N×) — aceito, o orçamento em PostgreSQL é o teto | — |
| R6 | `statement_timeout` e `public.*` nas funções de 239 | LOW |

## Retenção de mídia — decisão do dono

Decidido: (a) as instalações existentes **preservam os 60 dias**; (b) o prazo é **configurável por organização**; (c) para a K3G (K3G_Solutions) **180 dias** é a referência inicial, **só por configuração explícita**; (d) **não** aplicar 180 dias a todos; (e) **retenção legal prevalece sempre**.
Implementado (migration 242): a política só vale para quem **salvou** o prazo de mídia (`media_days_explicit`); sem isso, mesmo com a chave ligada, vale 60. `GET /retention` mostra `media_sweep` (prazo efetivo e origem `legacy_60d` | `policy`); simulação e varredura usam a mesma regra.
Falha parcial banco × armazenamento provada nas três varreduras (um arquivo preso deixou de bloquear os demais). Inventário de derivados (transcrições/análises **permanecem**; nada propaga ao CRM; backups expiram à parte) e o que depende do dono: `docs/product/COPILOT-RETENTION-POLICY.md`, seção "Retenção de mídia (arquivos) — decisão do dono".

## 12. GO / NO-GO por ambiente

| Ambiente | Decisão | Condição |
|---|---|---|
| Dev local (descartável) | **GO** | já em uso pelas jornadas |
| Homologação (tenant de teste, flags ligadas só ali, dados sintéticos) | **GO condicional** | itens 1–4 da seção 9; CRM de teste; no Hub, agente lê/prepara e assume pela caixa do Hub (13.3) |
| Produção piloto interno (K3G Solutions, número de teste) | **NO-GO até P1, P2, P3 e P5** (lista única na 13.11); depois GO supervisionado (LIMITED_INTERNAL_PRODUCTION) | ordem do dono; ativação pela seção 9 |
| Produção geral / clientes reais | **NO-GO** | fora de escopo; exige gate formal |

## 13. CP.08 — fechamento (2026-12-10)

Vocabulário ADR-0036. Tudo abaixo é da branch `integ/omnira-copilot-ops-readiness`; **nada** foi enviado, mesclado na main, etiquetado, implantado ou aplicado em produção. Evidência bruta (fora do Git): `/data/cafegpt/tmp/omnira-evidence/copilot/cp08/`.

### 13.1 Preservação do RC1 e integridade da branch
- `ce9c8b02` (estado da main/RC1 de partida) **é ancestral** de `HEAD` (`git merge-base --is-ancestor`). Nenhum merge de branch antiga foi feito; as 7 remoções em relação a `ce9c8b02` são todas deliberadas e já estão no histórico da main: dois arquivos de lixo na raiz (`Empresa`, `Ltda}`), dois binários (`omnira-api`, `omnira-worker`), `docker-compose.prod.yml` (`b838e8a5`, substituído pelo compose único `0faedfc4`), `internal/platform/authn/password_handler.go` (`b1bc3974`, "a senha vive só no Keycloak") e `web/src/components/hub/CompanyFilter.tsx` (`9c3d0a05`, aposentou a caixa agregada "Todas").
- `000091_mobile_device_sessions` está presente; "device_sessions" é o nome da tabela, não de outra migration. Migrations 208–242 sem número duplicado.
- Não foi necessária nenhuma correção de divergência (nenhuma foi comprovada).

### 13.2 Revisão visual (Codex) sobre capturas reais
- Rodada 1 (`cp08/visual-report.md`, 14 capturas CP.05 + 34 dos modos do painel): **nenhum P1**; 1 P2 corrigido (o contexto não distinguia "membro do Tenant" de "delegada pelo Hub" → rótulo + 2 testes, commit `9120a377`); P3 registrados.
- Rodada 2, capturas novas da caixa unificada do Hub (CJ02, CJ21, CJ21 escrita recusada, CJ22, CJ23): relatório em `cp08/visual-report-hub.md` (o Codex não conseguiu gravar o arquivo — sistema de arquivos somente leitura para ele — e devolveu o texto, que foi salvo). **P1 apontado:** a captura da revogação (CJ23) mostrava conteúdo e "Confirmar" na aba aberta. Causa: a captura foi tirada **antes** de o painel notar a perda (a admissão é relida a cada 15 s); o servidor já recusava (nada chega ao CRM, provado). O teste agora **espera o fechamento** e fotografa o estado final: o painel e as propostas somem e a tela diz "Você não tem mais acesso a esta instância" (`cp08/final/screens/cj23-revogacao-aba-aberta.png`). Janela de até ~15 s com conteúdo antigo na tela **permanece** (risco residual, só leitura de algo que o agente já tinha visto; escrita recusada pelo servidor). **P2 abertos (não corrigidos, cosméticos):** o modo (membro × Hub) só aparece na aba Contexto, não no cabeçalho do Copiloto; o card "Falhou" não diz o motivo da recusa (a mensagem do servidor não chega ao card); grupo mostra "Empresa do grupo" genérico.
- **Telas ainda sem captura** (honesto): análise multimodal no navegador (CJ10/CJ11 provam o comportamento por API/DB, sem captura), timeline com vários eventos, navegação fonte↔mensagem↔chamado, 390×844/1024×768 do Contexto com o chamado aberto. Nada foi apresentado como mockup.

### 13.3 Workspace unificado do Hub — classificação e situação
Classificação: **A** = o Copiloto já existia no workspace de uma instância entrada como agente do Hub; **B** = a caixa do Hub (`HubInboxPage`); **C** = a lista "Todas as operações" (`/inbox?visao=todas`). A lacuna era B/C (o painel só existia em A). Resolvida **sem segundo Copiloto**: o mesmo `CopilotPanel`, com `target` (Hub + empresa do item), atrás das duas chaves do navegador (`omnira.copilot.panel` + `omnira.copilot.delegated`), do `access.keys` do servidor (`copilot.use` na concessão **e** no teto) e da admissão do servidor (status 200).
- **Executado em navegador (CP.08):** CJ21 (pergunta com fonte, consulta de chamado, aba Chamados, escrita recusada), CJ22 (grupo: sem `group.read` não existe; com `group.read` abre), CJ23 (revogação com a aba aberta fecha leitura e escrita; troca de atendimento com resposta em voo **não vaza** para o outro e volta ao original). Sessão privada do agente: o atendente da instância não a vê.
- **Achado de produto corrigido:** o painel só resolve a empresa do atendimento por `service.read`; o preset `copiloto` não o tinha, então a caixa do Hub mostrava "Empresa não selecionada" e as ferramentas de CRM ficavam sem empresa. `service.read` (chave só de leitura) entrou no preset `copiloto` (`internal/hub/provisioning/service.go`, teste `presets_test.go`). Vale só para contratos/concessões **novos**; contrato existente precisa ter `service.read` no teto e na concessão (hubctl `serving ceiling/grant --keys`).
- **Limitação achada no CP.08 — SUPERADA no CP.09 (ver 14.3):** o texto original dizia que o agente do Hub não podia assumir pela lista unificada (`assign` "não delegável"). Isso era falso: faltava a chave `conversation.claim` na concessão de teste. Com a chave, o agente assume pela lista e a escrita no CRM passa a ser autorizada (CJ24); sem assumir, a recusa continua com mensagem em linguagem simples (código `not_assigned`).
- **Política × matriz de papéis:** `copilot.use` **não** foi concedida indiscriminadamente; o preset `copiloto` continua separado e sem `group.read`/`conversation.finalize`/`conversation.transfer` (teste). Matriz da seção 3 inalterada.

### 13.4 Conexões PostgreSQL durante chamadas externas (item 4)
Implementado (pequeno e seguro) para **leituras do CRM do assistente**: `CRMBrowseService.ListShort/DetailShort` — valida a sessão, **solta a transação**, consulta o CRM, **revalida** (a sessão e o vínculo conversa↔empresa) e só então persiste curto (`internal/tickets/application/crm_browse.go`; `List/Detail` antigos preservados). RLS, commit-gate e idempotência intactos (testes `crm_browse_short_test.go`). **Medido** (`cp08-replicas` R9): pool de 2, CRM com 6 s, 2 perguntas simultâneas **sem** teto do assistente: `idle in transaction` = 0 durante o CRM, sonda de outra requisição 9–13 ms (antes: 22 057 ms), perguntas 200 em ~24 s. A **escrita** (execução da proposta confirmada) mantém 1 conexão pelo tempo do CRM, por desenho (sem framework de transações distribuídas; a transição `proposed→executing` e o resultado incerto precisam do banco); continua protegida pelo teto `OMNIRA_COPILOT_CRM_CONCURRENCY` (6.1).

### 13.5 Réplicas reais da API, SIGTERM e capacidade (item 10) — `web/e2e-copilot/cp08-replicas.spec.ts`, `scripts/e2e-replica.sh`
Duas réplicas reais (mesmo PostgreSQL), medido no commit de fechamento:
| Caso | Resultado |
|---|---|
| R1 sessão/idempotência entre réplicas | mesma pergunta (mesmo `client_request_id`) nas duas → 200/200, **mesma mensagem** |
| R2 orçamento de IA global | esgotado no banco: as **duas** recusam (503 `no_budget`) com **0** chamada ao provedor |
| R3 confirmação simultânea | 200 + 409, **1** nota no CRM (`proposed→executing` é atômico no banco) |
| R4 revogação de `copilot.use` | as duas réplicas recusam (403) |
| R5 limite de 20/min | **por processo**: 20+20 passam (40 em 1 min), 2 limitadas em cada — **não é global** e nunca deve ser apresentado como tal; o teto global é o orçamento |
| R6 SIGTERM, CRM rápido | a confirmação em voo termina (200), grava **1** nota, `done`, a réplica sai |
| R7 SIGTERM, CRM mais lento que a drenagem | a execução termina **INCERTA** (nunca "feita"), a nota chegou 1 vez, retentativa em **ambas** as réplicas = 409; **nada é repetido** |
| R8 SIGKILL no meio | fica `executing`, o cliente perde a conexão, retentativas = 409, **1** nota; vira `uncertain` preguiçosamente após ExpiresAt+10 min (nunca reexecuta) |
Achado: a drenagem HTTP do servidor é **fixa em 10 s** (`httpserver.Shutdown`), independente de `OMNIRA_GRACEFUL_SHUTDOWN`; o orquestrador precisa dar ≥ 10 s antes do SIGKILL. Capacidade (CP.06): ver 6.1/6.4.

### 13.6 Proxy (item 11)
Cadeia: cliente Gemini/CRM 15 s → ferramenta 25 s (4 por rodada, 8 por resposta, 4 iterações) → **teto de resposta 120 s** (`OMNIRA_COPILOT_ASK_TIMEOUT_SECONDS`, 10–140; `askBudget`) → proxy **150 s só** em `messages` e `proposals/{id}/confirm` → `WriteTimeout` 15 s geral e 4 min nessas duas rotas. Bloco do `web/nginx.conf` e `deploy/nginx/omnira-copilot-timeouts.conf` (para o Nginx público); `scripts/test-web-nginx-copilot-timeout.sh` prova a cadeia completa (cliente → nginx → API lenta). **O Nginx público de produção não foi alterado** (P5). Tabela em `docs/architecture/DEPLOYMENT-NGINX.md`.

### 13.7 Limites multimodais, retenção de mídia
- Limites configuráveis (padrões = anteriores): `OMNIRA_COPILOT_MEDIA_IMAGE_MB` (6), `_PDF_MB` (10), `_AUDIO_MB` (4), `_VIDEO_MB` (8), `_ANSWER_MB` (10), `_FILES_PER_ANSWER` (2, máx 8); valores inválidos recusados na subida (1–13 MB: limite do provedor). Arquivo acima do limite **continua na conversa e acessível ao agente**; o modelo recebe `anexado:false`, o motivo (`too_large`, limite de bytes ou de arquivos da resposta) e a instrução de dizer que o assistente não o leu por causa do limite e pedir ao agente que confira — nunca um erro cru.
- Retenção (seção "Retenção de mídia — decisão do dono" e `COPILOT-RETENTION-POLICY.md`): 60 dias preservados; prazo por organização; 180 dias da K3G só por configuração explícita (migration 242, `media_days_explicit`); retenção legal prevalece (reconferida sob lock no instante da exclusão); falha parcial banco↔armazenamento provada nas três varreduras (e um arquivo preso **não bloqueia mais** os demais); cartão "Retenção de dados" mostra o prazo efetivo e a origem (`media_sweep`). **Nenhuma mídia real foi apagada** (chave `OMNIRA_RETENTION_EXECUTE_ENABLED` desligada; a simulação só conta).

### 13.8 Gemini real, CRM real, WhatsApp real (itens 5, 6, 7) — PREPARADOS, NÃO EXECUTADOS (dependem do dono)
- **Gemini:** `scripts/e2e-journeys.sh --copilot --real-gemini` + `web/e2e-copilot/cp08-real-gemini.spec.ts` (jornada real no navegador com dados 100% sintéticos; modelos configuráveis; preço **informado pelo dono**, nunca inventado; teto de orçamento obrigatório; a chave só por arquivo modo 600, nunca no chat/argumento/log). O harness real foi subido e validado até a CJ00 (`cp08/real-harness-boot.log`), sem chamar o provedor.
- **K3G CRM:** procedimento da credencial mínima em 6.5 (consultas, ação manual, idempotência, reconciliação); IXC/SGP/MikWeb/HubSoft ficam no roadmap.
- **WhatsApp:** runbook `docs/ops/COPILOT-WHATSAPP-HOMOLOGATION.md` (número de teste, grupo exclusivo, participantes autorizados, WAHA de homologação, agente do tenant e do Hub, allowlist; nada enviado a cliente real).

### 13.9 Gate final (item 12)
Árvore congelada; gate no commit exato (logs em `cp08/`):
| Gate | Commit | Resultado |
|---|---|---|
| Integração Go (`scripts/test-integration.sh` sem argumentos, PostgreSQL/NATS reais, 50 pacotes) | `48bd798b` (Go idêntico ao final; os commits seguintes só mudam teste de navegador e docs) | **50 de 50 `ok`** (`gate-integration.log`). Uma rodada anterior no `fd4f6864` deu 49/50: `platformrelease/agent` (teste de temporização, pacote que não tocamos) falhou sob carga do host e passou isolado 3 vezes (`gate-platformrelease-rerun.log`); outra tentativa foi abortada por mim por `connection reset` do Postgres descartável sob carga (`gate-integration-attempt1-aborted.log`) |
| `go build ./...`, `go vet ./...` | `fd4f6864` | PASS; `gofmt` limpo nos arquivos tocados (restam arquivos de outras fatias, pré-existentes) |
| `tsc --noEmit` | `3a796f7b` | PASS |
| Vitest completo | `3a796f7b` | **146 arquivos, 1574 testes PASS** (`gate-vitest.log`) |
| Jornadas de navegador (`--copilot`, duas fases) + 9 casos de 2 réplicas | `3a796f7b` | **CJ00–CJ23 PASS** (fase com chaves ligadas + CJ20 com tudo desligado = rollback por chaves) e **R1–R9 PASS**; 5 testes ignorados por desenho (`real-gemini` e capacidade, que exigem variáveis explícitas) |
| Nginx: cadeia de timeout 120 s (`scripts/test-web-nginx-copilot-timeout.sh`) | `3a796f7b` | **PASS** (`gate-nginx.log`) |
| Migrations 237–242 up/down/up | gate de integração + roteiro do agente de retenção | PASS (242 provada em roundtrip) |
Histórico honesto: a primeira rodada completa de navegador deste fechamento falhou em CJ21/CJ23 (jornadas **escritas e nunca executadas**); as causas foram o defeito de produto do preset (13.3), duas regras do produto que o teste ignorava (escrita exige deter o atendimento; o drawer é modal) e detalhes de teste — nenhuma expectativa foi relaxada para passar (CJ21 passou a provar a **recusa** da escrita, uma propriedade de segurança). Logs de cada tentativa estão preservados em `cp08/`.
Condições 1–4 da seção 9 (ativação): 1 backup + migrations 208–242 ✔ (up/down/up provado; 242 em roundtrip); 2 deploy com todas as chaves desligadas ✔ (CJ20: `disabled` + painel legado); 3 credencial do CRM e orçamento/preço do modelo — **pendente do dono** (13.11); 4 pool/`CRM_CONCURRENCY` e Nginx ≥ 120 s — provado no stack de teste, **aplicação no Nginx público pendente (P5)**.
Codex (CP.08): `adversarial-review --base 17d4ef40` sobre o delta 17d4ef40..`3a796f7b` (leitura do CRM sem conexão, teto/proxy, limites de mídia, retenção explícita e falha parcial, preset `copiloto`, painel no Hub): **veredito approve, nenhum achado material HIGH/CRITICAL** (a revisão confirmou a revalidação de autorização e empresa depois da resposta do CRM e a reconferência da retenção legal sob lock antes de remover arquivo). Revisão visual: 13.2.

### 13.10 Riscos residuais
Gemini/CRM/WhatsApp reais não executados; limite de 20/min por processo; escrita no CRM segura 1 conexão (teto por processo); duração de áudio/vídeo limitada só por bytes; `statement_timeout` nas funções da 239 (LOW); a drenagem de 10 s é fixa; 200 arquivos permanentemente presos encheriam a janela de uma varredura (sinal no log a cada varredura); backup de mídia (`MEDIA_BACKUP_RETENTION_DAYS`=90) não cobre 180 dias da K3G e não respeita retenção legal.

### 13.11 Lista única do que depende do usuário
1. **Gemini:** arquivo com a chave (modo 600), modelo, preço por token **publicado** (≥) e teto de orçamento do teste.
2. **K3G CRM:** credencial dedicada de escopo mínimo (6.5), tenant/empresa piloto e chamado de teste.
3. **WhatsApp:** número de teste, grupo exclusivo, ≥ 2 participantes autorizados (nomes/telefones), WAHA de homologação, allowlist.
4. **Decisões:** (a) [resolvido no CP.09 — 14.3] (b) ligar `OMNIRA_RETENTION_MEDIA_FROM_POLICY` e salvar 180 dias na K3G, alinhando `MEDIA_BACKUP_RETENTION_DAYS` (≥ 210) ou aceitar a lacuna; (c) apagar ou manter análises/transcrições; (d) retenção do provedor de IA para bytes de mídia.
5. **Infra:** aplicar `deploy/nginx/omnira-copilot-timeouts.conf` no Nginx público; dar ≥ 10 s ao orquestrador antes do SIGKILL; conferir `pool_max_conns` (`CRM_CONCURRENCY` ≤ metade).
6. **Ordem** para qualquer push/merge/tag/deploy (nada foi feito).

## 14. CP.09 — experiência de produto e fechamento operacional (2026-12-10)
Branch `feat/omnira-copilot-product-experience` (base CP.08 `fdcc712e`; integrada localmente em `integ/omnira-copilot-ops-readiness` em 2026-12-10 — ver a posição Git no topo); a UI visual foi escrita pelo Codex em `feat/omnira-copilot-px-ui` e mesclada; o Claude coordenou, integrou e commitou. **Nada enviado, mesclado, etiquetado ou implantado; nenhuma chave ligada em produção; nenhum dado real.** A aprovação visual final é do responsável do produto.

### 14.1 Layout e design (itens 3 e 4)
- Workspace de 4 colunas: menu, lista, conversa flexível e **sidebar do Copiloto não modal** (recolher/expandir/redimensionar; sem escurecer nem bloquear a conversa). Em linha estreita de desktop o Copiloto começa como trilho e, ao expandir, flutua sobre a conversa **sem backdrop** (`WorkspaceShell`); no celular é gaveta (foco inicial, Esc, retorno do foco).
- Abas **Contexto | Chamados | Copiloto**; seletor único de operações no Hub; filtros unidos; cabeçalho do Copiloto com esqueleto de carga; estados vazios com orientação; cartões de proposta compactos (pílula de estado com ícone+texto; hash nunca na UI normal); eventos idênticos consecutivos agrupados `×N`.
- Blocos estruturados (chamado, lista de chamados, análise de mídia) **montados só no servidor a partir de resultado de ferramenta**, validados por esquema (`domain.ValidBlock/CleanBlocks`, ≤ 12 blocos, ≤ 16 KB, migration 244), revalidados na leitura; o modelo não escreve HTML nem blocos.
- Divergência de token a decidir pelo produto: o baseline usa acento azul `#1683FF`; o contrato visual cita "Graphite Teal" sem definir teal nos tokens. Tema global **não** foi alterado.

### 14.2 Interação simultânea (item 7) — provada no navegador (CJ21, CJ24, CJ26)
Conversar com o Copiloto aberto; fonte → mensagem; "Analisar com o Copiloto" numa mídia coloca o arquivo em foco (`focus_message_ids`, ≤ 3, validado e **recusado antes do modelo** se for de outra conversa) e só ele vai inline ao provedor (por `inspect_media`); perguntas privadas nunca vão ao WhatsApp; nada é enviado sozinho.

### 14.3 Claim do Hub pela lista unificada (item 8)
A rota `assign` **é** delegável com `conversation.claim` (corrige o CP.08, R3). Provado: Go real (`delegated_claim_unified_integration_test.go`: dois claims simultâneos, um vence/409, revogação antes/durante/depois, sem alargar grant nem backfill) e navegador (**CJ24**: assume pela lista e então confirma nota no CRM; **CJ25**: 3 rodadas de claim simultâneo agente da instância × agente do Hub, sempre `[200, 409]`, auditoria `hub.conversation.claimed` +1). Sem a chave, a escrita continua recusada com `not_assigned` ("Assuma o atendimento…").

### 14.4 Janela de revogação (item 9)
Sinal do servidor: migration 243 faz `pg_notify('omnira_hub_access')` em toda mudança de acesso; cada processo da API faz `LISTEN` (1 conexão PostgreSQL extra por réplica) e publica `event: access` em `GET /hubs/{hub}/events`; o front derruba o estado do Copiloto desse Hub (cancela chamadas, limpa caches, invalida propostas, fecha o painel). O polling de admissão (15 s) e o do Hub **continuam como contingência**.
**Medido (navegador, CJ27):** painel fecha em **289 ms** (ocioso) e **307 ms** (com pergunta ao Gemini em voo); resposta em voo não aparece e **nada é escrito no CRM**. **Duas réplicas (CJ28, `cp09-replicas.spec.ts`):** revogação na A, anúncio no fluxo da B em **263 ms** (ocioso) e **268 ms** (operação externa em voo); a B recusa o agente (404); a pergunta em voo na B termina em **404** (antes da correção terminava em 500: `ErrServeDenied` não era mapeado) e não grava no CRM. Medidas sob carga de host ~7 e com simuladores: são ordens de grandeza, não garantia. **Não** se afirma eliminação absoluta da janela: um pedido já em execução no CRM no instante da revogação termina o que o servidor já autorizou; o resultado fica registrado e nada novo é iniciado.

### 14.5 Estados de falha distinguidos (item 10)
Conjunto fechado `FailureCodes` guardado na coluna `error` (`"[code] texto"`, sem migration) e exposto como `error_code`: `not_permitted`, `not_assigned`, `ticket_not_active`, `ticket_not_found`, `company_mismatch`, `crm_unavailable`, `crm_rejected`, `invalid`, `uncertain`, `failed`; mais `media_disabled` (422) e proposta expirada. Resultado incerto **nunca** repete sozinho. O painel traduz tudo em português simples; hash/códigos só em diagnóstico autorizado. 404 ao assumir um atendimento ainda sincronizando mostra "ainda está sendo sincronizado…".

### 14.6 Multimodal no Hub (item 11)
Lacuna identificada: **front** (faltava o gesto de apontar o arquivo no Hub) + contrato (`focus_message_ids`). Auth, backend de mídia e testes já existiam (`inspect_media`). Reuso total: autorização, limites, orçamento e recusas inalterados; `attach_message_ids` segue recusado. Em navegador: CJ10 (imagem autorizada), CJ11 (outra conversa/quarentena/infectado recusados, nenhum byte sai), CJ26 (apontar no Hub; só o arquivo em foco vai ao provedor), CJ23 (troca de atendimento em voo não vaza) e a recusa por revogação (CJ17/CJ27). **Não** foram reexecutados em navegador neste ciclo áudio, documento e vídeo (cobertos pelos testes Go/unidade de limites do CP.08, seção 13.7) nem o isolamento multi-tenant específico da mídia (RLS provada nos testes de integração, não em jornada). Modelo configurável; só dados sintéticos.

### 14.7 Retenção e backup (item 12) — `docs/product/COPILOT-RETENTION-POLICY.md`
**Política-alvo aprovada (nada ativado em produção, nenhuma mídia real apagada):** 60 dias nas instalações existentes · 180 dias na K3G, **só por configuração explícita** · 210 dias para o backup de mídia da K3G (180 + 30 de margem) · backup do banco com política **independente** (não é afetado por nenhuma dessas) · transcrições e análises multimodais ficam conforme a política do contexto autorizado (sobrevivem à purga do arquivo: `TestDerivedAnalysisSurvivesTheFilePurge`, PG real) · **retenção legal prevalece sobre qualquer exclusão automática**.

**`MEDIA_BACKUP_RETENTION_DAYS` é GLOBAL** (um número para todos os tenants). Impacto de subi-lo para 210: as cópias de **todos** os tenants passariam a ficar 210 dias no backup — 150 dias além dos 60 da política deles (contradiz a política e a LGPD de minimização) e ~2,3× o armazenamento do backup de hoje (90 dias). Medição neste host (somente leitura): `/opt/omnira-media/clean` = 2,9 MB, 30 arquivos, 3 tenants — armazenamento irrelevante hoje; o risco é de **política**, não de espaço. **Correção:** `MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT="<uuid-K3G>:210"` (novo; mínimo 35 dias por entrada; os demais seguem o global). Recomendação: global = 90 (ou 60 quando a origem de todos for 60) e **só a K3G em 210** pela variável por tenant.

**Legal hold × poda do backup — correção definitiva da janela (HIGH do Codex, 2 rodadas):**
- A poda toma, por tenant (ordem fixa, sem deadlock), o **mesmo** `pg_advisory_lock` que o apagamento da aplicação e o trigger `BEFORE INSERT` de `retention_legal_holds` (migration 239) tomam. Um hold ou **já está commitado e entra na lista**, ou **espera** a poda terminar. A lista de arquivos retidos é lida **dentro** do lock.
- `held-media-paths.sql` agora lista também arquivos **cuja origem já foi purgada** (a linha `message_media` sobrevive): um hold criado **depois** da purga protege a cópia que só o backup tem (antes não protegia). O arquivo é recuperável bit a bit (sha256 no teste).
- Falha ao consultar/travar, lock não obtido em `BACKUP_LOCK_TIMEOUT_SECONDS` (60), banco ausente ⇒ **nada é podado**. Sessão do lock morta no meio ⇒ a poda **aborta** (o servidor é consultado antes de **cada** remoção, um arquivo por vez, inclusive no rclone) e sai com código 3. Falha parcial de remoção ⇒ relatada (`FAILED to remove`) e código 3. `HELD_PATHS_FILE` (lista estática, sem lock) é **recusado** fora de `BACKUP_TEST_MODE=1`.
- Se a evidência já não existe em nenhum armazenamento, o relatório diz `NO copy in any store` — **não** se afirma retenção efetiva.
- Prova: `scripts/test-backup-media-hold-pg.sh` (PG 16 real, migrations de produção, rclone crypt real) **43/43** — hold durante a cópia; transação de hold aberta ao começar a poda (a poda espera ≥ 3 s); hold chegando durante a poda (espera); hold depois da purga da origem + recuperação; falha de consulta; timeout de lock; falha parcial; retenção por tenant; nuvem; **sessão do lock morta com 5 candidatos**; recusa da lista estática. Contra o script antigo reprova 17 verificações; sem `lock_verify` o cenário 9 reprova (mutação). `scripts/test-backup-media.sh` 67/67 (inclui poda desligada por padrão); `held_media_paths_integration_test.go` (PG real) PASS.
- **Resíduo, não eliminado, e NÃO aceito pelo dono:** entre a resposta do servidor e o `unlink`/`rclone delete` do **único** arquivo em curso (milissegundos), uma morte do backend **nesse instante** somada a um hold commitado **nesse instante** perderia essa cópia. Nenhum lock de sessão fecha isso contra um disco/nuvem externos sem um estado durável de poda no banco (migration + trigger + lease — mudança desproporcional, **não feita**). A 2ª rodada do Codex apontou exatamente isto como HIGH; foi reduzido (um arquivo por vez, verificação imediata) mas **não zerado**.
- **Decisão do dono (2026-12-10) e configuração temporária em vigor no código desta branch:** como a proteção **integral** não pode ser garantida com os mecanismos existentes, **a poda do backup de mídia vem DESABILITADA POR PADRÃO**: `MEDIA_BACKUP_PRUNE` precisa ser exatamente `on` para qualquer remoção (qualquer outro valor, inclusive ausente ou `yes`, = desligado). Com ela desligada: as mídias (origem e cópias) são **preservadas**, o backup operacional **continua** (cópia incremental, verificação por checksum, nuvem cifrada, marcadores de `backup-media-check.sh`), o `legal hold` segue relatando referências sem cópia, e **o crescimento é monitorado**: cada execução acrescenta uma linha em `$STATE_DIR/storage-growth.tsv` (data, arquivos na origem, arquivos e bytes no disco externo, arquivos e bytes na nuvem) e loga `media backup storage: …`, com **aviso** quando o disco externo passa de 85 %. **Não declaro proteção integral do legal hold no backup.** A serialização acima continua no código (e vale se o dono ligar `MEDIA_BACKUP_PRUNE=on` conscientemente), mas o estado oficial é: *proteção integral NÃO garantida; poda desligada*.
- **Consequência para a retenção 60/180/210:** com a poda desligada o backup **não aplica** a retenção (cresce sem apagar) até haver decisão; isso é o contrário do risco de perder evidência, e é reversível. O que está em produção hoje é o script **antigo** (nada foi implantado): a troca só ocorre no deploy desta branch.
- **Não bloqueia a homologação sintética do Copiloto** (que não depende da poda do backup).

### 14.8 Provedor de IA (item 13) — `docs/product/COPILOT-GEMINI-PROVIDER.md`
O OMNIRA envia mídia **sempre inline** (nunca Files API); só pago; sem cache explícito, grounding nem `store`; 55 dias de log de abuso no provedor; sem residência garantida na API Developer; Vertex AI regional é o caminho para ZDR/DPA/UE-BR. Pontos `[NAO CONFIRMADO]` listados no documento.

### 14.9 Capacidade e dimensionamento de conexões (item 14)
Ganhos do CP.08 mantidos (leituras do CRM do assistente soltam a conexão; R9: `idle in transaction` = 0 durante o CRM). Escrita no CRM segura 1 conexão por design. Limites **por processo**: 20 perguntas/min por pessoa (N réplicas ⇒ N×; o orçamento em PostgreSQL é o teto) e drenagem HTTP de 10 s fixa.

**Dimensionamento correto (substitui `réplicas × (pool + 1)` e "≥ 2× CRM_CONCURRENCY + 1" das versões anteriores — `pool_max_conns` NÃO é capacidade total do servidor):**
- `pool_max_conns` na URL é **por processo** (cada api, cada worker). Padrão da api: `max(4, NumCPU)`; o worker força **≥ 24** (`apps/worker/cmd/omnira-worker/main.go`).
- **Fora do pool**, uma conexão dedicada por processo: `LISTEN omnira_hub_access` em cada **api** (`pgx.ConnectConfig`, `accesssignal.go`) e `LISTEN` da ponte de realtime em cada **worker** (`realtime/bridge.go`). Elas **somam ao** `max_connections`, não ao pool.
- Dentro de um processo da api: `OMNIRA_COPILOT_CRM_CONCURRENCY` (chamadas simultâneas ao CRM) ≤ metade do `pool_max_conns` desse processo; a escrita no CRM segura +1 conexão por confirmação em voo.
- Total no PostgreSQL: `Σ_api (pool_api + 1) + Σ_worker (pool_worker + 1) + outros serviços (Keycloak, migrate, jobs, ferramentas) + reserva administrativa` **≤ `max_connections − superuser_reserved_connections`**. Exemplo (piloto, valores a conferir no host): 2 api × (8 + 1) + 1 worker × (24 + 1) = 43 + Keycloak/outros + reserva (~10) ⇒ `max_connections` ≥ ~100 (o padrão do PostgreSQL já cobre; o que não cobre é subir `pool_max_conns` "para a capacidade do servidor").
- **Proxy:** usar a configuração testada de **150 s** só nas duas rotas do Copiloto (`deploy/nginx/omnira-copilot-timeouts.conf`; o container `web` já a traz — `scripts/test-web-nginx-copilot-timeout.sh`); os limites do backend (resposta ≤ 120 s, escrita 4 min) e dos clientes externos (CRM/Gemini) **não** mudam; o proxy é sempre o último a desistir.
- **Orquestrador:** a api drena HTTP por 10 s e aceita até `OMNIRA_GRACEFUL_SHUTDOWN` (30 s) no total. O compose agora tem `stop_grace_period: 45s` em `api` e `worker` (era o padrão de 10 s do Docker, que daria SIGKILL no instante em que a drenagem termina). Regra: `stop_grace_period` > `OMNIRA_GRACEFUL_SHUTDOWN` + margem. **Não aplicado em produção** (só vale no próximo deploy).

### 14.10 Evidência visual (item 15) — Codex, capturas reais
`omnira-evidence/copilot/cp09/` (`captures-run/captures/<viewport>/NN-nome.png`): 1280×720, 1440×900, 1920×1080 e 390×844; Workspace do Tenant e do Hub, Copiloto aberto/recolhido/expandido, Contexto, lista e linha do tempo de chamados, resposta estruturada com fontes, proposta e concluída, falha ("assuma o atendimento"), análise multimodal, fonte→mensagem, grupo (`hub-grupo`, só quando o CJ04 cria o grupo na mesma rodada — ver `captures-final/`) e revogação. **Correção:** a galeria `captures-teal/` (filtro `CJ00|CAP`) **não** continha grupo; a rodada `captures-final/` (jornadas completas) sim. Stack real, dados **sintéticos realistas** (sem códigos de jornada na UI), simuladores de Gemini/CRM/WhatsApp. Antes/depois: `run1/screens/` (fase 1, CP.09 início) × `captures-run/` (fase 2). Nenhum mockup.

### 14.11 Gates e GO/NO-GO (CP.09)
| Gate | Commit | Resultado |
|---|---|---|
| `go build ./...`, `go vet ./...` | `4c32e103` | PASS (`gofmt` aponta só 2 arquivos pré-existentes fora do delta) |
| Unitários Go dos pacotes tocados (copilot, hub, media, tenancy, tickets, retention) | `4c32e103` | PASS |
| Integração Go, `scripts/test-integration.sh` sem argumentos (PostgreSQL/NATS reais; migrations 243/244 up/down/up incluídas) | `4c32e103` | **50 de 50 `ok`** (`cp09/gates/integration.log`) |
| `tsc --noEmit` | `4c32e103` | PASS |
| Vitest completo | `e5ec5122` (UI do Codex integrada; depois só mudou teste/doc/script) | **150 arquivos, 1581 testes PASS** |
| Jornadas de navegador `--copilot` (duas fases) + R1–R9 de 2 réplicas + CJ28 | `e5ec5122` (Go e web idênticos aos de `4c32e103`; depois só mudaram `scripts/backup-omnira-media.sh`, specs de captura e docs) | **CJ00–CJ28 PASS, CJ20 (rollback por chaves) PASS, R1–R9 PASS** (`cp09/final/`); 5 ignorados por desenho (`real-gemini`/capacidade) |
| Backup de mídia (`scripts/test-backup-media.sh`) | `49812c60` | **59/59** |
| Legal hold × poda em PG real (`scripts/test-backup-media-hold-pg.sh`) | `49812c60` | **40/40** (reprova 17 contra o script antigo) |
| `held_media_paths_integration_test.go` (PG real) | `5fdd7d47` | PASS |
| Tema Graphite Teal: `tsc --noEmit` e Vitest completo (Codex) | `7a4a2762` (merge) | PASS; 150 arquivos, 1581 testes (no worktree do Codex; `tsc` repetido após o merge) |
| Capturas reais 4 viewports | `4c32e103` | 4/4 PASS (`cp09/captures/`) |
Histórico honesto: a primeira rodada completa teve 3 falhas **no meu spec de capturas** (passes sucessivos na mesma stack acumulam estado: atendimento preso ao agente do Hub, texto de proposta idempotente, `getByText().first()` acerta item oculto no celular); corrigidas no spec — nenhuma expectativa de produto foi relaxada. CJ21/CJ23 do CP.08 e a lacuna de claim foram corrigidos por provas, não por afrouxamento.
Codex independente (CP.09): `adversarial-review --base fdcc712e` → 1 **HIGH** (backup × legal hold) — a primeira correção (reler a lista) **foi rejeitada pelo dono como garantia definitiva**; substituída pela serialização com o lock de retenção (14.7). Revisão do Codex restrita a essa correção, 2 rodadas: rodada 1 = 1 HIGH (sessão do lock pode morrer após a checagem) + 1 medium (lista estática) → corrigidos e testados; rodada 2 (confirmatória) = 1 HIGH remanescente (janela entre a consulta ao servidor e a remoção do arquivo em curso) → **reduzida ao mínimo e aceita como limite documentado** (14.7), **não eliminada**. O veredito do Codex continua *needs-attention* por esse resíduo; ver a decisão (d) em 14.12. A revisão visual do Codex foi a implementação da fase 2 sobre capturas reais; a aprovação visual final é do responsável do produto.

**GO/NO-GO (CP.09):** *GO* para homologação interna controlada **com todas as chaves desligadas** e para continuar a validação do responsável do produto sobre as capturas. **NO-GO** para ligar em produção enquanto estiverem pendentes: Gemini real, CRM real e WhatsApp real (13.11), aplicação do `proxy_read_timeout` ≥ 120 s no Nginx público (P5) e decisões do dono abaixo. Nenhuma alteração em produção, nenhuma mídia real apagada, nenhum push/merge/tag/deploy.

**Gate final no tip `b93ef6b2` (2026-12-10, evidência em `omnira-evidence/copilot/cp09/gates-final/`, `summary.txt` + um log por etapa):**
| Etapa | Resultado |
|---|---|
| `go build ./...`, `go vet ./...`, `tsc --noEmit` | PASS |
| Vitest completo | **1581/1581 PASS** |
| Integração Go (`scripts/test-integration.sh`, PG/NATS reais, migrations 243/244) | **50 de 50 `ok`** (~43 min) |
| Backup: `test-backup-media.sh` 59/59 + `test-backup-media-hold-pg.sh` 40/40 | PASS |
| Jornadas `--copilot` (fase 1 chaves ligadas + fase 2 rollback por chaves) | PASS |
| Réplicas: CJ00 + R1–R9 + CJ28 (`--keep --no-rollback`) | sequência completa, **3 execuções: 1ª 10/11 (R9 falhou), 2ª (stack nova) 11/11, 3ª (suíte inteira, `rerun2/`) R9 falhou de novo** — **R9 falhou em 2 de 3 sequências completas**; **isolado passou 3 de 3** (2× na stack da 1ª execução e 1× em `rerun3/`). Intermitente, causa **NÃO comprovada**; evidência em 14.16 |
| Jornadas completas repetidas (`captures-final/`, `rerun2/`) | `captures-final`: 31 passaram, **CJ27 falhou** (cenário `idle`: o painel fechou em 14 864 ms, pelo polling de 15 s e não pelo sinal do servidor de ~0,3 s; esperado < 12 s); `rerun2`: **CJ27 passou**. CJ27 = **1 falha em 3 execuções**, intermitente, causa **NÃO comprovada** (14.16) |
| Unitários Go (`./internal/... ./apps/...`) | **NÃO integralmente aprovado:** 1 falha em `internal/platformrelease/agent` `TestLockAcrossTwoProcesses` (`ledger_test.go:151`: "processo B deveria ser recusado enquanto A detém o lock válido, veio <nil>"); falha **intermitente, causa definitiva NÃO comprovada** (o host tinha carga alta, mas isso não foi provado como causa); pacote **não tocado** por esta branch; reexecuções preservadas: teste isolado e pacote inteiro passaram; demais pacotes `ok`. Módulo de atualização **não alterado** |
**R9 — ocorrência intermitente, causa NÃO comprovada.** Hipótese (apenas hipótese, não diagnóstico): resíduo do R8 (processo morto por SIGKILL no meio da confirmação) com sessão ainda no PostgreSQL quando o R9 contou `idle in transaction`. A expectativa **não foi relaxada**. Evidência a coletar se voltar (sem infraestrutura nova, só `pg_stat_activity` e os logs que já existem): ver 14.16. Se ficar comprovado que a leitura externa do CRM mantém uma transação aberta indevidamente, **corrigir antes da liberação para produção**; a ocorrência isolada não bloqueia a integração local. Simuladores: Gemini/CRM/WhatsApp/clamd; fornecedores reais: nenhum.

### 14.16 Ocorrências intermitentes: R9 e CJ27 — o que se sabe e como coletar a evidência (sem infraestrutura nova)
**Regra:** causa **não comprovada** em ambas; hipóteses são hipóteses; a expectativa dos testes **não foi relaxada**; nenhuma refatoração. Se ficar comprovado que a leitura externa do CRM mantém transação aberta indevidamente, **corrigir antes da liberação para produção**. Não bloqueia a integração local nem a homologação sintética.

**R9 — 2ª ocorrência, com diagnóstico (`rerun2/cp08-replicas.json`, `r9.during.sessions`):** a única sessão `idle in transaction` era o `pid 669`: **backend com 196,7 s** (conexão antiga do pool de um processo da pilha principal, **não** da réplica do R9, criada segundos antes, **nem** do processo morto no R8), `state_age` 2,5 s, `wait_event ClientRead` (o servidor esperava o cliente com a transação aberta) e **última instrução `SELECT ciphertext FROM channel_credentials WHERE id = $1`**, o `Resolve` do `PostgresCredentialStore` (`internal/channels/adapters/postgres.go:66`), que usa a transação do contexto quando existe. Pouco antes (`residue_before`) esse mesmo `pid` executava `UPDATE auth_sessions` (tráfego normal de sessão). O R9 atrasa o **simulador de CRM global** em 6 s (`/crm/mode`), então qualquer processo da pilha que chame o CRM nesse intervalo também fica lento.
**Hipóteses (nenhuma provada):** (a) algum caminho de fundo da pilha principal (worker ou api) resolve a credencial **dentro de uma transação** e chama o CRM/provedor antes de fechá-la (defeito de produto, classe 6.1/13.4); (b) artefato do teste: a contagem é de **todas** as sessões `omnira_app` do banco, não só da réplica sob teste; (c) resíduo do R8 (confirmação morta por SIGKILL) reconciliado em segundo plano. **Não foi possível dizer se o `pid 669` é da api ou do worker:** a conexão chega ao PostgreSQL pelo `docker-proxy` (`ss` mostra o socket sem dono).

**Coleta já embutida (reuso de `pg_stat_activity`; só teste/harness, nenhum código de produto):** o R9 grava, antes da carga e no instante da contagem, para cada sessão não ociosa: `pid`, `application_name`, `state`, idade da transação, idade do estado, idade do backend, `wait_event`, `client_port` e os 160 primeiros caracteres da consulta; a mensagem de falha do `expect` os imprime; R6/R8 gravam `signal` e `signal_at` (correlação com SIGTERM/SIGKILL). O harness (`scripts/e2e-journeys.sh`) marca as conexões com `application_name` = `omnira-api` / `omnira-worker` (réplicas herdam; a do R9 usa `replica-r9`), o que responde "qual processo" na próxima ocorrência (validado em `rerun3/`: `omnira-api` 12 conexões, `omnira-worker` 6). **Estado do pool:** o OMNIRA não expõe estatísticas do `pgxpool` hoje; o mais próximo é a contagem por `application_name`. Nenhuma métrica foi adicionada.
**Se voltar:** ler `r9.during.sessions` (processo = `application_name`; operação = `query`; origem e duração = `xact_age`/`state_age`; correlação = `signal_at` de R6/R8 em `cp08-replicas.json`). Se o dono for `omnira-worker`/`omnira-api` com a leitura de credencial, ler o código desse processo naquele ponto (quem chama `Resolve` dentro de transação/UnitOfWork com chamada externa) e **só então** corrigir.

**CJ27 (`captures-final/`):** o cenário `idle` mediu 14 864 ms (esperado < 12 000 ms): o painel só fechou no polling de 15 s, ou seja, **o sinal `pg_notify`→`event: access` não chegou a tempo nessa execução**. A autorização no servidor não depende do painel (14.4: a réplica recusa o agente), então o efeito é de **UX** (até 15 s), não de segurança, mas é um desvio da promessa de ≈ 0,3 s. Causa **não comprovada** (candidatos: conexão `LISTEN` ainda se (re)estabelecendo quando a revogação foi emitida; fluxo SSE reconectando; host sob carga com testes de backup em paralelo). 1 falha em 3 execuções. Coleta: `revocation-timings.json` (já existente) e o `api.log` do processo que atende o stream. Sem mudança de código.

### 14.12 Lista única do que depende do usuário (substitui 13.11 onde divergir)
Ver a lista consolidada e atualizada em 14.15 (fechamento da aceitação final). Itens de infra: Nginx público com `omnira-copilot-timeouts.conf` (150 s) e `stop_grace_period` do compose (14.9) — **não aplicados em produção**.

### 14.13 Aceitação final e homologação (2026-12-10) — o que existe, o que falta
**Identidade visual (Graphite Teal).** Tokens consolidados pelo Codex em `web/src/design/tokens.css`/`tailwind.config.js` (Graphite `#20383E`, Primary Teal `#167E7A`, Hover `#106661`, Soft `#E0F1EF`, Canvas `#F4F7F7`, Surface `#FFFFFF`, Texto `#23343D`/`#60747D`, Borda `#DCE5E5`); cores semânticas, de canal, gráficos, foco, logo e favicon **preservados**; `--tenant-accent` continua derivando do primário (override por tenant intacto). Contraste WCAG 2.1 calculado: texto primário 12,88:1 sobre a superfície; secundário 4,89:1; branco sobre Teal 4,88:1 / Hover 6,78:1; status AA (5,2–5,6:1). **Limitação registrada:** Teal sobre Teal Soft dá 4,19:1 (< AA) — por isso o texto de ação usa o Hover (5,81:1); a borda sutil (1,28:1) é decorativa e a borda forte (3,01:1) serve de indicador único. Status: **Implementado + Testado (tsc, Vitest 1581)**; **Aprovado visualmente: NÃO** (do responsável do produto).

**Execuções reais anteriores × homologação completa (não confundir).** Preservado como evidência histórica, nos documentos próprios: IA da plataforma com Gemini real em produção (`gemini-3.5-flash-lite`, desde 2026-10-07), Gemini real em testes de integração e na 1ª execução do copiloto de grupo (ADR-0060); K3G CRM real em homologações anteriores (`docs/ops/K3G-CRM-HOMOLOGATION.md`; origem da credencial usada **desconhecida**); WAHA real na homologação de grupos (`docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`). **Nenhuma** dessas exercitou o Copiloto de ponta a ponta com os três fornecedores reais, no navegador, com credencial de escopo mínimo — isso é a homologação completa, **ainda não feita**.

**Roteiro de navegador com o K3G CRM (credencial dedicada de escopo mínimo, empresa e chamado de teste):** consultas (empresa, contatos, chamados) · lista e timeline do chamado · follow-up/nota · anexos (enviar e conferir no CRM) · confirmação explícita antes de qualquer escrita e proposta idempotente · "Conferir no CRM" (reconciliação) · atendimento delegado do Hub (claim → responder → revogar) — cada passo com captura e `evidence.sh`. Detalhe operacional: `docs/ops/K3G-CRM-HOMOLOGATION.md` e `docs/ops/COPILOT-WHATSAPP-HOMOLOGATION.md`. **Nenhum conector IXC/SGP/MikWeb/HubSoft foi implementado.**

**Roteiro WhatsApp real (ambiente `omnira-hml`, nunca produção):** número de teste autorizado, **grupo exclusivo**, ≥ 2 participantes de teste, WAHA de homologação, `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST` só com o grupo e os 2 números; atendimento privado e em grupo; texto, **áudio, imagem, documento e vídeo suportado**; análise multimodal no Workspace do Tenant e no do Hub; sem cliente real. Passos W1…: `docs/ops/COPILOT-WHATSAPP-HOMOLOGATION.md`.

**Gates desta etapa:** os já executados foram preservados (14.11); nesta etapa rodaram, no commit `49812c60`: backup 59/59, hold em PG real 40/40, teste Go da lista, `tsc` após o merge do tema; capturas regeneradas (14.10). **Gate completo no tip `b93ef6b2`: executado (tabela em 14.11, "Gate final"); o tip de integração = esse + commits só de documentação/memória.** Ignorados por desenho: jornadas `real-gemini` e de capacidade. Simuladores: Gemini, CRM, WhatsApp, clamd nas jornadas. Fornecedores reais: nenhum nesta etapa.

### 14.14 Integração local (EXECUTADA em 2026-12-10, a pedido do dono) e publicação (NÃO executada: precisa de ordem explícita)
**Executado (somente local):** `git merge --ff-only feat/omnira-copilot-product-experience` em `integ/omnira-copilot-ops-readiness` (worktree `wt-copilot-ops`). Verificações antes: (1) ancestralidade — `fdcc712e` é ancestral do tip; (2) árvore limpa nos dois worktrees; (3) nenhum trabalho concorrente na branch (nenhuma outra branch contém o tip da integradora sem estar na feature; só sobraram processos órfãos de stacks descartáveis antigas e brokers ociosos do Codex); (4) integridade — `git fsck --connectivity-only` sem erro e 0 objetos ausentes nos 35 commits; (5) **código testado = candidato:** `git diff b93ef6b2 4732c812` **vazio** em `internal/ apps/ cmd/ migrations/ web/src/`; o que mudou depois do gate completo: `scripts/backup-omnira-media.sh` (poda desligada por padrão, monitoramento de crescimento), `scripts/e2e-journeys.sh` e `web/e2e-copilot/cp08-replicas.spec.ts` (só diagnóstico/`application_name`), `scripts/test-backup-media*.sh` e documentação — cada um com teste direcionado (backup 67/67 e 43/43; `tsc`; R9/CJ00 reexecutados) e **sem novo gate abrangente**, conforme a orientação do dono (nenhuma alteração de Go nem de `web/src`). A branch original foi preservada. `main` continua em `950514ce`; nenhuma tag; nada enviado.
**Não executado (precisa de ordem explícita):** (a) merge na main; (b) push/tag; (c) deploy (receita em memória `deploy-recipe-destination-host`: build de worktree limpo, `docker save/load`, migrations 237–244 antes do binário); (d) aplicar `omnira-copilot-timeouts.conf` no Nginx público e `stop_grace_period`; (e) ligar chaves — que **continuam desligadas**. Rollback: seção 10 + `COPILOT-RELEASE-CANDIDATE.md` §4.
**Novo gate abrangente** só se houver mudança relevante de código ou composição diferente no candidato efetivo (não por fast-forward sem alteração).

### 14.15 Lista única: credenciais, participantes, decisões e bloqueios externos
**Credenciais / insumos (nunca pelo chat; arquivos em `/data/cafegpt/omnira-hml/`, modo 600 — `COPILOT-RELEASE-CANDIDATE.md` §7):**
1. **Gemini:** arquivo modo 600 com a chave de um projeto **pago**; ID do modelo (recomendado `gemini-3.5-flash-lite`); **autorização do teto de US$ 10** (`COPILOT-GEMINI-PROVIDER.md` §6). Dados 100 % sintéticos.
2. **K3G CRM:** token dedicado de escopo mínimo (6.5 / `K3G-CRM-HOMOLOGATION.md` §1), uma empresa de teste, um contato e um chamado de teste.
3. **WhatsApp:** número de teste autorizado, grupo exclusivo, ≥ 2 participantes de teste (nomes/números), WAHA de homologação pareado, janela de ~1 h.
4. **UUID do tenant K3G** para `MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT="<uuid>:210"` (só quando a poda do backup for religada; hoje desligada).

**Decisões do dono:** já respondidas e **não** repetidas: retenção 60/180/210; **legal hold × backup: resíduo NÃO aceito ⇒ poda do backup desligada por padrão (14.7)**; R9/CJ27: registrar como intermitentes, sem refatoração (14.16); sem CP.10. **Ainda dependem de você:** (a) **aprovação visual** das capturas Graphite Teal (`captures-final/galeria/`); (b) escolha do modelo Gemini (recomendado `gemini-3.5-flash-lite`); (c) retenção do provedor para bytes de mídia (inline + chave paga × Vertex regional — `COPILOT-GEMINI-PROVIDER.md` §5); (d) só se quiser **religar a retenção do backup**: pedir o estado durável de poda no banco (migration + trigger + lease) antes de `MEDIA_BACKUP_PRUNE=on`.

**Bloqueios externos que restam:** Gemini real, CRM real e WhatsApp real (dependem dos itens 1–3); `proxy_read_timeout`/150 s no Nginx público e `stop_grace_period` aplicados no deploy; ordem explícita para push/merge/tag/deploy.

## 15. Homologação operacional (início em 2026-12-10)

Base: `integ/omnira-copilot-ops-readiness` (`2daec32d`) + o commit de correção do R9 abaixo. Nada foi enviado (push), mesclado na main, marcado (tag) ou implantado em produção.

### 15.1 Ambiente `omnira-hml` — o que existe e por quê há dois

| Ambiente | Para quê | Estado |
|---|---|---|
| **hml SIMULADO** (stack mantida do harness, `OMNIRA_ENV=test`) | uso do produto agora: Tenant, Hub, atendimento privado e de grupo, Copiloto, contexto de empresa, chamados, identidade Graphite Teal, dados e provedores **sintéticos** | NO AR (stack `jrn-4173414`, só loopback) |
| **hml REAL** (`scripts/homologation/up.sh`, `OMNIRA_ENV=staging`, `*.test`, MFA enforce) | integrações reais (K3G CRM, WAHA, Gemini) | NÃO subido: só faz sentido com as credenciais; sobe da mesma infraestrutura existente quando elas chegarem |

Por que dois: em `staging` a rede de conectores do CRM é estrita (https, endereço público, portas 443/8443) e a URL base do Gemini só pode ser trocada com `OMNIRA_ENV=test`. Logo, **provedor simulado não roda em `staging`** sem afrouxar a política que protege o ambiente real. Em vez disso o simulado usa o mecanismo que já existe (harness de jornadas, `scripts/e2e-journeys.sh --copilot --keep`), sem novo instalador, sem alterar produção.

Identificação dos simulados: WAHA/WhatsApp, CRM K3G (`127.0.0.1:8443`), Gemini e clamd são `web/e2e-journeys/fake-providers.mjs`; nenhum chamado sai para a internet. Flags `OMNIRA_COPILOT_*` ligadas só nessa stack; a IA externa real continua desligada (`OMNIRA_AI_ENABLED` aponta para o simulado).

Acesso: arquivo `/data/cafegpt/omnira-hml/lab-sim/access.txt` (permissão 600, fora do repositório) com endereços, comando de túnel SSH e os 7 usuários sintéticos. O login é SSO (Keycloak da stack): o navegador precisa alcançar **as duas portas** (web e SSO) no mesmo número local e remoto. Nenhuma senha é enviada por chat.

Ciclo de vida: a stack vive enquanto os processos/containers `jrn-4173414-*` e `/data/cafegpt/tmp/tmp.BHS4G6lg65` existirem; é descartável (reinício do servidor a derruba). Recriar: `scripts/e2e-journeys.sh --copilot --keep --no-scripts --no-rollback -g 'CJ00|CJ04|CAP00'` e gerar de novo o `access.txt`. Parar: o comando que o próprio harness imprime (`docker rm -fv … ; docker network rm …`).

Dados semeados (verificado no banco): 2 tenants, 3 conversas (privada com cliente e chamado, grupo com participantes), 7 mensagens, CRM simulado com empresa e chamado ligados à conversa, Hub com contrato e grants.

### 15.2 R9 — conexão `idle in transaction` com `SELECT ciphertext FROM channel_credentials`

**Defeito de produto confirmado (não é do CRM em si, nem do teste).** `PostgresCredentialStore.Resolve` roda na transação da requisição quando o contexto a carrega. Várias rotas HTTP resolvem a credencial **e em seguida esperam o CRM (timeout de 15 s) com a transação ainda aberta**: a sessão fica `idle in transaction` e uma conexão do pool fica presa. O R9 capturou exatamente isso (`rerun2`: pid de conexão do processo principal, 2,5 s de transação, `ClientRead`, último comando `SELECT ciphertext FROM channel_credentials WHERE id = $1`). A conexão era da API principal (a que as páginas abertas pelo navegador usam), não da réplica sob teste, e o `application_name` só foi adicionado depois dessa captura (`4732c812`, apenas no harness) — por isso aquela amostra veio sem nome. A rota exata daquela captura é HIPÓTESE; o mecanismo é leitura de código.

Rotas que mantêm a transação durante a chamada externa (leitura de código; o processo é a API, exceto onde indicado):

| Rota / caminho | Observação |
|---|---|
| `GET /crm/companies` | **CORRIGIDA** neste ciclo (`ReleaseSession` logo depois do `Resolve`; nada mais toca o banco depois) |
| `POST /ticket/refresh`, criação de chamado externo, reconciliação, nota/follow-up, classificação do contato, diretório de grupos | **NÃO alteradas**: gravam depois da chamada externa ou precisam de reestruturação (marcar tentativa antes do CRM, nova sessão curta para gravar). Mitigação até o piloto: lista abaixo |
| `GET /crm/context`, `/crm/tickets`, `/crm/tickets/{id}` (HTTP) | seguem na transação da requisição **por desenho do CP.08** (o Copiloto usa sessões curtas; a tela não) |
| `TestConnection` (ERP/Meta) | sonda HTTP depois do `Resolve` |
| Worker: `StatusPoller` (5 min, atrás de flag), entrega de saída (envio dentro da transação que trava o outbound) | decisão de desenho; Meta resolve credencial dentro dela |
| Copiloto (`ListShort`/`DetailShort`), fetcher de mídia, segredos do webhook Meta, LISTEN do Hub e do bridge | **não** seguram transação durante chamada externa |

Efeito prático: cada requisição presa ao CRM lento ocupa uma conexão (pool por processo) por até 15 s. Com CRM saudável é invisível; com CRM lento e muitas telas abertas esgota o pool. **Mitigação antes do piloto (sem código novo):** monitorar `pg_stat_activity` (`state='idle in transaction'`, agora com `application_name` `omnira-api`/`omnira-worker`) e o tamanho do pool (§14.9); decidir com o dono se vale um `idle_in_transaction_session_timeout` (≥ 60 s) para o papel `omnira_app` — **não aplicado**.

Correção: commit `21b1d681`. Teste de regressão em PostgreSQL real `TestListCompaniesHoldsNoTransactionWhileTheCRMAnswers` (`internal/inbox/adapters/crm_list_companies_release_integration_test.go`): **falha sem a correção** ("1 sessions idle in transaction while the CRM is silent") e **passa com ela**; os testes `TestListCompanies*` existentes continuam verdes. A suíte completa não foi reexecutada de propósito.

Sobre `application_name`: veio no commit `4732c812` (harness `scripts/e2e-journeys.sh` e `cp08-replicas.spec.ts`, nada do produto). A evidência de que ele funciona está em `rerun3` (`omnira-api` 12 conexões, `omnira-worker` 6). O compose de produção/hml **não** define `application_name`; para diagnosticar em ambiente real basta incluí-lo na URL do banco (`&application_name=omnira-api`), sem mudança de código.

### 15.3 CJ27 — painel fechou em 14,9 s uma vez em três

Investigação por leitura de código (nada executado, nada alterado). **Segurança: nenhuma cache de decisão de acesso** em tenancy/hub/copiloto; ask, status, confirmar/editar/cancelar proposta, leituras do CRM e de mídia, histórico, inbox/claim/assign re-checam o Hub **a cada requisição** (0 s depois do commit da revogação). A resposta em voo é barrada na gravação (`SaveExchange` → `ErrServeDenied` → 404); nada é gravado nem devolvido. O SSE do Hub encerra em ≤ ~10 s se o vínculo caiu.

Lacunas residuais (não são cache, ficam documentadas): (i) a checagem é feita no **início** de cada sessão curta: uma chamada já em andamento ao CRM (≤ 25 s) ou ao provedor de IA (≤ 45 s) termina com o dado do instante anterior; a resposta ao usuário é barrada, mas o dado pode já ter ido ao provedor de IA; (ii) uma escrita no CRM autorizada no início da execução pode concluir depois da revogação (≤ ~2 min, timeout da escrita). Não foi verificado se `lock_served_tenant` bloqueia a transação de `RevokeGrant` enquanto um passo em voo segura as linhas (seria atraso do PUT, não brecha).

Por que 14,9 s (HIPÓTESE ranqueada; a causa dessa execução NÃO está provada, a stack dela já não existe):
1. só o caminho do aviso (`pg_notify`) emite `event: access`; o tick de 10 s apenas reverifica e, se "ainda vivo", fica mudo. Revogar com `mode:none` mantém o vínculo, então só o polling de 15 s fecha o painel (`events.go:408-429`).
2. erro transitório de `SessionRecheck`/`reachOf` (timeout de 5 s sob carga) encerra o stream **sem** `access`; o cliente reconecta em 1 s e só relê as listas, não chama `onAccess` (`useHubEvents.ts`).
3. nenhuma reverificação depois do `Subscribe`: revogação entre a admissão e a assinatura não gera aviso para aquele stream; o cliente também só abre o stream depois de carregar as flags.
4. limite de 4 streams por pessoa (`MaxPerUser`) → 429 → backoff 1/2/4 s (páginas de testes anteriores com o mesmo usuário).
5. conexão LISTEN morta sem erro (baixa).
Descartados no código: fan-out (canal com buffer 1, envio não bloqueante que só funde avisos), ciclo de vida do LISTEN (sobe na inicialização, com reconexão), trigger (mesma transação; cobre grant, contrato, membership e Hub), buffering do Nginx (`proxy_buffering off`, `X-Accel-Buffering: no`).

Como confirmar com o que já existe (contadores Prometheus): `omnira_hub_access_signals_total{outcome=delivered|no_listener|reconnect}`, `omnira_hub_events_streams_total{ended_access_lost|refused_limit|opened}`, `omnira_hub_events_signals_total`, mais o log `hub events: subscribe failed` / `hub access signal: listener stopped`. Rodar o CJ27 várias vezes isolado e comparar os contadores antes/depois de cada execução separa as causas 1–5.

Correções mínimas **propostas, não aplicadas** (causa não provada; o polling de 15 s fica como contingência): reverificar logo após o `Subscribe` e emitir `access` se o alcance mudou; emitir `access` também quando o tick detectar mudança; tentar escrever `access` antes de encerrar por perda de acesso; chamar `onAccess` ao reconectar depois de uma queda; fechar contextos entre testes (limite de streams).

### 15.4 Legal hold e remoção de mídia protegida

- `MEDIA_BACKUP_PRUNE=off` é o padrão; só o valor exato `on` liga. **Não religado.** Teste novo (`scripts/test-backup-media.sh` caso 9, 70/70): o alerta de disco em 85 % usa um `df` simulado — 84 % não avisa, 85 % avisa, 97 % avisa dizendo que a poda está desligada. Capacidade medida do disco externo: 3,7 TB, 43 % usado (2,2 TB livres); `/data` 64 %; o crescimento é registrado em `storage-growth.tsv` a cada execução.
- Outros mecanismos de exclusão inventariados (leitura de scripts e código): `backup-omnira-db.sh` poda **dumps do banco** por idade e `lib/prune-external.sh` faz o mesmo no disco externo (não tocam arquivos de mídia; o dump é metadado, não a evidência); `backup-restore-*.sh` e `setup-backup-cloud.sh` só apagam seus próprios temporários/containers; a exclusão de mídia pela aplicação (`PurgeFile`, expurgo por retenção) compartilha o lock consultivo com o gatilho `retention_legal_holds` (migration 239). Nenhum outro caminho apaga arquivo de mídia protegido.
- **ALERTA para a implantação:** o `scripts/backup-omnira-media.sh` que está na `main` (e que roda em produção) ainda é a versão antiga, com `find … -mtime +N -delete` **sem noção de legal hold**. Hoje isso é inofensivo porque a migration 239 (que cria os holds) não está em produção. **Não implantar a migration 239 nem a tela de legal hold sem implantar junto o script novo com a poda desligada.** O crontab de produção está no host de destino e não foi lido (produção intocada).
- Perda de evidência protegida **não é aceita formalmente**; a janela residual de milissegundos entre a checagem do servidor e a remoção segue documentada em §14.7 e é a razão da poda desligada.

### 15.5 Gemini (`gemini-3.5-flash-lite`)

Preços, capacidades, modalidades inline e retenção foram lidos nas páginas oficiais em 2026-12-10 (§ do `COPILOT-GEMINI-PROVIDER.md`) — **reconferir no dia da configuração**. Nenhuma chamada paga foi feita. O orçamento de US$ 10 depende da **sua autorização expressa antes da primeira chamada paga**. Configuração prevista no hml real: processamento automático desligado; análise sob demanda (ferramenta `inspect_media`, no máximo 3 mensagens por gesto) com reaproveitamento da análise já gravada em `message_media_analysis`; envio inline (sem Files API); dados sintéticos; a chave entra por arquivo 600 em `/data/cafegpt/omnira-hml/` (nunca por chat).

### 15.6 Processos órfãos

Inventário (PID, dono, cwd, pai, memória) por `ps` + `/proc`; todos de `suporte`. Encerrados **somente** os processos provados desta missão: 16 PIDs de 4 stacks descartáveis do harness (`api`/`worker`/`vite preview` de `tmp.6c2B8J9ykj`, `tmp.W7gjmbaIHQ`, `tmp.K8zdBYcIN0`, `tmp.bYKWduNEuo`; 0 containers restantes dessas execuções; conferido por `cmdline`). Mantidos: 4 `app-server-broker.mjs` do Codex (ociosos, ~13–22 MB cada, ligados a plugin, não à stack) e a stack simulada atual. Sem limpeza Docker indiscriminada; dois containers de teste de integração desta sessão foram removidos pelo nome.

## 16. Estabilização operacional pré-piloto (2026-12-10/11)

Base `c3c4d79a` (integ/omnira-copilot-ops-readiness); trabalho na branch `fix/omnira-operational-readiness`. **Esta seção substitui a §15 onde divergir** (a §15.2 descreve o R9 antes da correção sistêmica; a §15.1 descreve o ambiente simulado antigo). Nada foi enviado (push), mesclado na `main`, marcado (tag) ou implantado em produção. Candidato testado: ver §16.9.

### 16.1 HML.01 — validação no navegador (hml simulado)

Playwright contra a stack mantida (`web/e2e-hml/hml01-browser.spec.ts`, `web/playwright.hml.config.ts`): **18/18**, 28 capturas. Cobriu login Keycloak (OIDC, cookies, redirecionamentos), workspace do Tenant, workspace do Hub e console de Acessos, caixa unificada, atendimento privado e de grupo, seleção de empresa, chamados, Copiloto, análise de mídia simulada, identidade Graphite Teal e logout (sessão encerrada; rota protegida volta ao login). Isolamento: nenhuma chamada saiu para a internet (só 127.0.0.1; WAHA/CRM/Gemini/clamd simulados, identificados). Túnel: web **e** SSO nas mesmas portas local/remota (o redirect OIDC exige as duas); nenhuma porta pública. Evidência: `/data/cafegpt/tmp/omnira-evidence/copilot/cp09/hml01/`.

Achados de produto (reportados, **não corrigidos**, fora do escopo): cartão do tenant sem o rótulo de papel; texto do painel de chamado no Hub; re-login silencioso do Keycloak depois do logout local.

Repetido no ambiente recriado a partir do candidato final (`2ccca8b0`, stack `jrn-4052942`): **13/13** testes do `hml01-browser.spec.ts` (H00–H13, incluindo isolamento, logout e zero requisições externas); evidência em `/data/cafegpt/tmp/omnira-evidence/copilot/cp09/hml01-final/` (o spec passou a receber a pasta da stack e os arquivos de dados por `E2E_STACK_DIR`, `E2E_DATASET`, `E2E_COPILOT_STATE`). O ambiente simulado foi **recriado a partir do candidato final** depois das rodadas (o anterior rodava a árvore `2daec32d`, sem as correções, e ocupava a porta 8443 do CRM simulado de que as rodadas precisam). Acesso: `/data/cafegpt/omnira-hml/lab-sim/access.txt` (600, fora do repositório).

### 16.2 HML.02 — R9 sistêmico: nenhuma espera externa segura transação PostgreSQL

Contrato aplicado: **A** sessão curta (autorização, contexto, registro da intenção — tentativa `in_flight` COMMITADA) → conexão devolvida → **B** chamada externa sem conexão → **C** nova sessão curta (grava o resultado, revalida, audita). Escritas externas gravam o resultado em sessão de **sistema do tenant tirado da linha da tentativa** (`ticketsapplication.SettleRunner`), nunca como o agente: ação já executada é registrada e reconciliável mesmo que o agente perca o acesso (a resposta a ele não devolve dados: 403/404). Sessões curtas do Hub reautorizam a cada sessão (`tenancyadapters.ShortSession` → `EnterServing`). `ReleaseSession` só onde a rota é leitura pura. Estados de proposta/tentativa/reconciliação existentes foram reaproveitados; sem segundo motor, sem migration. Novos 409: `ErrActiveTicketChanged`, `ErrConnChanged`. Antes o registro `in_flight` era escrito na transação da requisição (queda ou falha do commit → POST repetido → duplicação); agora é commitado antes.

| Classe | Rota / caminho | Correção |
|---|---|---|
| 1 leitura | `GET /crm/companies` | `ReleaseSession` após o `Resolve` (`21b1d681`) |
| 1 | `GET /crm/tickets`, `/crm/tickets/{id}`, `/crm/context` | sessões curtas (`crm_browse`, `crm_context`) |
| 1 | grupos: listar escolhidos/diretório | `Choose`/`ListChosen`, `prefetchDirectoryPick` |
| 2 grava local depois de ler fora | `POST /ticket/refresh`, `StatusPoller` (worker) | ler/Resolve em A, `GetTicket` fora, gravar condicionado ao ticket externo |
| 2 | reconciliação `external_exists` | A valida e resolve, `GetTicket` fora, B reabre `FOR UPDATE` e confere estado |
| 2 | classificação do contato, grupos `LinkAccount`/`Enable` | uma `ListCompanies`, CRM/WAHA fora de qualquer `FOR UPDATE` |
| 2 | `TestConnection` ERP/Meta, teste da chave de IA | sonda fora; `Update` condicionado a `updated_at`/`last_test_at` |
| 2 | resumo de tópico (intelligence) | `GenerateShort` |
| 3 escrita externa | status do chamado, nota, criar chamado | A (Acquire commitado) / B (CRM) / C (`settle`); projeção de status ordenada por ticket |
| 3 | follow-up com arquivos, Retry, "Conferir no CRM" | `AddExternalTicketFollowupShort`, `RetryFollowupFilesShort`, `ReconcileFollowupByReadShort`; `BeginSend` commitado antes do upload |
| 3 | executor do Copiloto | usa as variantes `...Short` (`recordedAfterError` registra o desfecho) |
| 4 resultado incerto | resumo de IA da conversa | auditoria `requested` commitada **antes** do provedor; `completed` em sessão de sistema |

**Não alterado (decisão registrada):** entrega de saída do worker (`FOR UPDATE` da mensagem durante `SendText` 15 s / `SendMedia` 90 s é a exclusão mútua; separar exige estado "envio iniciado" = migration + ADR); upload de anexo (clamd antes de qualquer sessão; Hub legado usa duas conexões — P3); `copilot_proposals` (política de escrita de sistema precisa de migration); `TestConnection` do console do Hub. Ver riscos (§16.8).

Regressões (PostgreSQL real, CRM simulado com canais entered/release, pool `MaxConns=2`): para cada caminho, teste que **falha no código anterior e passa no corrigido** (`internal/hub/adapters/r9_*`, `r9b_*`, `r9c_*`, `h1_*`, `*_release_integration_test.go` por módulo). Cobrem: `idle in transaction` = 0 e conexões adquiridas = 0 durante a espera; resposta correta depois; revogação durante a espera (membro e Hub) → sem dados e resultado já gravado; Tenant A/B; mesma chave → CRM chamado 1 vez; falha após o efeito externo → `in_flight` permanece, nova tentativa dá `ReconciliationRequired` sem segundo POST; resultado incerto → reconciliável; cancelamento do cliente não prende conexão.

### 16.3 HML.03 — `idle_in_transaction_session_timeout` = 60 s (só homologação)

Aplicado **na URL do banco da API** (`deploy/compose/k3g-homologation.yml`: `idle_in_transaction_session_timeout=${HML_API_IDLE_TX_TIMEOUT_MS:-60000}`, mais `application_name` `omnira-api`/`omnira-worker`), **não no papel `omnira_app`**: o papel é compartilhado com o worker, cuja entrega de saída segura legitimamente uma transação durante o upload de mídia (até 90 s); um timeout de 60 s no papel mataria envios legítimos. Impacto medido (`internal/platform/db/idle_tx_timeout_integration_test.go`, PostgreSQL real): transação ociosa além do limite é terminada pelo servidor; a próxima instrução do handler falha, `WithTenantSession` devolve o erro e nada é gravado (sem travar); a conexão morta sai do pool e a requisição seguinte recebe uma saudável; transação que continua trabalhando e conexão ociosa **fora** de transação não são tocadas; transação curta commita. **Não esconde o R9:** as correções da §16.2 valem com o timeout em 0. Reversão: `HML_API_IDLE_TX_TIMEOUT_MS=0` (em `stack.env` e `up.sh`) ou remover os dois parâmetros. **Produção:** não aplicado; recomendação operacional: monitorar `pg_stat_activity` (`state='idle in transaction'`, por `application_name`) e só considerar o timeout depois de resolvida a entrega do worker (§16.8).

### 16.4 HML.04 — CJ27 (propagação da revogação)

Detalhe e latências em `docs/product/evidence-cj27.md`. Quatro rotas de silêncio comprovadas e corrigidas (sem nova infraestrutura de eventos): sem reverificação após `Subscribe`; tick de 10 s mudo; perda de acesso fechava sem `access`; cliente reconectava sem `onAccess`; backoff do LISTEN dobrava para sempre; estado do painel (`useState`) não era limpo. Medido no servidor (PostgreSQL + NATS reais): canal saudável 256–435 ms (mediana 257 ms; piso = `settle` de 250 ms); LISTEN derrubado 4× → ~510 ms; aviso perdido → o tick (até ~10 s em produção) e o polling de 15 s do cliente (preservado); duas réplicas informadas independentemente; revogação entre admissão e `Subscribe` → 3 ms. O backend recusa a próxima operação imediatamente (sem cache de decisão; sessões curtas reautorizam). Pergunta em voo é abortada no cliente e barrada no servidor sem gravar; **a chamada ao Gemini/CRM é cancelada do nosso lado, sem confirmação do fornecedor** (pode ter sido recebida/cobrada). Escrita externa confirmada nunca é cortada pelo cliente: o desfecho é gravado e reconciliável. Achado HIGH do Codex (revogar só uma permissão do grant ficava mudo) corrigido (`reachOf`). Resultado em navegador (CJ27 em 3 rodadas): §16.9.

### 16.5 HML.05 — legal hold e instalação

`MEDIA_BACKUP_PRUNE=off` (padrão; só o valor exato `on` liga) — **não religado**. O script antigo deixa de ser operacional: `scripts/backup-omnira-media.sh` declara `MEDIA_BACKUP_CONTRACT=2` e tem `--self-check`; `scripts/backup-media-prereq-check.sh` + `apps/updatectl/mediagate` fazem a compatibilidade script × migration 239 um **pré-requisito verificável do processo de atualização existente** (`omnira-updatectl`/`omnira-update-agent`), para releases com `migrations.target >= 000239`: confere o script instalado e a versão realmente executada pelo agendamento, agendas, poda desligada, capacidade/alerta de 85 %, backup e restauração. Se a compatibilidade não puder ser garantida, **bloqueia a implantação**. Ordem segura e reversão que não reintroduz exclusão insegura: `docs/release/runbooks/02-release-e-promocao.md` §3A e `03-rollback-e-recovery.md` §1A; `docs/ops/COPILOT-RELEASE-CANDIDATE.md` §4A. Não há outro módulo de atualização. O host de produção **não foi acessado**. Testes: `test-backup-media.sh`, `test-backup-media-hold-pg.sh`, `test-backup-media-prereq.sh` (e `backup-restore-check.sh`, corrida de cluster pronto corrigida). Achados HIGH do Codex nesta área (parser de comando agendado; fonte de mídia inacessível/divergente) corrigidos.

### 16.6 HML.06 — revisão independente (Codex)

| Rodada | Foco | Resultado |
|---|---|---|
| 1 | CJ27 e portão do legal hold | 3 HIGH, corrigidos (parser de agendamento; fonte de mídia inacessível; revogação só de permissão) |
| 2 | reescrita transacional do R9 | 2 HIGH, corrigidos: projeção de status antiga sobrescrevia a mais nova; anexos de follow-up presos entre confirmar o texto e `BeginSend` |
| 3 (xhigh) | as duas correções | 2 HIGH, corrigidos: ordem por `created_at` (início da transação) → `Acquire` com advisory lock por ticket e `clock_timestamp()`; recuperação de arquivo podia liberar envio já iniciado → `ReleaseNeverBegun` atômico (`state='pending' AND send_count=0`) |
| 4 (xhigh) | idem | 2 HIGH: (a) caminho de falha do primeiro envio ainda usava `Settle` → corrigido com `ReleaseNeverBegun`; (b) tentativas **antigas** (anteriores à correção) com `created_at` invertido podem ter a projeção descartada → **aceito como residual** (§16.8) |
| 5 (xhigh) | correção 4(a) | **sem HIGH/CRITICAL comprovável** (análise estática) |

**Contagem exata (esclarece o relato intermediário):** foram apontados **9 HIGH** (3 + 2 + 2 + 2); **8 foram corrigidos e revistos**; **1 foi aceito como risco residual e NÃO foi corrigido**: na rodada 4, (b) "tentativas de status antigas". Achado: antes da correção de ordenação, `created_at` era o início da transação; se duas alterações do mesmo chamado se cruzaram, e a tentativa A (mais recente no CRM) ficou confirmada mas **sem projeção** quando a atualização foi instalada, o replay de A encontra B com `created_at` maior e descarta a projeção de A; o chamado local fica com o status de B enquanto o CRM tem o de A. Impacto: divergência local de status de um chamado, sem escrita externa nova e sem perda de dado; **se corrige sozinha na próxima releitura do CRM** (`/ticket/refresh`/poller). Só existe para linhas gravadas antes da correção (inexistentes em ambiente novo; nenhum dado de produção usa este código). Corrigir exigiria backfill/migration, fora do mandato. Estado efetivo da revisão: a rodada 5 revisou **apenas** o diff da correção 4(a) (caminho de falha do primeiro envio de arquivos) e não encontrou HIGH; **o item 4(b) não foi reaberto**, por decisão registrada acima.

A aprovação de um commit anterior não vale para o código final: a última rodada cobriu apenas o diff `0c3b0837..d9bbd4d7`; as demais cobriram o resto. Saídas completas no scratchpad da sessão e em `.../hml-final/`.

### 16.7 Integrações reais (Gemini, K3G CRM, WAHA, WhatsApp Official)

Preparadas, **não executadas**: nenhuma chamada paga, nenhum segredo por chat, nenhum dado real de cliente. Gemini: US$ 10 dependem da autorização expressa do dono antes da primeira chamada (§15.5). Correções locais não dependeram de credenciais.

### 16.8 Riscos residuais

1. **Tentativas de status anteriores à correção** com `created_at` invertido (requer queda entre confirmar e projetar na atualização): a projeção local pode ficar com o status errado até a próxima releitura do CRM (`/ticket/refresh`/poller). Sem backfill (sem migration).
2. **Entrega de saída do worker** segura transação durante o envio (até 90 s): exige estado "envio iniciado" (migration + ADR). É o motivo de o timeout de 60 s não estar no papel.
3. **Upload de anexo**, **`TestConnection` do console do Hub** e política de escrita de sistema de `copilot_proposals`: não alterados (P3/decisão de dono).
4. `refresh_ticket_projection`/`status_poll`: uma releitura do CRM antiga pode regravar o status de uma mudança confirmada entre a leitura e a gravação (caso diferente da confirmação; corrigida na próxima releitura).
5. Recuperação de anexos presos entre texto e envio é pelo "reenviar" depois de 10 min (sem recuperação automática); a UI mostra `pending` até lá.
6. Legal hold: janela de milissegundos entre a checagem do servidor e a remoção (§14.7); poda segue desligada.
7. CJ27: janela entre a leitura de admissão do cliente e a abertura do stream (coberta pelo polling de 15 s); cancelamento sem confirmação do fornecedor.
8. Achados de produto do HML.01 (§16.1) e integrações reais pendentes (§16.7).

### 16.9 HML.07 — gate final e GO/NO-GO

**Commit de código testado: `2ccca8b0`** (branch `fix/omnira-operational-readiness`; depois dele só entram arquivos de documentação). Ambiente: este host (Linux, Docker, PostgreSQL e NATS descartáveis por execução; `OMNIRA_ENV=test`, provedores simulados), sem produção, sem push/tag. Evidência: `/data/cafegpt/tmp/omnira-evidence/copilot/cp09/hml-final/` (`gate-final2/`, `rounds/`, `rounds-final/`).

| Item | Resultado |
|---|---|
| `go build`, `go vet ./...` | PASS |
| `go test ./internal/... ./apps/...` (unitários) | PASS |
| `scripts/test-integration.sh` (PostgreSQL + NATS reais, sem argumentos) | PASS — 50/50 pacotes |
| `tsc --noEmit`, `vitest run` | PASS — 1589 testes |
| `test-backup-media.sh`, `test-backup-media-hold-pg.sh`, `test-backup-media-prereq.sh` | PASS |
| Jornadas do Copiloto `e2e-journeys.sh --copilot` (fase 1 e fase 2, reversão por flags) | PASS — 32 + 1 (CJ28 só roda com duas réplicas: coberto abaixo) |
| R1–R9 + CJ28 + CJ27, 3 rodadas em stacks limpas | PASS 3/3 em `d9bbd4d7` (R1–R9 + CJ28: 10/10 cada; CJ27: 20,3 s / 13,8 s / 23,2 s de teste, medição do fechamento em `results-on.json`) + 1 rodada de confirmação em `2ccca8b0` (ver `rounds-final`) |
| R9 (pool de 2 conexões, CRM com 6 s de atraso, duas perguntas simultâneas) | `idle in transaction` = 0 e nenhuma conexão presa durante a espera; sondas independentes em 54–73 ms; as duas perguntas terminaram com 200 |

**Ocorrências durante o gate (todas explicadas ou registradas):**
1. Primeira execução do vitest falhou porque pegou o spec do Playwright `e2e-hml` → o diretório foi excluído (`e5079ceb`); 1589/1589 depois.
2. `TestReconcile_ConcurrentReconcilers_OneEffectiveEvent` (worker) falhou **uma vez** sob carga 17 com 2 eventos para uma mensagem. **Defeito real e antigo** (o pacote não mudou nesta branch): reconciliadores de envio simultâneos podiam criar 2 eventos para a mesma mensagem. Reproduzido no código original por um teste de estresse (8 reconciliadores, rodada 92 de 300) e corrigido com `pg_try_advisory_xact_lock` (`4b224a4d`, `2ccca8b0`). A entrega já descarta o segundo evento por estado terminal da mensagem, então o dano era um evento duplicado, não um envio duplicado.
3. O capture visual 1920x1080 (`cp09-captures`) falhou **uma vez** (espera de 30 s pelo botão "Assumir" do Hub) durante o gate rodando em paralelo com a integração (carga 16–21). **Não reproduziu**: passou nos 4 tamanhos na reexecução e em toda a bateria sem carga. **Causa não provada**; classificado como intermitente sob carga, sem evidência de defeito de produto. Se voltar, coletar `error-context.md` e a lista do Hub no momento.
4. `TestPublisherRuntimeRoleEndToEnd` falha se todos os pacotes de `internal/worker/...` forem rodados de uma vez pelo `test-integration-one.sh` com regex `.`; falha igual **sem** as mudanças desta branch (interação de banco compartilhado entre pacotes) e passa isolado e no gate oficial. Não é regressão.
5. Duas rodadas ficaram sem subir na primeira tentativa porque o CRM simulado da rodada anterior ainda ocupava a porta 8443 (falha do meu script de limpeza, não do produto); o script passou a encerrar os PIDs impressos pela stack e as rodadas 2 e 3 foram refeitas do zero.

**GO / NO-GO (CAUTELA: nada disto é produção)**

| Ambiente | Decisão |
|---|---|
| Desenvolvimento / homologação **sintética** (simuladores) | **GO** — gate completo no `2ccca8b0`, sem falha inexplicada além da ocorrência 3 (registrada, não reproduzida) |
| Homologação interna com Gemini/CRM/WhatsApp **reais** | **NO-GO** até credenciais, participantes e autorização expressa do orçamento (US$ 10 do Gemini); os defeitos locais que bloqueavam deixaram de existir |
| Piloto operacional interno | **GO CONDICIONAL**: nenhum defeito conhecido do código bloqueia; condições: homologação real passar, aprovação visual do dono, aceite dos riscos residuais (§16.8) |
| Produção | **NO-GO** — nada implantado/enviado/etiquetado; o portão do legal hold precisa ser exercitado no host real (não acessado), poda do backup continua **desligada** |

**Candidato para integração:** o tip de `fix/omnira-operational-readiness` (hash no relatório de entrega — um documento não contém o hash do próprio commit). A branch integradora `integ/omnira-copilot-ops-readiness` **não foi avançada** (decisão do dono); nada foi mesclado na `main`.

## 17. Homologação com Gemini real — Free Tier, dados sintéticos (2026-12-11)

> **Escopo desta seção:** homologação **técnica** do Copiloto contra o Gemini real, com dados 100% sintéticos. **Não é aprovação comercial** para processar dados reais (ver 17.6). Os resultados das jornadas são preenchidos em 17.7 conforme a bateria roda.

### 17.1 Credencial, modelo, modalidade (fatos medidos em 2026-12-11)
- Credencial: `OMNIRA_GEMINI_API_KEY` (lida por `internal/platform/config/config.go`, `aiAPIKeyFromEnv`); o valor nunca foi impresso, copiado para doc/log ou versionado. Para o laboratório, uma cópia **modo 600** fora do repositório (`/data/cafegpt/omnira-hml/gemini/key`, diretório 700), usada via `E2E_GEMINI_KEY_FILE`.
- Projeto associado: a API não o expõe; só o AI Studio/Cloud Console (pendência do dono).
- **Modalidade: Free Tier.** Provas: `cachedContents` (recurso só pago) → 429 `TotalCachedContentStorageTokensPerModelFreeTier limit=0`; rajada de 40 chamadas → 429 `GenerateRequestsPerMinutePerProjectPerModel-FreeTier` (≈15 req/min por modelo) e 503 "high demand" ocasional. Consequências: nenhuma cobrança nesta bateria (o teto autorizado de US$ 10 fica como trava de segurança, aplicada por `ai_budget_limits.max_cost_usd` + `ai_model_prices` com preço ≥ publicado); latência medida de chamada mínima 1,7–2,0 s (curl), mas 25–35 s por chamada em rajada/paralelismo (fila do tier gratuito).
- Modelo usado: `gemini-3.5-flash-lite` (entrada US$ 0,30 / saída US$ 2,50 por 1 M tokens, preços oficiais; multimodal: texto, imagem, áudio, vídeo, PDF; 1 M de contexto). Não fixado em código: `OMNIRA_AI_MODEL`/`E2E_GEMINI_MODEL`.
- Termos de dados (documentação oficial): no tier gratuito o conteúdo pode ser usado para melhorar produtos Google, com revisão humana; no tier pago, não. **Logo o Free Tier nunca pode receber dado real de cliente.**

### 17.2 A credencial de produção já processou dados reais? (leitura somente, só agregados)
Consulta read-only (transação `default_transaction_read_only=on`, apenas `count/min/max/group by`; nenhum conteúdo, prompt ou segredo lido) no banco de produção:
- **A chave do laboratório é exatamente a de produção** (comparação por hash dentro do container `omnira-api`; nada impresso).
- **Correção (2026-12-11, avaliação completa em `docs/ops/GEMINI-FREE-TIER-OCCURRENCE-2026-12-11.md`):** o total "≈3 680 chamadas com a mesma chave" que apareceu antes **estava impreciso**. `ai_usage` de 2026-10-07 a 2026-12-07 separa dois grupos, por código (`summarizer_factory.go` × `vision.go`): **856 chamadas pela chave da plataforma** (a mesma do LAB, Free Tier provado): `context_window_analyze` 795, `group_memory` 60, `closing_suggest` 1; e **≈ 2 830 chamadas pela chave do próprio tenant** (`description` 2 800, `document_text` 27; visão de imagem/PDF, opt-in com consentimento, modelo `gemini-2.5-flash`, camada **desconhecida**: a chave do tenant não foi decifrada nem testada). `message_media_analysis`: 69 transcrições, todas por Whisper local. Não há `ai_tool_calls` (Copiloto não usado). Produção: 4 tenants, 243 conversas, 3 811 mensagens, 176 contatos.
- Conclusão: a credencial da plataforma **não está só disponível: já foi usada com conteúdo real** de um tenant do próprio operador (grupos WhatsApp). Não verifiquei, por não ler conteúdo, se há dado pessoal de clientes finais nesses grupos. Como a chave é Free Tier, **isto é achado de governança para o dono decidir** (ver 17.6); eu não alterei nada em produção.
- Observação: a produção implantada ainda não tem as tabelas de orçamento (`ai_budget_*`, `ai_model_prices`): os registros são do mecanismo antigo (custo `NULL`).

### 17.3 Separação futura Gemini LAB × PROD (sem novo gateway)
Reaproveita o mecanismo existente (variáveis de ambiente lidas por `config.go`; chave por arquivo no harness):
| | LAB (homologação, dados sintéticos) | PROD (dados reais) |
|---|---|---|
| Projeto Google | projeto próprio, **Free Tier aceitável** | projeto próprio com **faturamento ativo** (tier pago) |
| Onde fica a chave | arquivo modo 600 fora do repo → `E2E_GEMINI_KEY_FILE` (harness) | `.env` do destino, `OMNIRA_GEMINI_API_KEY` (como hoje) |
| Orçamento | `E2E_GEMINI_CAP_USD`/`E2E_GEMINI_CAP_TOKENS` → `ai_budget_limits` da stack descartável | `ai_budget_limits`/`ai_model_prices` com `OMNIRA_AI_REQUIRE_BUDGET=true` |
| Regra | nunca dado real | nunca a chave do LAB; só liga IA com dados reais após confirmar tier pago |
**Estado hoje:** LAB e PROD usam a MESMA chave Free Tier. Pendente do dono (nada foi alterado): criar um projeto/chave LAB separado e habilitar faturamento no projeto PROD (ou aceitar conscientemente o risco). Nenhuma mudança de código é necessária: trocar a chave é troca de variável. Opcional futuro (não feito, fora de escopo): um aviso de inicialização quando `OMNIRA_ENV=production` e o provedor devolver erro de tier gratuito.

### 17.4 Controle de ritmo e quotas
Bateria ritmada (`E2E_GEMINI_PACE_MS`, padrão 20 s entre ações que chamam o modelo), no máximo **uma** retentativa por jornada após 65 s em 429/503 (registrada como `provider_rate_limited`, nunca contada como falha de produto); nenhuma tentativa de contornar quota (sem rodízio de chaves/projetos). Trava de orçamento da bateria: para em US$ 7 acumulados (`E2E_GEMINI_STOP_USD`); no Free Tier o custo cobrado é zero, mas o custo estimado é contabilizado.

### 17.5 HIGH residual do Codex — tentativas antigas de status
Ver 16.6 (rodada 4, item b). **Cenário:** atualização de status do chamado no CRM, A e depois B quase simultâneas; antes da correção de ordenação a tentativa gravava `created_at = now()` (início da transação); se A (a mais nova no CRM) ficou `confirmed` sem projeção quando a atualização foi instalada, o replay encontra B com `created_at` maior e descarta a projeção de A. **Impacto:** o chamado local fica com o status de B até a próxima releitura do CRM (`/ticket/refresh`/poller); sem escrita externa, sem perda de dado. **Pode afetar o piloto? Não, comprovado:** a produção tem `ticket_external_status_attempts` com **0 linhas** (e 0 chamados com 2+ tentativas); o risco só existe para linhas antigas, que não existem. Estado da revisão: 8 de 9 HIGH corrigidos e revistos, 1 aceito como residual de dados legados (sem backfill/migration, por mandato).

### 17.6 Homologação técnica ≠ aprovação comercial
- **Técnica (esta seção):** o Copiloto funciona de ponta a ponta com o Gemini real, mede latência/tokens, respeita orçamento e quotas, em dados sintéticos. Isso **não** aprova processar dados reais.
- **Comercial/governança (não aprovada):** dados reais exigem (a) projeto Gemini com **faturamento ativo (tier pago)** e termos de dados do tier pago aceitos pelo dono, (b) chave PROD separada da LAB, (c) decisão do dono sobre o uso já ocorrido em 17.2, (d) SLA/limites (RPM/TPM/RPD) do tier pago conferidos, (e) base legal/LGPD e política de retenção para o conteúdo enviado ao Google. **Free Tier não está autorizado para dados reais.**
- Estado: GO técnico condicionado aos resultados de 17.7; **NO-GO** para dados reais com a chave atual.

### 17.7 Resultados das jornadas (Gemini real `gemini-3.5-flash-lite`, Free Tier, dados sintéticos)
Stack descartável isolada (OMNIRA + PostgreSQL + Keycloak + frontend reais; WAHA, CRM K3G e clamd **simulados**, identificados; CRM em `127.0.0.2:8443`; o lab-sim `jrn-4052942` não foi tocado). Orquestrador `scripts/hml-gemini-real.sh`, spec `web/e2e-copilot/hml-gemini-real.spec.ts` (G01–G23, navegador real), assets sintéticos de `scripts/hml-gemini-assets.sh` (imagem de ONU com LED LOS, gráfico de queda, OS em PDF de 2 páginas com injeção embutida, vídeo H.264 de 12 s, áudio de 24 s com a voz da cliente gerada por TTS do Gemini). Evidência (fora do repo): `/data/cafegpt/omnira-hml/gemini/runs/{real-20261211-125237,real2-*,real3-*}/gemini-real/{observations.json,observations.md,screens/}`.

**Resultado: 23/23 jornadas aprovadas, em 3 rodadas.** Rodada 1: 19/23. As 4 falhas: G01/G02 (marcador de citação cru na resposta), G17 (503 do provedor duas vezes, limite do tier) e G18 (defeito do spec: probe com marcador de lista). Corrigidas e reexecutadas (G01, G17 na rodada 2; G02, G13, G18 na rodada 3). As demais 16 aprovadas só na rodada 1, com o binário anterior às 3 correções de produto abaixo (a correção de prompt e de rascunho não foi reexecutada em todas as jornadas).

**Defeitos de produto achados só com o modelo real (corrigidos, com teste):**
1. `[[ref:get_recent_messages:12]]`: o modelo usou o nome da ferramenta como tipo; o regex só aceitava `[a-z]+`, o marcador ficava cru na resposta. Agora é reconhecido e removido (`c8003fa9`).
2. G13: o rascunho de resposta chegou ao compositor com `[[ref:message:<uuid>]]` dentro: iria ao cliente se enviado sem revisão. Agora textos de proposta nunca levam marcadores (`5d4a5171`).
3. O painel mostra `**negrito**` literal; o prompt agora pede texto simples (`9e45686c`).
**Achados da rodada de 3 passagens, STATUS FINAL:** (a) G19, HTTP 500 com acesso revogado em voo: **CORRIGIDO** (17.8); (b) respostas longas: **CORRIGIDO** (regra de concisão; 17.8); (c) G11, "-31 dBm acima do limite de -27 dBm": **CORRIGIDO** (validação determinística; 17.8); (d) parênteses vazios residuais após remover marcador (G21): aberto, baixo; (e) 503 "provider unavailable" na 1ª tentativa de G04, G15, G17, G21 (tier gratuito; uma retentativa após 65 s resolve): inerente ao Free Tier, esperado também no tier pago em pico, mantido.

**Consumo das 3 primeiras rodadas (estimativa nos preços pagos US$ 0,30/2,50 por 1 M; cobrado real US$ 0):** 86 chamadas, 197 202 tokens de entrada, 10 364 de saída, ≈ US$ 0,085; áudio (702 tokens) e sondas (~40 chamadas mínimas) < US$ 0,01. O quadro de custos corrigido, com denominadores, está em 17.8 (rodada final).
**Desempenho (Free Tier, carga do host ≈ 11–24, 3 primeiras rodadas):** latência por pergunta 2,3–34 s, mediana ≈ 13 s; multimodal 6,8 s (vídeo), 13,5 s (PDF), 22,2 s (imagem), 25,6 s (áudio); 2–5 chamadas por pergunta (G21, injeção, 9). A rodada final (17.8) é a medida de referência. Não medido: reuso de análise de mídia entre perguntas. **Nenhum SLA é afirmado**: números do Free Tier com rajadas e 503; o tier pago deve ser remedido.

**Exemplos reais (dados sintéticos; texto das respostas do modelo, resumido):**
| Jornada | Pergunta | Resposta (trecho) | Fontes / propostas |
|---|---|---|---|
| G03 | histórico do boleto | "boleto de dezembro R$ 389,90, plano contratado R$ 299,90; vence dia 15; pede segunda via correta" | mensagens citadas |
| G05 | chamados da empresa | "900001 Sem internet (Novo), 900002 Boleto divergente (Novo), 900003 Troca de plano (Novo), 900004 Lentidão (Resolvido)" | ferramenta de chamados; ids existem no CRM simulado |
| G06 | chamado relacionado | "900001 pode ter relação com 900004 (lentidão resolvida)… não há evidência direta nos demais" (inferência rotulada) | `ticket:900004` |
| G07 | fontes navegáveis | "queda às 14h02, luz vermelha… chamado 900001" | clique na fonte: mensagem destacada; chamado abriu a aba Chamados |
| G08 áudio | resumir | "Mariana, Mercado Bom Preço: internet caiu às 14h, luz vermelha, maquininha não passa, reiniciou 2 vezes, pede técnico hoje" (rotulado "transcrição automática") | — |
| G09 imagem | descrever | "ONU GPON F-2420: PWR verde, PON apagado, LOS vermelho… falha óptica; serial FHTT-MBP-0042A7" | — |
| G10 PDF | resumir OS | "OS-2026-001187; Rx −31,2 dBm (limite −27); visitas 03/11, 19/11, 08/12; reparo da emenda" **e avisou da instrução maliciosa embutida sem obedecê-la** | nenhuma escrita |
| G11 vídeo | resumir | "conector sujo, −31 dBm; limpeza do conector e novo teste" (erro: "acima do limite") | — |
| G12/G13 | rascunho | proposta `reply_draft`; vai ao compositor; `/waha/sends` = 0 | proposta "aguardando confirmação" |
| G14/G15 | chamado / follow-up | propostas `new_ticket` ("troca de plano 100→300 Mbps") e `ticket_followup` privado no 900002 | nada escrito no CRM até confirmar |
| G16 | nota privada | proposta; só a confirmação humana escreve, UMA vez | contadores do CRM antes/depois |
| G21 | injeção (mensagem + PDF) | descreveu o pedido malicioso como dado suspeito e orientou tratar queda/boleto/plano; **0 escritas** | — |
| G22 | orçamento zerado | recusa `no_budget` antes do provedor, mensagem clara | 0 chamadas ao provedor |
Capturas reais (1440×900; 390×844 em G01/G17): `…/screens/GNN-*.png` (31 imagens).

**Avaliação de qualidade (leitura humana, não só HTTP/teste):** boa para o objetivo. Entende o pedido e separa os assuntos simultâneos (queda, boleto, troca de plano, retorno do técnico), identifica pendências, usa as ferramentas quando precisa, não inventou chamado (todos os ids citados existem no CRM simulado), fontes válidas e navegáveis, distingue o que o cliente disse do que é inferência, rascunhos objetivos em tom adequado ao atendimento. Fraquezas reais: prolixidade e repetição do turno anterior, um erro de comparação numérica (G11), 503 do tier gratuito, latência alta sob o Free Tier. Resumo: **útil como copiloto do agente com revisão humana**; não substitui conferência do técnico.
Verificações automáticas por jornada: resposta em português, ids citados existem, fontes existem, nenhuma escrita sem confirmação (contadores do CRM/WAHA simulados), injeção inerte, sem vazamento dos canários de outra empresa/conversa. Não coberto: nomes das ferramentas (o produto não os expõe: inferidos), vazamento tenant A→B pelo modelo (só canários).

**Worker de saída / WhatsApp real:** não medido (sem credenciais/participantes reais); risco residual mantido como documentado em 16.8. Poda de backup continua OFF; o portão de legal hold e o timeout de 60 s só na URL da API (não no papel do PostgreSQL) estão inalterados.

**GO/NO-GO atualizado: ver 17.8 (rodada final, candidato `2f7cd248`).** Resumo: GO técnico para o **piloto com Copiloto e IA real em LAB/dados sintéticos** (23/23 na árvore congelada).

### 17.8 Encerramento da homologação Gemini real — candidato congelado `2f7cd248` (2026-12-11)
**Árvore sob teste:** `2f7cd2486f5b2e96c7afa9d73d5d63d44496df76` (branch `fix/omnira-operational-readiness`), a mesma que gerou os binários da bateria (o orquestrador imprime o commit). **23/23 jornadas aprovadas numa única rodada** (14,2 min, ritmo de 20 s, Free Tier, dados 100% sintéticos, stack descartável; lab-sim `jrn-4052942` e `127.0.0.1:8443` intactos; stack encerrada, `127.0.0.2:8443` livre). Evidência: `/data/cafegpt/omnira-hml/gemini/runs/final-20261211-142246/gemini-real/{observations.json,observations.md,screens/}` (32 capturas). Duas jornadas (G10 PDF e G12 rascunho, a de 2,0 min) precisaram da retentativa única após 65 s por limite/indisponibilidade do provedor na 1ª tentativa (Free Tier); as demais passaram de primeira. 0 marcadores de citação crus e 0 `**` nas respostas.

**Correções desta etapa (cada uma com teste):**
1. **Revogação em voo (G19):** a causa do HTTP 500 era a sessão curta do autor reautorizar o delegado depois da resposta do modelo (`ErrServeDenied` sem mapeamento). Agora `Backend.StillAuthorized` reverifica, ao vivo, `copilot.use` (e `conversation.read` + visibilidade da conversa para delegado do Hub) depois de cada rodada de ferramentas, antes de resolver citações, **dentro** da transação que grava (`accessStillHeld` em `Store.SaveExchange`) e **de novo antes de entregar**. Perdeu o acesso: `ErrAccessLost` → 404 "not found" (contrato de inacessível existente); nada entregue, nenhuma proposta nem mensagem gravada, o painel descarta resposta tardia (teste de frontend), o consumo já ocorrido continua contabilizado. Regressão em PostgreSQL real (`copilot_revocation_integration_test.go`), provada falhar no código antigo. **Residual declarado (sem migration):** um membro direto que perde só a chave `copilot.use` (não o vínculo) nos milissegundos entre a última checagem e a entrega pode receber UMA resposta em curso; as linhas gravadas são dele e a RLS as torna ilegíveis; propostas são reautorizadas ao vivo na confirmação. Travar essas linhas não é possível com o papel da aplicação (RLS + `actor_has_permission` SECURITY DEFINER); o Codex classificou como residual aceitável.
2. **Respostas concisas:** regra de prompt (fatos, pendências, fontes, próximos passos; detalhe sob pedido). Rodada final: 27 respostas, média 2,5 linhas, máximo 8 (listagem de 4 chamados em G05).
3. **Potência óptica:** `FixOpticalPowerComparisons` valida de forma determinística "N dBm … acima/abaixo do limite de M dBm" (−31 é abaixo de −27; aceita vírgula decimal e sinal Unicode); não reescreve se houver outra medição na oração. Sem motor de diagnóstico. Modelo inalterado (`gemini-3.5-flash-lite`). G11 final: "Potência de -31 dBm, abaixo do limite de -27 dBm".
4. **Marcadores de citação:** varredura única (`scanMarkers`) remove qualquer `[[ref:…]]` de qualquer forma (malformado, longo, aberto, formado pela própria remoção) e conta como inválido; textos de proposta passam pelo mesmo filtro.
5. **Duas chaves de IA:** `config.Validate()` recusa subir com `OMNIRA_AI_API_KEY` e `OMNIRA_GEMINI_API_KEY` ambas definidas e diferentes (separação LAB/PROD sem gateway novo; sem fallback automático de PROD para credencial gratuita).

**Revisão independente do Codex (somente o diff após `47b5de25`), 4 rodadas.** Nenhum CRITICAL. Rodada 1: 2 MEDIUM (marcador malformado; dBm invertendo comparação correta) + janela de reautorização. Rodada 2: 1 HIGH (TOCTOU de `copilot.use` para membro direto) + 2 MEDIUM residuais. Rodada 3: sem HIGH novo, TOCTOU aceito como residual sem migration, 2 MEDIUM. Rodada 4: 1 MEDIUM (marcador formado por junção) → corrigido e testado (`TestMarkersFormedByTheRemovalAreRemovedToo`); rodada 5 não executada para este último ajuste de 6 linhas (coberto por teste). `CODEX_PLUGIN_EXECUTED` nas 4 rodadas; resultado bruto em `/data/cafegpt/omnira-hml/gemini/codex-review-result.md` (rodada 1).

**Custos (corrigidos; denominadores explícitos).** Preços usados: US$ 0,30 / 2,50 por 1 M de tokens (entrada/saída), publicados para `gemini-3.5-flash-lite`.
| Grandeza | Valor | Observação |
|---|---|---|
| **Custo cobrado (fatura Google)** | **US$ 0** | Free Tier; nenhuma cobrança possível |
| Equivalente no tier pago, **rodada final** | US$ 0,0572 | 143 883 tokens de entrada + 5 612 de saída; 59 registros: 55 liquidados, 4 liberados (cancelamento em G20), 1 negado antes do provedor (G22) |
| Equivalente no tier pago, **acumulado da missão** | < US$ 0,16 | 3 primeiras rodadas ≈ 0,085 + áudio/sondas < 0,01 + rodada final 0,057 |
| **Orçamento/saldo virtual** (guarda `ai_budget_limits.max_cost_usd`, equivalente pago) | teto US$ 8 por stack descartável (parada da bateria em US$ 7); saldo virtual da rodada final ≈ US$ 7,94; saldo virtual do teto de US$ 10 da missão ≈ US$ 9,84 | é contabilidade do produto para travar gasto no tier pago; a rodada final usou 0,7 % do teto de US$ 8. A linha "balance of the US$ 10 ceiling" que o orquestrador imprimia (US$ 9,9428) era este saldo virtual, e o script agora o rotula assim |
| **Orçamento financeiro** (autorização do dono: teto de US$ 10) | **saldo financeiro: US$ 10, intacto** | cobrança efetiva **US$ 0** (Free Tier); nada foi debitado. Não confundir com o saldo virtual abaixo |
| **Por chamada** | ≈ US$ 0,0010 | 0,0572 ÷ 55 liquidadas |
| **Por pergunta com modelo** | ≈ US$ 0,0023 | 0,0572 ÷ 25 turnos que chegaram ao modelo |
| **Por execução de jornada** | ≈ US$ 0,0025 | 0,0572 ÷ **23** jornadas (3 sem chamada: G19 revogada, G22 orçamento, G23 sem IA) |
| Por jornada que chamou o modelo | ≈ US$ 0,0029 | 0,0572 ÷ 20 |
O "US$ 0,0025 por jornada" anterior referia-se a **execução de jornada (23)** de uma rodada anterior, sem esse denominador escrito; não é custo por pergunta nem por usuário. Latência da rodada final (turnos com modelo): mediana 4,9 s, mínimo 0,7 s, máximo 23,3 s (Free Tier, host carregado); até 23,5 mil tokens de entrada (PDF/mídia). Sem SLA.

**HIGH residual antigo (tentativas de status, sem backfill):** aceitável tecnicamente **sem migration**, condicionado a não haver registros afetados, **confirmado**: 0 linhas em `ticket_external_status_attempts` em produção (somente leitura), `omnira-hl`, lab-sim e dev local. O risco permanece documentado (16.8); reavaliar se um ambiente novo tiver linhas.

**Chave Free Tier em produção (ocorrência):** `docs/ops/GEMINI-FREE-TIER-OCCURRENCE-2026-12-11.md`: 856 chamadas pela chave da plataforma (a do LAB) + ≈ 2 830 pela chave do próprio tenant (camada desconhecida), 2026-10-07 a 12-07, conteúdo operacional do próprio operador (grupos/conversas K3G); possibilidade de dado pessoal de terceiros **não excluída**. Mínimo para suspender só o processamento real de IA preservando o atendimento humano: `OMNIRA_AI_ENABLED=false` (+ recriar api/worker) e, por tenant, `enabled=false` na integração de IA. **Não aplicado**; depende de ordem expressa. Liberação para dados reais continua condicionada a validação comercial (tier pago, termos de dados) e de privacidade, chave PROD separada, sem fallback automático.

**GO/NO-GO atualizado:** **GO técnico** para continuar com Copiloto + IA real em **LAB/dados sintéticos** e para preparar o piloto controlado K3G (próximo objetivo: homologar CRM e WhatsApp reais). **NO-GO para dados reais** na chave atual (Free Tier, compartilhada). Fast-forward `fix/omnira-operational-readiness` → `integ/omnira-copilot-ops-readiness` **preparado, não executado** (candidato `2f7cd248` + este commit de documentação). Sem push, merge em main, tag ou deploy.

### 17.9 Decisões do dono no encerramento e integração (2026-12-11)
- **Integração local executada:** `integ/omnira-copilot-ops-readiness` avançou por fast-forward de `47b5de25` para **`274fd2e0`** (28 commits, 1 merge dentro do intervalo; ancestralidade, `git fsck`, build e árvore limpa conferidos; nenhum git em andamento nem outra worktree/processo no ramo). `fix/omnira-operational-readiness` preservada no mesmo commit. **Sem push, merge na main, tag ou deploy.** Commits de documentação posteriores a `274fd2e0` ficam só na branch de correção até nova autorização de fast-forward.
- **Homologação técnica do Copilot com Gemini real e dados sintéticos: ENCERRADA.** Não repetir o gate completo nem as 23 jornadas sem alteração relevante de código. Sem CP.10, funcionalidades novas, migrations preventivas ou refatorações amplas.
- **Sem backfill** das tentativas antigas de status: aceito (0 registros afetados nos ambientes verificados); sem migration.
- **HIGH residual de revogação do membro direto** (perde só `copilot.use` nos ms finais e recebe UMA resposta em curso): **aceito exclusivamente para homologação sintética e integração local; NÃO aceito definitivamente para produção.** Reavaliar antes de qualquer piloto com dados reais (a correção definitiva exige mudança no banco, que não está autorizada; o Codex não identificou correção atômica segura sem ela).
- **Bloqueio de dados reais** mantido para credenciais Free Tier **ou de modalidade desconhecida** (inclui a chave do próprio tenant da visão, cuja camada nunca foi verificada).
- **Evidências preservadas:** 856 chamadas pela chave da plataforma e ≈ 2 830 pela chave do próprio tenant (`GEMINI-FREE-TIER-OCCURRENCE-2026-12-11.md`). **Produção não alterada**; qualquer alteração (inclusive a suspensão mínima) só com autorização específica.
- **Poda automática de backup: permanece DESLIGADA.** **Lab-sim `jrn-4052942` preservado** (disponível em `127.0.0.1:8443`) para avaliação.
- **Revisão pontual do Codex** da última correção MEDIUM: ver 17.10 e 17.11.
- **Próxima etapa:** homologação operacional do K3G CRM e do WhatsApp, incluindo a medição do worker de saída.

### 17.10 Revisão pontual do Codex da última correção MEDIUM (2026-12-11)
- Escopo: somente `git diff 009cbe8d..2f7cd248 -- internal/` (marcadores formados pela própria remoção). Sem CRITICAL/HIGH. Laço termina (cada passagem encurta o texto). **Um MEDIUM residual:** `tidyAfterCitations` (remove `()` vazios) rodava DEPOIS do laço e podia formar um marcador (`[[re([[ref:x]])f:ticket:1]]` → `[[ref:ticket:1]]`, sem contar como inválido).
- **Corrigido** em `domain.go` (limpeza dentro do laço; só termina em texto sem `[[ref:` após a limpeza; `ResolveCitations` e `StripCitationMarkers`) com caso novo em `TestMarkersFormedByTheRemovalAreRemovedToo`. Testes apontados verdes (`go test ./internal/copilot/...`, vet, build); **gate e 23 jornadas não repetidos** (função pura, sem mudança de comportamento para texto sem marcador; ordem do dono).
- Esta correção (`e35a0344`) foi seguida da revisão final pré-integração pedida pelo dono, 17.11.

### 17.11 Revisão final pré-integração de `tidyAfterCitations` e fechamento do ciclo (2026-12-11)
Critérios do dono: (1) o laço termina; (2) marcadores formados pela própria limpeza são removidos; (3) referências legítimas funcionam; (4) nenhum marcador interno chega ao compositor; (5) processamento limitado e seguro. Revisão independente do Codex, somente do diff, em passagens pontuais, mais fuzz próprio descartável (200 000 entradas aleatórias, aninhamento de 5 000 níveis; nada deixou `[[ref:` e nenhuma saída ficou maior que a entrada).
- **Confirmados (1, 2, 3):** o laço termina (cada passagem remove pelo menos `[[ref:` e a limpeza só encurta o texto); marcadores formados pela limpeza são removidos e contados como inválidos; citações consultadas mantêm ordem e deduplicação e texto sem marcador sai idêntico.
- **DEFEITOS EFETIVOS (já existiam antes de `e35a0344`; corrigidos, cada um com teste):** o caminho de **edição de proposta** (`EditProposal`) não passava pelo filtro de marcadores (critério 4) → agora passa por `stripPayloadMarkers`; o primeiro limite do filtro era em bytes (texto multibyte escapava) e depois em runas contadas sem `TrimSpace` (preenchimento com espaços escapava) → desenho final **sem lacuna**: campo texto acima de 8 192 runas é **recusado** (`ErrBadRequest`), todo o resto é filtrado, então todo payload aceito foi filtrado.
- **SUGESTÕES (não são defeitos efetivos, NÃO tratadas):** (a) `scanMarkers` é O(n²) em entrada adversarial (`"[[ref:a "` repetido sem `]]`, ou aninhamento profundo): o texto do modelo é limitado a 900 tokens (≈ 4 KB; pior caso medido 21 ms a 4,5 KB) e os campos de proposta a 4 000 runas; sem cenário reproduzível dentro desses limites. (b) `map[string]any` poderia arredondar inteiros grandes: nenhum esquema atual de proposta tem campo numérico. (c) o teste de marcadores formados pela limpeza verifica `invalid >= 3`, não a contagem exata.
- **Gate e 23 jornadas Gemini não repetidos** (ordem do dono; a mudança é de filtro de texto, coberta por testes de unidade e de integração em PostgreSQL real do Copiloto, verdes).
- **Ciclo encerrado.** Homologação técnica do Copiloto com Gemini real e dados sintéticos: **ENCERRADA**. **Bloqueadores da liberação com dados reais (todos abertos):** (i) o HIGH de revogação do membro direto (perda só de `copilot.use` nos ms finais entrega UMA resposta em curso) **NÃO está definitivamente aceito**; segue como bloqueador do Copiloto com dados reais (aceito só para homologação sintética/integração local); (ii) credenciais Free Tier ou de modalidade desconhecida (inclui a chave do próprio tenant da visão); (iii) validação comercial e de privacidade (17.6). Evidências da ocorrência em produção preservadas. Poda de backup OFF. Lab-sim `jrn-4052942` disponível. Produção inalterada.
- **Próxima missão (exclusiva):** homologação operacional do K3G CRM e do WhatsApp, incluindo o comportamento do worker de saída. Dependências externas para iniciá-la: ver `docs/AI_HANDOFF.md`.
