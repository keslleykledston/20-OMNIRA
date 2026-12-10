# OMNIRA Copilot Workspace — estado, ativação e riscos

> **Estado consolidado e atual: `COPILOT-HOMOLOGATION.md`** (CP.01–CP.07: Copiloto no Hub, mídia sob demanda, retenção única, jornadas de navegador, capacidade, GO/NO-GO). Onde este arquivo divergir dele (delegação, multimodal, painel quando o Hub atua), vale o `COPILOT-HOMOLOGATION.md`.

Branch: `feat/omnira-copilot-workspace` (a partir da RC1 `47585b2c`). **Sem merge na main, sem push, sem deploy.** Vocabulário do ADR-0036:
IMPLEMENTED / NOT WIRED / UNIT, POSTGRES, HTTP, E2E VERIFIED / BLOCKED. A primeira versão foi medida só com CRM e modelo de fixture; a
**homologação controlada de 2026-12-09** (seção abaixo) acrescentou chamadas reais ao Gemini (dados sintéticos, ≈ US$ 0,013 estimados) e duas escritas **privadas** reais no CRM
(empresa K3G Solutions, chamado de teste 28677), uma política de retenção por tenant e revisão do Codex de verdade.

## O que existe

| Parte | Estado | Evidência |
|---|---|---|
| Navegador de chamados da empresa (lista com escopo ativos/histórico/todos, paginação, detalhe com linha do tempo e anexos) — `GET …/crm/tickets`, `…/crm/tickets/{id}` | IMPLEMENTED, POSTGRES VERIFIED (fixture CRM); formato lido do CRM real em 2026-12-09 (somente leitura) | `TestCopilotTicketBrowser…` (7 subtestes), `docs/product/COPILOT-WORKSPACE-API-CONTRACT.md` §1 |
| Coerência do roteamento (conversa assumida por pessoa não aparece como "na fila/aguardando") | IMPLEMENTED na leitura (`conversation_routing.go`), POSTGRES VERIFIED | `TestConversationRoutingViewReportsAHeldConversationAsAssigned` |
| Porta de chat provider-neutral + adaptador Gemini (texto, JSON schema, function calling, `thoughtSignature`) + guarda de orçamento (`WrapChat`) | IMPLEMENTED, UNIT VERIFIED (sem rede). **Chamada real: HOMOLOGADA 2026-12-09** (texto, imagem, PDF, áudio, vídeo curto, saída estruturada, function calling, erro, orçamento; ver abaixo) | `internal/ai/adapters/gemini_chat_test.go`, `internal/aiusage/…` |
| Serviço do Copiloto (laço de ferramentas limitado, fontes citáveis, incerteza, propostas) | IMPLEMENTED, UNIT VERIFIED com modelo roteirizado | `internal/copilot/application/service_test.go` (injeção, escopo, hash, incerteza, orçamento, replay, laço limitado) |
| API: `copilot/status`, `session` (GET/DELETE), `messages`, `proposals/{id}/edit|confirm|cancel` | IMPLEMENTED, POSTGRES + HTTP VERIFIED | `TestCopilotPrivateSessionToolsAndProposalsOnRealPostgres` |
| Privacidade: sessão/mensagens/propostas só do autor (RLS `user_id = current_user_id()`, FORCE, sem leitura de system admin) | POSTGRES VERIFIED | mesmo teste + `internal/platform/db` (RLS completeness) |
| Execução de propostas confirmadas (novo chamado, follow-up, status no chamado ativo) pelos serviços existentes | IMPLEMENTED, POSTGRES VERIFIED contra CRM de fixture | `TestCopilotConfirmedProposalsRunThroughTheTicketServices` |
| Painel "OMNIRA Copilot" (Contexto \| Chamados \| Copiloto; recolhido/normal/expandido) atrás de flag; painel antigo preservado | IMPLEMENTED, UNIT (Vitest, 1525 testes) + E2E-MOCK VERIFIED (API mockada) nas 4 resoluções + celular | `web/e2e/copilot-visual.spec.ts`, capturas em `/data/cafegpt/tmp/omnira-evidence/copilot/screens-after/` |

| Política de retenção por tenant (config, simulação, retenção legal, apagamento guardado só da memória privada do Copiloto) — migration 239 | IMPLEMENTED, POSTGRES + HTTP VERIFIED; apagamento automático **desligado** | `docs/product/COPILOT-RETENTION-POLICY.md`, `TestRetention…` |
| Cartão "Retenção de dados" em Configurações | IMPLEMENTED, UNIT + E2E-MOCK VERIFIED | `web/src/__tests__/RetentionCard.test.tsx`, `web/e2e/retention-visual.spec.ts` |

## Como ligar / desligar

Backend (`omnira-api`), tudo **desligado por padrão**:

| Variável | Efeito |
|---|---|
| `OMNIRA_COPILOT_WORKSPACE_ENABLED=true` | liga o assistente. Exige IA da plataforma pronta (`OMNIRA_AI_ENABLED`, provedor `gemini`, chave, orçamento — `OMNIRA_AI_REQUIRE_BUDGET` continua `true`: sem orçamento/preços a IA paga é recusada). |
| `OMNIRA_AI_MODEL_COPILOT_CHAT` | modelo só do Copiloto (padrão: `OMNIRA_AI_MODEL`). Não invente nome de modelo. |
| `OMNIRA_COPILOT_TIMEOUT_SECONDS` | limite de UMA chamada do laço de ferramentas (padrão 45). |

Sem a flag as rotas existem, mas `copilot/status` responde `disabled` e **nada vai a um modelo**. O navegador de chamados (`crm/tickets`) não depende da flag.

Frontend: painel novo só com `localStorage['omnira.copilot.panel']='1'` ou build com `VITE_COPILOT_PANEL=1`. Quem age pelo Hub: com `omnira.copilot.delegated` (opt-in do navegador) e a chave delegada ligada, o agente entra na instância e usa o **mesmo** painel (CJ02); sem isso mantém o painel antigo.

Permissão: `copilot.use` (migration 238), concedida por padrão a todo papel que já tem `conversation.claim`; o admin pode retirá-la de um papel. **Delegável a partir da migration 241 (CP.03)**, com `OMNIRA_COPILOT_DELEGATED_ENABLED` (padrão desligado) e o preset `copiloto` do Hub.

**Reversão:** desligar as duas flags devolve o painel antigo e para qualquer chamada a modelo. As migrations 237/235 são aditivas (há `down`); as tabelas `copilot_*` podem ficar vazias.

Ordem sugerida para um piloto (depende do dono): (1) migrations; (2) deploy com flags desligadas; (3) ligar a flag só no tenant de teste K3G Solutions com um número de teste; (4) uma pergunta real com chave Gemini autorizada e orçamento definido; (5) conferir fontes, propostas e auditoria.

## Segurança (o que é estrutural, não promessa do prompt)

- O modelo **nunca** escolhe tenant, empresa ou conversa: vêm do servidor (`Env`); argumentos de ferramenta com campo desconhecido são rejeitados.
- Ferramentas de leitura rodam como o agente (RLS + escopo de fila) numa sessão curta; **nenhuma transação fica aberta durante a chamada ao modelo** (`ReleaseSession` antes do laço).
- Texto de cliente/CRM/transcrição entra como dado não confiável (sanitizado; texto com cara de instrução é marcado "dado, não ordem").
- Escrita só por **proposta**: `propose_*` apenas grava uma proposta; confirmação humana ligada ao hash do conteúdo exato e à empresa; editar recalcula o hash; `uncertain` nunca é reexecutado; chave de idempotência derivada da proposta (segunda confirmação não escreve de novo).
- O executor só age no chamado **ativo do atendimento** (o mesmo que os serviços de nota/follow-up/status escolhem; o id esperado também vai no comando e é conferido dentro do serviço). Qualquer outro chamado da empresa — inclusive um vinculado e já encerrado — fica somente leitura (`capabilities` = chamado ativo).
- Auditoria guarda só contagens e ids (nunca texto da pergunta/resposta).
- Rotas do Copiloto **são delegáveis** desde a migration 241 (CP.03; RLS própria do contexto delegado e revalidação a cada linha — ver `COPILOT-HOMOLOGATION.md` §3). O navegador de chamados segue `ticket.read`/`ticket.create`.

## Limites conhecidos e riscos residuais

1. **Gemini real: exercitado** na homologação (abaixo). Achados reais já corrigidos: chave inválida volta HTTP 400 `API_KEY_INVALID` (mapeada para não autorizado); marcadores de fonte deixavam pontuação órfã. A chave usada não prova o plano pago/gratuito (não observável); preço assumido é o publicado do modelo.
2. **Multimodal sob demanda (CP.04, atrás de `OMNIRA_COPILOT_MEDIA_ENABLED`, desligado):** o modelo pode pedir UM arquivo liberado da conversa (`inspect_media`); sem a chave, só o que o pipeline já analisou (`get_media_analysis`). Sem vídeo automático; duração de áudio/vídeo só é limitada por tamanho. Ver `COPILOT-HOMOLOGATION.md`.
3. **Propostas não executáveis hoje:** nota interna da conversa (`internal_note`) e vincular chamado existente (`link_ticket`; `capabilities.link=false`). Confirmar responde 501 `not_enabled`; reply_draft só vira rascunho no compositor e nunca é enviado.
4. **Chamados:** busca textual é só dentro da página lida (`q_scope:"page"`; o CRM não prova busca); o catálogo de status é o K3G (1–6) e o campo é digitado como código; sem streaming; edição de proposta usa `window.prompt` com JSON (UX crua).
5. **Limite de taxa** (20 perguntas/min/usuário) é por processo; com mais de uma réplica da API vira 20×N. Orçamento do `aiusage` continua sendo o teto real.
6. **CRM real:** exercitado em 2026-12-09 (abaixo). Não exercitado ao vivo: resultado incerto (provado só com fixture), notificações no lado do CRM (não observáveis daqui), exclusão (proibida). A credencial usada tem origem desconhecida: **pedir uma chave de serviço dedicada, de permissão mínima, antes de produção.**
7. **Revisão independente:** primeira rodada por agente Claude (Codex sem créditos na época); em 2026-12-09 o Codex voltou e rodou de verdade (adversarial-review da branch inteira + revisão visual) — ver abaixo.
8. **Jornadas de aceite:** cobertas por teste as de privacidade, isolamento por conversa/empresa, replay, hash, permissão, estado desligado, orçamento, injeção, laço limitado, escopo de ferramentas, não-vinculado e execução única. As que dependem de modelo real, CRM real, áudio/imagem/PDF/vídeo ou de dois navegadores ficam **NÃO EXECUTADAS**.

## Revisão independente

### Rodada 1 (agente Claude; Codex indisponível na época — `CODEX_PLUGIN_NOT_EXECUTED`)

Revisão de segurança/autorização/IA feita por um agente Claude separado, somente leitura, sobre o diff da branch. Achados e destino:

| # | Achado | Destino |
|---|---|---|
| H1 | O executor aceitava qualquer chamado vinculado (até fechado/antigo), mas os serviços escrevem no chamado **ativo**: a confirmação podia cair em outro chamado; o painel oferecia ações em chamados que não são o ativo | **Corrigido**: executor e `capabilities` usam o chamado ativo; `ExpectedExternalTicketID` nos comandos de follow-up e status, conferido no serviço (`ErrActiveTicketChanged`). Teste: chamado vinculado e encerrado → falha sem enviar nada. |
| H2 | A confirmação mostrava só o título (280 caracteres, vindo do modelo, não refeito na edição) e não a visibilidade do follow-up | **Corrigido**: o título é feito pelo servidor a partir do payload (também na edição); o cartão e o diálogo mostram o conteúdo inteiro e a visibilidade (PÚBLICO destacado); a instrução proíbe copiar conteúdo interno/privado e prefere `private=true`. |
| M1 | `company_id` não era validado contra as empresas da conversa no Ask nem no novo chamado | **Corrigido**: `CompanyAllowed` no Ask e na confirmação (409 `context_changed`). Teste: empresa de outro cliente do tenant → 409. |
| M2 | Confirmação não amarrava o hash na transição; execução usava o contexto do cliente; `executing` podia ficar preso | **Corrigido**: `BeginExecution` exige o hash confirmado; a execução e o registro do resultado usam contexto desligado do cliente (timeout 2 min); `executing` antigo vira `uncertain`; erro de tempo vira `uncertain`. |
| M3 | Conexões aninhadas (sessão da request + sessão curta) e transação aberta durante chamadas ao CRM; sem limite de perguntas simultâneas | **Corrigido em parte**: a sessão da request é liberada logo após a autorização em todo handler; uma pergunta por pessoa por vez (`ErrBusy`→429). **Residual:** as ferramentas de CRM e o executor ainda mantêm uma transação curta aberta durante o HTTP ao CRM (igual às rotas de chamado existentes); o limite de uma pergunta por pessoa e o orçamento seguram o uso do pool. |
| LOW | FK composta; `safeText` em strings do CRM; auditoria de edição e hash; `Clear` preservava rastro de escrita incerta; mensagens de erro cruas | **Corrigido** (migration 237 ajustada, ainda não aplicada em lugar nenhum). |
| LOW | Sem retenção (TTL) das mensagens do Copiloto (LGPD) | **Aberto** — decisão do dono (prazo). |
| LOW | `ctx` ainda carrega o querier já liberado | **Aberto** (nenhum caminho o usa; verificado pelo revisor). |
| LOW | Limite de taxa por processo | **Aberto/documentado** (limite real: uma pergunta por pessoa + orçamento fail-closed). |
| LOW (web) | Estado de rascunho/envio não era zerado ao trocar de contexto | **Corrigido** (estado transitório zerado no efeito de troca; 429/409 tratados). |

Sem achado de isolamento/RLS, segredos, adaptador Gemini nem "Usar como rascunho" (nunca envia).

### Rodada 2 (Codex real, 2026-12-09: adversarial-review do diff inteiro + revisão visual + nova revisão das correções)

Veredito inicial: *needs-attention*. Evidência: `/data/cafegpt/tmp/omnira-evidence/copilot/codex/review-1.result.md`.

| # | Achado | Destino |
|---|---|---|
| HIGH | O apagamento de retenção podia ignorar uma retenção legal criada durante a execução (lista de holds lida antes e usada depois) | **Corrigido**: lock consultivo por tenant compartilhado entre criar retenção (gatilho) e apagar; teste `TestRetentionErasureWaitsForAHoldBeingCreated` falha sem a correção e passa com ela. |
| MEDIUM (rodada 2 do Codex) | Desligar `enforcement_enabled` podia não interromper um lote que já tinha lido a chave | **Corrigido**: o apagamento pega o lock antes de ler a chave; alterar a política também o pega (gatilho); teste `TestRetentionErasureWaitsForTheEnforcementSwitchBeingTurnedOff`. |
| HIGH (rodada 3 do Codex) | O corte de data era calculado antes do lock: alongar o prazo da política no meio do caminho ainda apagava com o prazo antigo | **Corrigido**: sob o lock a função usa o mais antigo entre o corte recebido e o da política atual; teste `TestRetentionErasureUsesThePolicyCurrentUnderTheLock`. |
| MEDIUM (rodada 4) | O apagamento podia remover uma sessão cuja proposta acabava de passar a `executing` (transição sem lock na sessão) | **Corrigido**: gatilho `copilot_proposals_guard_session` (share lock) + seleção `FOR UPDATE SKIP LOCKED` com reconferência das propostas depois de travar; teste `TestRetentionErasureSkipsASessionWhoseProposalIsStartingToExecute`. |
| MEDIUM (rodada 5) | Deadlock possível entre confirmação (segura a proposta, quer a sessão) e apagamento (segura a sessão, cascata quer a proposta) | **Corrigido**: o apagamento trava as propostas com `SKIP LOCKED` e deixa de lado a sessão se alguma estiver em uso; teste `TestRetentionErasureDoesNotDeadlockWithAConfirmation` (falha sem a correção). |
| MEDIUM (rodada 3) | `retention_report` (simulação) lê os holds sem o lock e pode registrar elegibilidade que um hold recém-criado invalida | **Aceito e documentado**: é um retrato consultivo; só o apagamento (irreversível) é serializado e relê tudo sob o lock. |
| MEDIUM | O teto de mídia do Gemini (18 MiB brutos) estourava os 20 MB do corpo após base64 | **Corrigido**: mídia bruta ≤ 13 MiB e teto de 19,5 MB no corpo serializado antes de enviar; teste de unidade. |

## Homologação controlada (2026-12-09)

Evidência fora do Git: `/data/cafegpt/tmp/omnira-evidence/copilot/` (nenhuma credencial nela). Testes com portão por variável de ambiente (não rodam em CI): `internal/ai/adapters/gemini_live_homolog_test.go`, `internal/hub/adapters/copilot_live_gemini_integration_test.go`, `internal/hub/adapters/copilot_live_crm_integration_test.go`.

**Gemini real** (modelo `gemini-3.5-flash-lite`, só dados sintéticos, sem conversa real, sem processamento automático): texto, chat, imagem, PDF, áudio, vídeo curto, saída estruturada, function calling, injeção em resultado de ferramenta, chave inválida e modelo desconhecido (erros mapeados), e o Copiloto completo com o guarda de orçamento (pergunta fundamentada com fontes, injeção + proposta de follow-up sem mudança de status, isolamento de outra conversa, bloqueio por orçamento sem consumo, falha de provedor sem reserva aberta). Consumo estimado total ≈ **US$ 0,013** (teto autorizado US$ 2); latências de 0,2 s a 11 s.

**CRM real** (K3G Solutions, chamado 28677, **somente escritas privadas**): autenticação com chave opaca, leitura de chamado e linha do tempo, follow-up privado, anexo sintético, `followupId` persistido, reconciliação, segunda confirmação sem duplicar, auditoria, 0 mensagens ao cliente. Não exercitado: resultado incerto ao vivo, notificações do CRM, exclusão. As duas notas privadas levam o prefixo `[OMNIRA COPILOT — HOMOLOGAÇÃO]`; o título do chamado 28677 ("Reuniao WINK Telecom") não foi alterado: o CRM só recebeu as notas privadas.

**Revisão visual do Codex** (`codex/visual-1.result.md`): 2 × P2 — Contexto abria rolado para baixo e o X do drawer colidia com os controles de tamanho do painel — **corrigidos** (rolagem só no Copiloto; sem controles de tamanho dentro do drawer). Capturas novas, incluindo CRM indisponível, Copiloto desabilitado, busca de empresa e proposta confirmada (diálogo com o conteúdo inteiro), em `/data/cafegpt/tmp/omnira-evidence/copilot/screens-after-hml-2/`. Não verificado visualmente: grupo com vários participantes.
