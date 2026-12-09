# Conversation Intelligence — operação (ADR-0017)

Tópicos (assuntos), roteamento, resumos, política de ticket, handoff privado, leitura de imagem/PDF, copiloto e gateway de
ferramentas. **Tudo que age sozinho nasce desligado.** Nada disto roda em produção sem autorização explícita do dono.

## Flags (variáveis de ambiente do api e do worker)

| Variável | Padrão | O que liga |
|---|---|---|
| `OMNIRA_TOPIC_THREADS_ENABLED` | **true** | tópicos e API manual (sem IA, sem automação) |
| `OMNIRA_TOPIC_AUTO_ROUTING_ENABLED` | false | o roteador determinístico passa a vincular mensagens (desligado: só registra o que faria — modo simulação) |
| `OMNIRA_TOPIC_AI_ROUTING_ENABLED` | false | IA propõe tópico **em sombra** (nunca aplica) |
| `OMNIRA_TOPIC_SUMMARIES_ENABLED` | false | geração automática de resumo por tópico (a API manual existe sempre que houver modelo) |
| `OMNIRA_AUTO_TICKET_POLICY_ENABLED` | false | adota o ticket ativo sem dono / abre ticket quando a conversa não tem (nunca um segundo simultâneo) |
| `OMNIRA_PRIVATE_HANDOFF_ENABLED` | false | convites de handoff privado e o resgate no pipeline |
| `OMNIRA_MULTIMODAL_ANALYSIS_ENABLED` | false | leitura de imagem/PDF com a chave Gemini **do próprio tenant** (opt-in dele) |
| `OMNIRA_COPILOT_ENABLED` | false | rascunho de resposta (só sugere; nunca envia) |
| `OMNIRA_AI_TOOL_GATEWAY_ENABLED` | false | gateway de ferramentas com política e aprovação humana |
| `OMNIRA_AI_MODEL_TOPIC_CLASSIFY` / `_TOPIC_SUMMARY` / `_COPILOT` | `OMNIRA_AI_MODEL` | modelo por tarefa |

O `docker-compose.yml` precisa repassar as variáveis ao api e ao worker (decisão do dono); sem isso valem os padrões seguros.
Falha de provedor, ausência de modelo ou worker parado **nunca** impede ingestão, resposta, ticket manual ou tópico manual.

## Ordem sugerida de ativação (cada passo só com evidência do passo anterior)

1. Aplicar migrations 000063–000070 (backup antes; cada `down` foi provada com `scripts/test-migration-roundtrip.sh`).
2. `TOPIC_AUTO_ROUTING` ligado **depois** de olhar a simulação: `GET /api/v1/tenants/{t}/intelligence/evaluation?days=7` mostra, sem
   conteúdo, decisões e a taxa de sobrescrita por pessoas (`router.override_rate`).
3. `TOPIC_AI_ROUTING` (sombra): acompanhar `ai_shadow.agreement_rate` por faixa de confiança antes de qualquer promoção.
4. Resumos, política de ticket, handoff, copiloto, gateway: um de cada vez, observando `summaries.correction_rate`, `tool_calls_by_status`.
5. Multimodal: só depois que o administrador do tenant cola a chave Gemini e aceita o consentimento em *Configurações*.

## Observabilidade

- Prometheus (worker, `/metrics`): `topic_router_decisions_total{status,applied,source}`, `topic_router_latency_seconds`,
  `intelligence_jobs_total{state}`, `topic_ai_shadow_total{outcome}`, `topic_handoff_redemptions_total{outcome}`, mais `media_*` (stage `vision`).
- Banco: `ai_usage` (uma linha por chamada a modelo, com tokens e custo estimado), `routing_decisions` (toda decisão, aplicada ou só proposta, com sinais),
  `ai_tool_calls` (trilha e fila de aprovação), `intelligence_jobs` (fila durável; `state='dead'` pede olhar humano).
- API: `GET /integrations/ai/usage` (uso e orçamento) e `GET /intelligence/evaluation` (qualidade das automações).

## Segurança que não muda com flags

Tenant sempre da sessão; todo conteúdo de cliente/anexo é **não confiável** (zonas separadas no contexto); a IA propõe, o OMNIRA decide;
ferramentas rodam com a permissão de quem pediu e escrita pedida pela IA espera aprovação; token de handoff é opaco, só o hash é guardado e vale uma vez.

## Limite de consumo da IA da plataforma (simp/ai-cost, migration 000228)

**Escopo:** toda chamada à IA paga pela plataforma (`OMNIRA_AI_*`: copiloto, resumo da conversa, resumos/classificação de tópicos,
rascunho de encerramento, análise de janela, copiloto e observador de grupos, nós de IA dos fluxos). **Fora:** leitura de imagem/PDF com
a chave Gemini **do próprio tenant** (tem o orçamento mensal dela em *Configurações > IA externa*) e Whisper (local, sem custo por chamada).

**Ponto único.** O único construtor de gerador com a chave da plataforma é `internal/aiusage/platformai.PlatformGenerator` = provedor
atrás de `aiusage.Guard`; `TestOnlyPlatformGeneratorBuildsPlatformAI` falha se alguém chamar `NewTextGenerator` em outro lugar. Sem
guard, não há rota de IA. Por chamada: (1) sem tenant/feature → recusa; (2) **reserva** atômica no Postgres (trava os contadores
plataforma-dia, plataforma-mês, tenant-dia, tenant-mês sempre nessa ordem; soma as reservas vivas; confere todos os limites); (3) chama;
(4) **acerta** com os tokens que o provedor reportou — também em erro/timeout/cancelamento (a reserva é liberada). Reserva de processo que
caiu ou cujo acerto falhou (o guard tenta o acerto 3 vezes) expira em 2× timeout + 1 min (mínimo 5 min) e então é **cobrada pelo valor
reservado** (status `expired`), nunca descartada; os alertas de 80%/100% que essa cobrança causar disparam na mesma transação.
Reserva, acerto e cobrança das expiradas pegam primeiro um único `pg_advisory_xact_lock` (ordem única de locks, sem deadlock). Falha do banco na reserva = **não chama** (fail-closed).

**Limites** (`ai_budget_limits`): por período **dia** ou **mês** (calendário UTC), em tokens e/ou US$ estimados. Global (só operador),
teto por organização (operador) e limite próprio da organização (admin do tenant, nunca acima do teto; vale o menor).

**IA paga bloqueada até configurar (`OMNIRA_AI_REQUIRE_BUDGET`, padrão `true`).** Com a IA habilitada, a reserva é recusada com
`aiusage.DenyNotConfigured` (`budget_not_configured`) se não existir **limite da plataforma** (linha `tenant_id` NULL com `max_tokens` ou
`max_cost_usd`; teto/limite de organização não conta) e com `price_missing` se o modelo não tiver preço em `ai_model_prices` (em qualquer
limite, não só no de US$). Os dois são `ErrBudgetExceeded`: os consumidores degradam como com a IA desligada (429 no copiloto/resumo,
porta de erro nos fluxos, `budget_exceeded` nos tópicos/janelas/grupos); atendimento, envio e tickets seguem. O console `/admin/consumo-ia`
mostra o motivo (`require_budget`, `blocked_reasons`, `unpriced_models` no `GET /api/v1/platform/ai-budget`). Só o literal
`OMNIRA_AI_REQUIRE_BUDGET=false` volta ao comportamento antigo (sem limite = sem teto; sem preço = custo NULL), para laboratório.
**Mudança de comportamento:** quem usava a IA sem limite global/preço fica sem IA até configurar.

**O limite é de ADMISSÃO, por estimativa.** Cada chamada é admitida se *consumo acertado + reservas vivas + estimativa dela*
(entrada estimada + saída máxima) cabe no limite. A estimativa de entrada é conservadora, mas não é garantia: chamadas admitidas
juntas podem, somadas, passar um pouco do limite no consumo efetivo (o provedor pode contar mais tokens que o estimado). Quando isso
acontece, a **próxima** chamada é bloqueada até o período virar. Não há corte no meio de uma chamada já admitida.

**Custo = estimativa interna**, só com preço cadastrado pelo operador (`ai_model_prices`, US$ por milhão de tokens de entrada/saída).
A OMNIRA não traz preço nenhum. O preço é congelado na reserva (mudar/apagar durante a chamada não altera o acerto); o custo tem 12 casas e é arredondado **para cima** (chamada com preço e tokens nunca custa zero). Sem preço: custo "desconhecido" (NULL), limite em tokens funciona; se houver limite em US$ no escopo, o
modelo sem preço é **recusado** (`price_missing`), porque não dá para limitar o que não se mede. Estimativa ≠ fatura: o operador registra
o valor faturado do mês em `ai_billed_amounts` (console) para comparar. Isto não é billing.

**No limite:** nova chamada recebe `aiusage.ErrBudgetExceeded` (nada é enviado ao provedor). Copiloto/resumo/rascunho de encerramento
respondem **429** "limite de IA atingido"; fluxos seguem pela porta de erro do nó de IA; tópicos/janelas/grupos registram
`budget_exceeded` e seguem sem IA; o copiloto de grupo não repete a chamada. Atendimento, envio, tickets e fluxos sem nó de IA não passam
pelo guard e continuam normais.

**Registro por chamada:** `ai_budget_calls` (tenant, feature, provedor, modelo, reserva, tokens reais, custo ou NULL, status
`reserved|settled|released|denied`). `ai_usage` continua sendo o log de resultado por feature (motivo, ref). Contadores em
`ai_budget_counters`. RLS: admin do tenant lê só o seu; escrita só sessão de sistema.

**Alertas:** ao cruzar 80% e 100% de qualquer limite pela primeira vez no período: evento `audit_events`
(`ai_budget.threshold_80|100`, tenant NULL = plataforma), log `aiusage: ALERT ...` e
`omnira_ai_budget_threshold_crossed_total{scope,level}`. Também: `omnira_ai_budget_calls_total{outcome}`,
`omnira_ai_budget_denied_total{scope,reason}` (api e worker, `/metrics`; sem tenant em label). Regra sugerida:
`increase(omnira_ai_budget_threshold_crossed_total[15m]) > 0`.

**Telas/API:** console `/admin/consumo-ia` (operador: `GET/PUT /api/v1/platform/ai-budget[/limits|/prices|/billed]`) e *Configurações*
do tenant (admin: `GET /tenants/{t}/integrations/ai/budget`, `PUT .../budget/limits`).

**Pendências do dono:** definir limite global (dia/mês) e os preços dos modelos em uso (`OMNIRA_AI_MODEL*`) antes de ligar em produção;
sem isso, com `OMNIRA_AI_REQUIRE_BUDGET=true` (padrão) a IA fica bloqueada.
