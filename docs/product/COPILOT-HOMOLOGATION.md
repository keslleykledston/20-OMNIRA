# OMNIRA Copilot — consolidação e prontidão operacional (CP.01–CP.07)

Branch integradora: `integ/omnira-copilot-ops-readiness` (a partir de `integ/omnira-copilot-consolidation`, que consolidou `feat/omnira-copilot-workspace` sobre a main atual).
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
Branch `feat/omnira-copilot-product-experience` (base CP.08 `fdcc712e`, integrada em `integ/omnira-copilot-ops-readiness`); a UI visual foi escrita pelo Codex em `feat/omnira-copilot-px-ui` e mesclada; o Claude coordenou, integrou e commitou. **Nada enviado, mesclado, etiquetado ou implantado; nenhuma chave ligada em produção; nenhum dado real.** A aprovação visual final é do responsável do produto.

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
60 dias preservados; 180 só na K3G por configuração explícita; nenhuma mídia real apagada. Análises derivadas **sobrevivem** à purga do arquivo (`TestDerivedAnalysisSurvivesTheFilePurge`, PG real). Backup de mídia (retenção operacional 90 dias) **não poda arquivo sob legal hold**: a lista vem de `scripts/sql/held-media-paths.sql` (PG real, `held_media_paths_integration_test.go`), é lida **de novo imediatamente antes de cada poda** (achado HIGH do Codex: hold criado durante a cópia/upload; teste `late hold`, que falha no script antigo, `scripts/test-backup-media.sh` 59/59) e lista desconhecida ⇒ nada é podado. **Riscos residuais honestos:** (1) sobra uma janela de milissegundos entre a releitura e a remoção; (2) a lista só inclui arquivos ainda não purgados na origem — um hold criado **depois** que a origem foi purgada não protege a cópia que só o backup ainda tem (a cópia envelhece pela regra de 90 dias); (3) `quarantine/` e `outbound/` não entram no backup de mídia; (4) para reter 180 dias da K3G no backup é preciso `MEDIA_BACKUP_RETENTION_DAYS` ≥ 210 — decisão do dono.

### 14.8 Provedor de IA (item 13) — `docs/product/COPILOT-GEMINI-PROVIDER.md`
O OMNIRA envia mídia **sempre inline** (nunca Files API); só pago; sem cache explícito, grounding nem `store`; 55 dias de log de abuso no provedor; sem residência garantida na API Developer; Vertex AI regional é o caminho para ZDR/DPA/UE-BR. Pontos `[NAO CONFIRMADO]` listados no documento.

### 14.9 Capacidade (item 14)
Ganhos do CP.08 mantidos (leituras do CRM do assistente soltam a conexão; R9 passou de novo no gate: `idle in transaction` = 0 durante o CRM). Escrita no CRM segura 1 conexão por design. Limites **por processo**: 20 perguntas/min por pessoa (N réplicas ⇒ N×; o orçamento em PostgreSQL é o teto), `OMNIRA_COPILOT_CRM_CONCURRENCY` ≤ metade do `pool_max_conns`, drenagem de 10 s. **Novo:** 1 conexão PostgreSQL dedicada ao `LISTEN` por processo da API — dimensionar `pool_max_conns` e o `max_connections` do servidor com `réplicas × (pool + 1)`. Piloto: 1–2 réplicas, `pool_max_conns` ≥ 2× `CRM_CONCURRENCY` + 1.

### 14.10 Evidência visual (item 15) — Codex, capturas reais
`omnira-evidence/copilot/cp09/` (`captures-run/captures/<viewport>/NN-nome.png`): 1280×720, 1440×900, 1920×1080 e 390×844; Workspace do Tenant e do Hub, Copiloto aberto/recolhido/expandido, Contexto, lista e linha do tempo de chamados, resposta estruturada com fontes, proposta e concluída, falha ("assuma o atendimento"), análise multimodal, fonte→mensagem, grupo e revogação. Stack real, dados **sintéticos realistas** (sem códigos de jornada na UI), simuladores de Gemini/CRM/WhatsApp. Antes/depois: `run1/screens/` (fase 1, CP.09 início) × `captures-run/` (fase 2). Nenhum mockup.

### 14.11 Gates e GO/NO-GO (CP.09)
| Gate | Commit | Resultado |
|---|---|---|
| `go build ./...`, `go vet ./...` | `4c32e103` | PASS (`gofmt` aponta só 2 arquivos pré-existentes fora do delta) |
| Unitários Go dos pacotes tocados (copilot, hub, media, tenancy, tickets, retention) | `4c32e103` | PASS |
| Integração Go, `scripts/test-integration.sh` sem argumentos (PostgreSQL/NATS reais; migrations 243/244 up/down/up incluídas) | `4c32e103` | **50 de 50 `ok`** (`cp09/gates/integration.log`) |
| `tsc --noEmit` | `4c32e103` | PASS |
| Vitest completo | `e5ec5122` (UI do Codex integrada; depois só mudou teste/doc/script) | **150 arquivos, 1581 testes PASS** |
| Jornadas de navegador `--copilot` (duas fases) + R1–R9 de 2 réplicas + CJ28 | `e5ec5122` (Go e web idênticos aos de `4c32e103`; depois só mudaram `scripts/backup-omnira-media.sh`, specs de captura e docs) | **CJ00–CJ28 PASS, CJ20 (rollback por chaves) PASS, R1–R9 PASS** (`cp09/final/`); 5 ignorados por desenho (`real-gemini`/capacidade) |
| Backup de mídia (`scripts/test-backup-media.sh`) | `a02a7a0b` | **59/59** (o teste `late hold` falha no script antigo) |
| Capturas reais 4 viewports | `4c32e103` | 4/4 PASS (`cp09/captures/`) |
Histórico honesto: a primeira rodada completa teve 3 falhas **no meu spec de capturas** (passes sucessivos na mesma stack acumulam estado: atendimento preso ao agente do Hub, texto de proposta idempotente, `getByText().first()` acerta item oculto no celular); corrigidas no spec — nenhuma expectativa de produto foi relaxada. CJ21/CJ23 do CP.08 e a lacuna de claim foram corrigidos por provas, não por afrouxamento.
Codex independente (CP.09): `adversarial-review --base fdcc712e` → 1 **HIGH** (backup × legal hold, janela entre a lista e a poda) **corrigido** (lista relida antes de cada poda; resíduo de milissegundos documentado em 14.7). Nenhum outro achado. **Não** houve segunda rodada do Codex sobre a correção (revisão por mim + teste que falha no código antigo). A revisão visual do Codex foi a implementação da fase 2 sobre capturas reais; a aprovação visual final é do responsável do produto.

**GO/NO-GO (CP.09):** *GO* para homologação interna controlada **com todas as chaves desligadas** e para continuar a validação do responsável do produto sobre as capturas. **NO-GO** para ligar em produção enquanto estiverem pendentes: Gemini real, CRM real e WhatsApp real (13.11), aplicação do `proxy_read_timeout` ≥ 120 s no Nginx público (P5) e decisões do dono abaixo. Nenhuma alteração em produção, nenhuma mídia real apagada, nenhum push/merge/tag/deploy.

### 14.12 Lista única do que depende do usuário (substitui 13.11 onde divergir)
1. **Gemini:** arquivo da chave (modo 600; projeto **pago**), modelo, preço publicado e teto de orçamento (decisão sobre retenção do provedor: inline + chave paga, ou Vertex regional — `COPILOT-GEMINI-PROVIDER.md`).
2. **K3G CRM:** credencial dedicada de escopo mínimo (6.5), empresa piloto e chamado de teste.
3. **WhatsApp:** número de teste, grupo exclusivo, ≥ 2 participantes, WAHA de homologação, allowlist.
4. **Decisões:** (a) aprovação visual das capturas (e do acento: azul `#1683FF` × "Graphite Teal"); (b) 180 dias na K3G ⇒ `OMNIRA_RETENTION_MEDIA_FROM_POLICY` + `MEDIA_BACKUP_RETENTION_DAYS` ≥ 210, ou aceitar a lacuna do backup; (c) manter/apagar análises e transcrições; (d) aceitar o resíduo do legal hold no backup (ms; hold posterior à purga da origem não protege a cópia).
5. **Infra:** Nginx público (`deploy/nginx/omnira-copilot-timeouts.conf`), ≥ 10 s ao orquestrador antes do SIGKILL, `pool_max_conns` ≥ `réplicas × (pool + 1)` (1 conexão extra de LISTEN por processo) e `CRM_CONCURRENCY` ≤ metade do pool.
6. **Ordem explícita** para qualquer push/merge/tag/deploy (nada foi feito).
