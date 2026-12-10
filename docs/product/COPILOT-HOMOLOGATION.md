# OMNIRA Copilot — consolidação e prontidão operacional (CP.01–CP.07)

Branch integradora: `integ/omnira-copilot-ops-readiness` (a partir de `integ/omnira-copilot-consolidation`, que consolidou `feat/omnira-copilot-workspace` sobre a main atual).
**Sem push, sem merge na main, sem tag, sem deploy, sem alteração de produção.** Vocabulário do ADR-0036: IMPLEMENTED / NOT WIRED / UNIT, POSTGRES, HTTP, E2E VERIFIED / BLOCKED.
Complementa `COPILOT-WORKSPACE-STATUS.md` (história da homologação 2026-12-09), `COPILOT-RETENTION-POLICY.md` e `COPILOT-WORKSPACE-API-CONTRACT.md`.

> **O Copiloto NÃO está declarado "integralmente homologado".** Falta, por ordem de importância: (1) uma passagem com **WhatsApp real** e dados de cliente (nunca feita); (2) Gemini real
> **sobre o laço do navegador** (o Gemini real foi exercitado por testes de integração com dados sintéticos; as jornadas de navegador usam o simulador); (3) CRM real com a credencial de
> escopo mínimo (a credencial usada na homologação tem origem desconhecida — ver "Credencial dedicada"); (4) medição com várias réplicas da API. Ver "Pendências externas".

## 1. O que mudou nesta missão

| Item | Resultado |
|---|---|
| CP.01 consolidação | Branch integradora a partir da main; migrations 208–242 sem número duplicado (Copilot = 237 workspace, 238 `copilot.use`, 239 retenção, 240 varreduras de mídia, 241 acesso delegado, 242 prazo de mídia explícito); teste de integração completo no commit final (seção 5). |
| CP.02 retenção única | Varreduras de mídia (inbound, grupos, saída enviada) passam a ler o prazo **da política do tenant** quando `OMNIRA_RETENTION_MEDIA_FROM_POLICY=true` **e** a organização salvou o prazo de mídia explicitamente (migration 242; ver "Retenção de mídia — decisão do dono"); **desligada** (padrão), ou sem prazo explícito, o prazo legado de 60 dias é exatamente o de antes. Retenção legal protege **sempre**, nos dois modos. Cada arquivo é reconferido sob o lock consultivo por tenant (`PurgeFile`) imediatamente antes de remover (achado HIGH do Codex, corrigido com teste que falha sem a correção). Nenhuma exclusão é propagada ao CRM. **Não ativado em produção.** |
| CP.03 Copiloto no Hub | O mesmo Copiloto, por delegação (`X-Omnira-Acting-As: hub:<id>`): chave `copilot.use` delegável (migration 241), políticas RLS próprias do contexto delegado + trava restritiva por tenant, revalidação a cada linha (inclusive na confirmação), auditoria com agente + Hub + tenant efetivo. Sem segundo Copiloto, sem membership artificial, sem bypass de RLS. Preset `copiloto` no Hub. Padrão **desligado** (`OMNIRA_COPILOT_DELEGATED_ENABLED`). |
| CP.04 multimodal sob demanda | Ferramenta `inspect_media`: o modelo pede UM arquivo da conversa atual (máx. 2 por resposta); só arquivo liberado (limpo); recusa quarentena/infectado/outra conversa; tetos de MIME/tamanho; vai ao provedor só naquela resposta, nunca ao cliente; conteúdo tratado como dado. Padrão **desligado** (`OMNIRA_COPILOT_MEDIA_ENABLED`). **Achado da jornada de navegador, corrigido:** essa chave tinha campo e consumidor mas **nenhuma linha que a lesse do ambiente** — a mídia nunca poderia ser ligada (teste `TestCopilotAndRetentionSwitches…`). |
| CP.05 jornadas | 21 jornadas (CJ00–CJ20) em navegador real (Chromium) contra backend real; seção 4. |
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
| CJ21 | caixa unificada: agente do Hub abre o atendimento privado da empresa A na lista "Todas as operações"; pergunta com fonte, consulta de chamado, proposta + confirmação | 2 — **escrita, não executada** |
| CJ22 | grupo empresarial delegado: sem `group.read` recusado; com `group.read` abre com o contexto do grupo | 2 — **escrita, não executada** |
| CJ23 | revogação com a aba aberta (leitura e escrita fecham) e troca de atendimento com resposta em voo (não vaza) | 2 — **escrita, não executada** |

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
- Não medido: SIGTERM durante confirmação (ficou como risco residual R5).

### 6.4 Outras verificações

| Item | Resultado |
|---|---|
| Limite de perguntas (20/min/usuário) e `ErrBusy` | **por processo**: com N réplicas vira N×20. O teto real é o orçamento de IA (reservas em PostgreSQL, compartilhadas) — CJ15/CJ16. Não medido com 2 réplicas. |
| Orçamento entre processos | reservas em `ai_budget_*` no PostgreSQL ⇒ compartilhado entre réplicas (por construção; não medido com 2 réplicas) |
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
| P5 | `proxy_read_timeout` no Nginx público | infra |
| R1 | Duração de áudio/vídeo só é limitada por tamanho em bytes | aceito |
| R2 | Limite de 20/min por processo (N réplicas ⇒ N×) | aceito; orçamento é o teto |
| R3 | ~~Painel web não cobre o alvo da caixa unificada do Hub~~ **coberto** (item aberto na caixa do Hub e linha aberta da lista "Todas as operações"). Resta: provado só por Vitest (item da caixa do Hub, atrás das duas opções do navegador) e por jornadas **escritas e ainda não executadas** (CJ21–CJ23, lista "Todas as operações"); nenhuma jornada do harness chega à visão de texto `HubInboxPage` (a concessão do harness tem contexto completo ⇒ abre o workspace). Padrão continua **desligado** | executar `--copilot` |
| R4 | (resolvido) O cartão mostra o bloco `media_sweep` | — |
| R5 | SIGTERM durante confirmação e 2 réplicas não medidos | a medir antes do primeiro piloto multi-réplica |
| R6 | `statement_timeout` e `public.*` nas funções de 239 | LOW |

## Retenção de mídia — decisão do dono

Decidido: (a) as instalações existentes **preservam os 60 dias**; (b) o prazo é **configurável por organização**; (c) para a K3G (K3G_Solutions) **180 dias** é a referência inicial, **só por configuração explícita**; (d) **não** aplicar 180 dias a todos; (e) **retenção legal prevalece sempre**.
Implementado (migration 242): a política só vale para quem **salvou** o prazo de mídia (`media_days_explicit`); sem isso, mesmo com a chave ligada, vale 60. `GET /retention` mostra `media_sweep` (prazo efetivo e origem `legacy_60d` | `policy`); simulação e varredura usam a mesma regra.
Falha parcial banco × armazenamento provada nas três varreduras (um arquivo preso deixou de bloquear os demais). Inventário de derivados (transcrições/análises **permanecem**; nada propaga ao CRM; backups expiram à parte) e o que depende do dono: `docs/product/COPILOT-RETENTION-POLICY.md`, seção "Retenção de mídia (arquivos) — decisão do dono".

## 12. GO / NO-GO por ambiente

| Ambiente | Decisão | Condição |
|---|---|---|
| Dev local (descartável) | **GO** | já em uso pelas jornadas |
| Homologação (tenant de teste, flags ligadas só ali, dados sintéticos) | **GO condicional** | itens 1–4 da seção 9; CRM de teste |
| Produção piloto interno (K3G Solutions, número de teste) | **NO-GO até P1, P2, P3 e P5**; depois GO supervisionado (LIMITED_INTERNAL_PRODUCTION) | ordem do dono; ativação pela seção 9 |
| Produção geral / clientes reais | **NO-GO** | fora de escopo; exige gate formal |
