# HOM.01 — Homologação operacional do OMNIRA (preparação, 2026-12-11)

**Estado: PREPARADO, NADA EXECUTADO.** Sem escrita externa, sem mensagem, sem chamado, sem alteração de sessão ou produção. Independente do Gemini. Consultas somente leitura (banco de dev `omnira-postgres`/`omnira_dev` como dono, sem ler segredos; WAHA `GET /api/sessions`). Complementa `K3G-CRM-HOMOLOGATION.md`, `COPILOT-WHATSAPP-HOMOLOGATION.md`, `GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`, `OUTBOUND-MEDIA.md`.

## 1. Inventário (stack dev `20-omnira`, `OMNIRA_ENV=development`; este host)
| Conexão | Tenant | Tipo | Estado | Observações (sem segredos) |
|---|---|---|---|---|
| `ad4cdcfa` k3g_crm (erp) | K3G_Solutions (real, ativo) | oficial | active | endpoint `api.k3gsolutions.com.br` = **CRM de PRODUÇÃO**; credencial cifrada presente; 4 chamados `k3g` no banco (1 criado pelo OMNIRA; 3 antigos de empresa não verificada) |
| `475fe23c` waha | K3G_Solutions | não oficial | active; sessão **WORKING**; conta `K3G Solutions` (final …8736) | criada 2026-12-09; **0 mensagens**; webhook configurado |
| `85af82d7` waha | K3G_Solutions | não oficial | disconnected; sessão **STOPPED**; conta `Keslley Kledston` (final …2864) | número de teste pessoal do dono; 3.057 recebidas / 32 enviadas (histórico real de quando o dev era produção; 118 recebidas e 5 enviadas nos últimos 7 dias) |
| `e6422383` waha | Keslley_Pessoal (**suspenso**) | não oficial | active (tenant suspenso) | 58 mensagens, todas de 2026-10-17; não usar |
| `5e7aba50` meta_cloud | K3G_Solutions | oficial | active no banco; **`OMNIRA_META_ENABLED=false`** no dev | número real (final …6358); 218 mensagens até 2026-10-18; sem número/app de teste |
Ambientes/containers: dev local `omnira-*` (api/worker healthy, 40 h); WAHA `20-omnira-waha-1` (gows-2026.11.1, volumes novos); `43-financeiro-waha-1` é **de outro projeto: não tocar**; `omnira-hml` (`/data/cafegpt/omnira-hml/stack.env`) só tem flags/chaves WAHA/Meta e o lab-sim; produção é host remoto independente (intocada).
Guardas ativas no dev: allowlist de destinatários (E.164, `@c.us`, `@lid`; contém **um** contato de teste), `OMNIRA_TICKET_OPEN_NOTICE_ENABLED=false`, `OMNIRA_TICKET_STATUS_POLL_ENABLED=false`, flows/flows-HTTP OFF, Meta OFF, `OMNIRA_OUTBOUND_MEDIA_ENABLED=true`.
**Achado que exige decisão:** o dev tem `OMNIRA_AI_ENABLED=true`, `OMNIRA_COPILOT_ENABLED=true` e o tenant K3G_Solutions com Gemini (`gemini-2.5-flash`, teto US$ 10) habilitado e consentimento, sobre dados reais herdados e chave de nível/modalidade não validados: contradiz o bloqueio Free Tier. Não alterado nesta etapa.

## 2. Matriz de recursos
| Recurso | Já existe | Reutilizável | Precisa de autorização | Precisa do dono |
|---|---|---|---|---|
| CRM K3G real | conexão `ad4cdcfa`; autorização de 2026-12-09: escritas **privadas** (`isPrivate=true`) só no chamado 28677 criado pelo OMNIRA; 28647 só leitura | contrato `omnira-external-v1`, roteiro J1–J11, conector `k3g_ticketing`, testes de contrato | escrita fora do 28677, criar novo chamado de teste, escrita não privada, mudar status | confirmar escopo (§5 item 2) |
| WhatsApp WAHA | sessão `475fe23c` WORKING (0 msgs); `85af82d7` parada; allowlist com 1 contato | `scripts/waha-homologation/*`, `scripts/waha-session-check.sh`, `COPILOT-WHATSAPP-HOMOLOGATION.md` W1.. | enviar a qualquer contato além do da allowlist; religar `85af82d7`; grupo | identificar a linha `475fe23c` e o grupo (§5 item 1) |
| Meta Cloud | conexão ativa no banco, flag OFF | `docs/ops/META.md`, testes de webhook assinado | ligar Meta | número/app de teste (opcional; sem ele = BLOCKED_EXTERNAL) |
| Worker de saída | outbox (`outbox_events`), `message_outbound_media`, guarda de allowlist, métricas/logs de entrega | testes de integração do worker, `OUTBOUND-MEDIA.md`, harness de cargas | 2 réplicas/SIGTERM no dev compose; parar WAHA do dev | janela com o participante de teste |
| Workspace | UI no dev (`omnira-web`) | roteiros de `COPILOT-HOMOLOGATION.md` (sem IA), e2e | — | avaliador humano e horário |
| Gemini | **fora do escopo** | — | desligar IA/Copiloto no dev durante HOM.01 | decisão (§5 item 3) |

## 3. Plano de execução (nada executado)
Regra de ouro: cada passo de escrita só roda depois do pré-voo H0 PASS e da confirmação escrita do dono sobre destino. IA/Copiloto desligados. Sem novos simuladores (usar `sim/` do `waha-homologation` e o lab-sim se precisar de falha controlada).
- **H0 pré-voo (somente leitura, hoje possível):** `scripts/waha-homologation/preflight.sh` + `scripts/homologation/status.sh`; conferir `OMNIRA_ENV`, allowlist, flags, sessão, tenant, conexão CRM (teste de conexão sem escrita).
- **H1 CRM leitura:** J1–J4 (listar empresas, ler chamados 28677 e 28647). Evidência: latência, formato real da lista, limites de taxa. Sem escrita.
- **H2 CRM escrita privada:** J5–J7 só no chamado **28677**, `isPrivate=true`: nota na timeline, anexo, leitura de status. Verificar ausência de duplicata (CRM ignora Idempotency-Key). Poller continua OFF até haver prova com 1 chamado.
- **H3 WhatsApp entrada:** contato autorizado envia texto/áudio/imagem/documento à linha confirmada; conferir conversa, mídia, antivírus, atendimento normal intacto.
- **H4 Worker de saída (medição):** respostas de texto e de mídia ao contato da allowlist; medir tempo outbox→ack WAHA (p50/p95), `channel delivery: uncertain`, recusa `recipient_not_allowlisted` antes do WAHA.
- **H5 Resiliência do worker:** (a) parar o WAHA **do dev** brevemente (nunca o de outro projeto) e observar retentativa/backoff sem duplicar envio; (b) SIGTERM no worker no meio de uma entrega; (c) 2 réplicas do worker sem envio duplicado.
- **H6 Chamado de ponta a ponta:** abrir chamado manual pelo dono ("Abrir chamado") e ver a sincronização com o CRM; aviso de protocolo só com autorização.
- **H7 Workspace:** avaliação humana com roteiro curto (inbox, conversa, finalizar, chamados, grupos), sem IA.
- **H8 Piloto interno K3G:** checklist de entrada (flags, retenção planejada 60/180/210 dias por tenant, Nginx `proxy_read_timeout 150s` só no Copiloto, poda de backup OFF, alertas) e decisão GO/NO-GO.
Critério de saída: H0–H7 com evidência persistente em `/data/cafegpt/tmp/omnira-evidence/hom01/`, nenhum envio fora da allowlist, nenhuma escrita fora do 28677, nenhum segredo em log.

## 4. Preservado
HIGH de revogação do membro direto (bloqueador de dados reais no Copiloto); bloqueio de credencial Gemini Free Tier/não validada; evidências da ocorrência Gemini em produção; poda de backup OFF; lab-sim `jrn-4052942`; retenção 60/180/210 e Nginx 150 s só planejados; produção intocada; sem push/merge/tag/deploy.

## 5. Dependem do dono
1. Qual é a linha `475fe23c` (conta "K3G Solutions", …8736): linha de atendimento real ou número de teste dedicado? Se for real, não enviar nada a ela e usar só o contato da allowlist; se for de teste, indicar o 2º participante (e o grupo, se houver).
2. CRM: confirmar que a autorização de 2026-12-09 (privado, só chamado 28677) é o teto de H2, ou ampliar (novo chamado de teste / nota pública / mudar status) e dizer se o 28677 continua aberto.
3. Autorizar desligar IA/Copiloto no stack dev durante HOM.01 (recriar api/worker com `OMNIRA_AI_ENABLED=false`, `OMNIRA_COPILOT_ENABLED=false`).
4. Janela (~1 h) com o contato de teste para H3–H5, e avaliador/horário do H7.

## 6. Resultado do H0 (pré-voo, 2026-12-11) — somente leitura, nada enviado, nada alterado
Método: `docker exec` de leitura nos containers dev, consultas SELECT no banco dev (dono, sem colunas de segredo), `GET /api/sessions` do WAHA dev, leitura de `/proc/<pid>/environ` do lab-sim com filtro. Nenhuma chamada ao CRM externo (a projeção local do chamado 28677 foi lida do banco). `scripts/homologation/status.sh` e `scripts/waha-homologation/preflight.sh` **não se aplicam** ao dev: exigem o stack `omnira-hml-*` (parado, 0 containers) e um `homolog.env` (inexistente).
| Item | Resultado |
|---|---|
| Integridade das configurações | `.env` real modo 600 e ignorado pelo git; overlay `dev-overrides.env` modo 600; imagem `20-omnira-api` de 2026-12-09 (código da branch `dev/omnira-devops-local`, sem as migrations do Copiloto CP.01–CP.09); api/worker `healthy`, sem erro relevante em 24 h; reinício de 2026-12-10 05:39 com exit 0 |
| Conexões | CRM k3g `ad4cdcfa` active; WAHA `475fe23c` WORKING, `85af82d7` STOPPED, `e6422383` (tenant suspenso, não usar); Meta `5e7aba50` active no banco com `OMNIRA_META_ENABLED=false` |
| Flags efetivas | automações de envio OFF: fluxos (`FLOWS_ENABLED=false`, `FLOWS_HTTP`, `FLOWS_AI`), aviso de abertura, aviso de protocolo, poller de status do CRM, auto-abrir/finalizar no CRM, grupos (observador, memória, propostas, mídia, import, auto-analyze), roteamento automático por tópico/IA. ON: WAHA, saída de mídia, Hub, **IA e Copiloto** (ver F1) |
| Allowlist | 1 contato em 3 formatos (E.164, `@c.us`, `@lid`); nenhum grupo; igual no api e no worker; nenhuma das linhas conectadas está nela. A recusa já foi **provada em operação**: 2 mensagens em 2026-12-09 terminaram `failed` com `recipient_not_allowlisted` antes do WAHA, sem transmissão |
| Workers | `outbox_events`: 0 pendentes, 0 em quarentena; consumidor de saída ativo (`waha=true meta=false`); distribuidor/projetor do Hub, mídia de entrada (ClamAV) e transcrição **local** (Whisper em 172.17.0.1:18181) ativos; pipeline de Conversation Intelligence ativo com `auto routing=false` |
| Sessões WAHA | dev WAHA usa volumes novos `20-omnira_waha_dev_*` (nunca `20-omnira_waha_sessions`); webhooks de ambas as sessões apontam para a `api` interna; `43-financeiro-waha-1` não tocado |
| Lab-sim `jrn-4052942` | isolado: banco/rede próprios (`jrn-4052942-net`, pg 35339), `OMNIRA_ENV=test`, WAHA, CRM (8443) e Gemini apontam para o simulador `fake-providers.mjs` em loopback; nenhuma credencial real; sem container em comum com a rede do dev |
| CRM | endpoint de **produção**; `OMNIRA_CRM_PRIVATE_ALLOW` vazio; poller OFF; 4 chamados `k3g` na projeção local (28182, 28273, 28276 antigos de empresa não verificada; **28677** open/synced, criado pelo OMNIRA). Escopo autorizado (memória de 2026-12-09, **não** ampliado): escrita só privada (`isPrivate=true`) e só no 28677; 28647 só leitura; nenhuma outra escrita. Status, nota pública e criação de chamado **não** estão autorizados |
| Automações indesejadas | nenhuma ativa. Latentes (desligadas): 5 fluxos publicados (inclui `smart-reception` INBOUND) que responderiam a clientes se `OMNIRA_FLOWS_ENABLED` fosse ligado; alerta de SLA de grupo (kill switch `group_sla_alert_feature.enabled=false`) |

### F1 — IA/Copiloto no dev (pendência de segurança)
- **Configuração:** `OMNIRA_AI_ENABLED=true` (provedor gemini, modelo `gemini-3.5-flash-lite`), `OMNIRA_COPILOT_ENABLED=true`, `OMNIRA_COPILOT_CONTACT_MEMORY_ENABLED=true` vêm do `.env` real; chave `OMNIRA_GEMINI_API_KEY` presente (a mesma família da chave Free Tier). Tenant K3G_Solutions tem integração Gemini própria habilitada com chave cifrada e consentimento (`gemini-2.5-flash`, `group_media_enabled=false`). `ai_budget_limits` está **vazio** (sem teto) e `OMNIRA_AI_REQUIRE_BUDGET` não está definido.
- **Uso real recente:** `ai_usage` tem **1** chamada em toda a vida (`closing_suggest`, 2026-10-07); 0 chamadas em 2026-10..12; `ai_tool_calls` = 0. Não houve transmissão recente.
- **Caminhos que ainda poderiam transmitir (todos acionados por ação humana na UI):** resposta do copiloto de atendimento (conversa + memória do contato), `POST …/ai/summary`, sugestão de fechamento (`closing_suggest`). Caminhos automáticos: **nenhum ligado** — resumo/roteamento por tópico, visão de imagem/PDF (`OMNIRA_MULTIMODAL_ANALYSIS_ENABLED` e `GROUP_MEDIA_ANALYSIS` desligados; log do worker confirma), observador/memória/propostas de grupo, Flows AI, tool gateway, política automática de chamado, Context Intelligence v2: todos desligados. Transcrição de áudio é local (Whisper), não vai ao Gemini. Nota: o dev **não** contém o Copiloto Workspace CP.01–CP.09 (não há tabelas `copilot_*`).
- **Configuração mínima para desabilitar sem afetar o atendimento convencional (NÃO aplicada; aguarda autorização):** no overlay `dev-overrides.env` (2º `--env-file`, vence o `.env`): `OMNIRA_AI_ENABLED=false`, `OMNIRA_COPILOT_ENABLED=false`, `OMNIRA_COPILOT_CONTACT_MEMORY_ENABLED=false` e `OMNIRA_GEMINI_API_KEY=` (vazio). Efeito no código: `AIReady()=false` ⇒ roteador de modelos vazio, `/ai/summary` responde 503 sem chamar o provedor, copiloto e sugestão de fechamento indisponíveis. Recriar **só** `api` e `worker` (`docker compose -p 20-omnira … up -d --no-deps api worker`; `.env` real intocado). Opcional (escrita no banco): `tenant_ai_integrations.enabled=false`.
- **Até a regularização:** nenhuma jornada capaz de transmitir dados reais (H3–H6 com mensagens reais, resumo, copiloto) é executada no dev.

### Ambientes alternativos exclusivos
Para o H5 (retentativa, SIGTERM, 2 réplicas do worker) **não** é preciso tocar o WAHA do dev: o stack `omnira-hml` (parado, WAHA próprio na 19300, banco próprio) e o lab-sim com simulador de WAHA/CRM permitem falhas controladas sem ligação com operação real. O dev só entra nos passos que exigem a linha real/contato de teste.

## 7. Execução (2026-12-11, após autorização do dono) — resultados
Evidência: `/data/cafegpt/tmp/omnira-evidence/hom01/` (`IDENTITY.txt`, `h1-*.json`, `h5/results*.jsonl`, `h5/go-delivery.log`, `hml-*.log`). Segredos nunca impressos; CNPJ omitido.

### 7.1 IA desligada no dev (feito)
Overlay `/data/cafegpt/tmp/omnira-dev-config/dev-overrides.env` (cópia de rollback em `rollback/dev-overrides.env.before-ai-off-20261211`; `.env` real intocado): `OMNIRA_AI_ENABLED=false`, `OMNIRA_COPILOT_ENABLED=false`, `OMNIRA_COPILOT_CONTACT_MEMORY_ENABLED=false`, `OMNIRA_GEMINI_API_KEY=` e, explícitos, multimodal, mídia de grupo, observador de grupo, roteamento/resumo por tópico, tool gateway, política automática de chamado e Context Intelligence v2 = false. Antes: outbox 0, NATS 0 em voo, nenhuma query ativa; recriados só `api` e `worker` (WAHA e sessões inalterados: 475fe23c WORKING, 85af82d7 STOPPED). Depois: flags efetivas conferidas nos dois containers; boot do worker registra "Image/PDF analysis disabled", "Group image/PDF analysis disabled", "Group AI observer disabled"; `ai_usage` segue 1 linha (2026-10-07), `ai_tool_calls`/`ai_budget_calls` = 0; conexões TCP de api/worker só para NATS/Postgres/Valkey e o host (172.17.0.1:443, Keycloak); nenhuma menção a gemini nos logs; testes unitários do gate (`AIReady`, resumo 503, copiloto) verdes. Atendimento convencional: api healthy, web 200, consumidor de saída ativo (`waha=true meta=false`), distribuidor/projetor do Hub e mídia de entrada ativos.
**Credencial própria do tenant K3G (tenant_ai_integrations):** usada só (a) pela visão de imagem/PDF do worker (privado e grupo), que nem é criada com as flags `OMNIRA_MULTIMODAL_ANALYSIS_ENABLED`/`OMNIRA_GROUP_MEDIA_ANALYSIS_ENABLED` desligadas, e (b) por `POST …/integrations/ai/test`, que **ignora as flags globais**: faz só um `GET /v1beta/models` com a chave no cabeçalho (nenhum conteúdo de tenant), exige `tenant.manage` e clique humano. Não é bloqueável por configuração existente (nginx do host é de root). Credencial e histórico mantidos (nada apagado). Residual aceito para decisão do dono (§8).

### 7.2 Ambiente HML (omnira-hml) — DISPONÍVEL
Árvore `/data/cafegpt/tmp/wt-hml-0b9f8dc3` (detached) no commit **`0b9f8dc3`** = `integ/omnira-copilot-ops-readiness`; imagens `omnira-hml-{api,worker,web}:latest` ids `cdcef8c2…`, `581166df…`, `9ea82c9f…` (build 2026-12-11 18:31); 231 migrations do tree aplicadas pelo migrador de produção; `OMNIRA_ENV=staging`, OIDC + MFA admin enforce, IA/Meta/poller/fluxos/Copiloto OFF, allowlist = valor fechado (`+99999999999`), WAHA real **sem sessão e sem número**, 0 conexões de canal, portas só em 127.0.0.1 (app.omnira-hml.test:19443, hosts locais), `scripts/homologation/status.sh` = **PASS**. Intercorrências resolvidas: (1) o pool de endereços do Docker esgotado (44 redes; `all predefined address pools have been fully subnetted`) — rede `omnira-hml_omnira-network` criada com sub-rede explícita 10.250.77.0/24 e rótulos do compose; **qualquer novo stack compose neste host vai falhar do mesmo modo** até liberar redes; (2) segredo do provisioner obsoleto no `stack.env` (de 2026-12-09; Keycloak novo) — removido com backup `stack.env.before-hom01-20261211` e recriado pelo up.sh. O lab-sim `jrn-4052942` segue no ar (4 containers).

### 7.3 H1 — CRM (leitura, só GET)
Host `api.k3gsolutions.com.br` (**produção**); credencial JSON `{base_url, token}` lida da conexão `ad4cdcfa` só em memória; superfície permitida pelo script = `GET /api/support/tickets/{28677|28647}[/timeline]`. HTTP 200 nas quatro leituras; latência 400–424 ms; limite do CRM `600 req/60 s` (cabeçalho `RateLimit`). **28677:** status 1 "Novo", `acceptanceState=in_attendance`, com técnico, sem solicitante, empresa associada = K3G Solutions (id registrado, CNPJ omitido), `date_mod` = criação (as notas privadas não alteram o chamado); timeline com 6 entradas (5 privadas, 2 anexos). **28647:** status 5 "Resolvido", 8 entradas (2 privadas), 0 anexos, só leitura. Permissões: a chave lê chamados e timelines; escrita não exercitada nesta etapa. Nada exportado além de contagens/campos.

### 7.4 H2 — escrita privada no 28677: EXECUTADA (2026-12-12)
Decisão do dono em 2026-12-12: aceita o risco de P4 e uma nova nota privada no 28677; anexo **não** foi autorizado e não foi enviado. Execução: script restrito (único `POST /api/support/tickets/28677/timeline` com `isPrivate=true`, uma tentativa, trava anti-repetição). Resultado: HTTP 201 em 337 ms, `ok:true`, `source:crm`; a timeline foi de 6 para 7 entradas (exatamente 1 nova, privada, tipo `ITILFollowup`); status do chamado inalterado ("Novo"). Efeitos externos (notificação) continuam não observáveis daqui; P4 segue sem resposta do CRM. Evidência: `/data/cafegpt/tmp/omnira-evidence/hom01/h2-crm-write-28677.txt`.

### 7.5 H5 — resiliência do worker (SIMULADO; não é canal real)
Harness: `scripts/waha-homologation/sim/stack.sh` (api+worker **binários da árvore 0b9f8dc3**, Postgres/NATS descartáveis, WAHA falso, clamd falso) + um shim TCP (atraso na resposta / recusa de conexão) + driver `h5/h5_driver_v3.py`. WAHA do dev e WAHA compartilhado **não** tocados. Resultados:
| Cenário | Resultado |
|---|---|
| Latência de base (30 envios, simulada) | p50 912 ms, p95 1175 ms, máx 1191 ms (piso ≈ intervalo de 1 s do publicador da outbox) |
| `Idempotency-Key` repetida | mesma mensagem (202→200), 1 chamada ao WAHA |
| WAHA 500 transitório | 2×500 → retentativa → 201; estado final `sent`; 0 duplicados |
| WAHA indisponível (conexão recusada) 20 s | 5 mensagens ficam `queued`; recuperação: 5 entregues, 0 duplicados |
| Destinatário fora da allowlist | `failed|recipient_not_allowlisted`, 0 chamadas ao WAHA |
| 2 réplicas, rajada de 40 | 40 entregues, 40×201, 0 ids repetidos |
| SIGTERM durante entrega (réplica A; envios lentos 3 s) | A encerra de imediato ("graceful shutdown" → "shutdown complete" no mesmo segundo: o worker **não espera** o envio em voo, que é cancelado e registrado como `retry`/`provider_unavailable`); a mensagem é reentregue ≈1 min depois (AckWait 60 s) pela réplica B (attempt=2); 12/12 entregues, 0 duplicados |
| SIGKILL durante entrega | 8/8 entregues, 0 ids repetidos (id reservado reaproveitado) |
| SIGTERM com a resposta do WAHA em trânsito (WAHA já aceitou) | 1 envio, estado final `delivered` (confirmação do WAHA), **nenhum reenvio** após a janela de redelivery |
| Webhooks duplicados (3 entregas + redelivery) | 1 mensagem recebida, 0 novas |
| Mídia, 2 réplicas, 8 imagens | 8×201 (contagem; ids de mídia não são enviados ao WAHA falso), 0 excesso |
| Testes de integração Postgres/NATS do pacote `internal/worker/delivery` | 59 PASS, 0 FAIL (máquina de estados, reserva de id, reconciliação incl. reconciliadores concorrentes, guarda de destinatário, mídia, incerto/fim de retentativas) |
**Achado (observação, não defeito de correção):** durante a chamada ao provedor o worker mantém uma sessão de tenant aberta: conexões `idle in transaction` por toda a latência do WAHA (3,9 s com 4 s de atraso) segurando `tenants … FOR SHARE`; limitado por `MaxInFlight=8` entregas por réplica e pool ≥ 24; pico medido 18 conexões `omnira_app` (api + 2 réplicas) na rajada lenta. Com WAHA real lento ou em timeout, até 8 conexões por réplica ficam presas pelo tempo do timeout e uma suspensão de tenant (`FOR UPDATE`) espera. É desenho documentado (`TestASuspensionInFlightIsNotRaced`); precisa ser medido com o canal real. Outro: a porta de métricas do worker (9090) é fixa — duas réplicas no mesmo host sem namespace de rede conflitam (não fatal; em containers separados não há conflito).
**Não provado (exige canal real):** latência real do WAHA/WhatsApp, timeout real, comportamento com a sessão real caindo, mídia real, duplicidade com WhatsApp real. **O worker NÃO está integralmente homologado.**

### 7.7 H3/H4 — WhatsApp real, cliente simulado (2026-12-12)
Ambiente: dev (commit 6e33765a, IA/Copiloto/Gemini desligados, automações e aviso de protocolo desligados). Entrada pela sessão WAHA do dev (linha …8736, **real**, nenhuma mensagem enviada a ela). Telefone de teste = pessoal do dono (final …2864), adicionado pelo dono à allowlist (rollback guardado), simulando o cliente. Allowlist ativa: todo outro destinatário é recusado antes do provedor.
| Passo | Resultado |
|---|---|
| Entrada texto | recebido |
| Entrada áudio (ogg/opus, 5,7 KB) | `clean` em 1,1 s |
| Entrada imagem (jpeg, 162 KB) | `pending`→`quarantined`→`clean` em 9,2 s |
| Entrada PDF | 2 de 3 PDFs **rejeitados** `pdf_active_content`; o 3º `clean` |
| Saída texto (humano) | WAHA 3 s; `read` em 5,3 s; 1 tentativa, sem duplicata |
| Saída imagem PNG 730 KB | WAHA 4 s; `read` em 5,8 s; 1 tentativa, sem duplicata |
| Saída texto final + finalizar | entregue e lida (8,2 s); conversa `closed`; aviso de protocolo desligado, nada automático enviado |

Confirmação visual do dono (2026-12-12): as respostas de texto e de imagem chegaram no telefone de teste …2864.

Achado F2 (média, CAUSA IDENTIFICADA e CORRIGIDO em 2026-12-12, branch `fix/hom01-f2-f3`): os dois PDFs recusados eram o mesmo arquivo reenviado (iOS, 7,9 MB, sem JavaScript, sem AcroForm, sem OpenAction). Reanálise do arquivo rebaixado do WAHA: a única ocorrência do marcador é UMA sequência `/JS` no meio de dados binários comprimidos, coincidência de bytes. O 3º PDF (6,8 MB, Google Docs) não tinha o padrão e passou. A regra `hasPDFActiveContent` (`internal/media/domain/classify.go`) faz busca de substring no arquivo inteiro; a chance de uma sequência de 3 bytes aparecer por acaso é ≈1/16,7 milhões por posição, ou seja, ≈37% para um arquivo de 8 MB e ≈11% para 2 MB: PDFs de cliente (digitalizações, fotos) serão recusados com frequência. Efeito inverso: marcadores dentro de fluxos comprimidos (`/ObjStm`) não são vistos pela regra. Correção aplicada: os marcadores longos (`/JavaScript`, `/Launch`, `/EmbeddedFile`, `/RichMedia`, `/SubmitForm`) continuam por substring (coincidência impossível); `/JS` só conta com o valor que uma ação real carrega (string `(`, hex `<` ou referência `N G R`) e `/J#` só com nome plausível. Testes: 2 PDFs legítimos com `/JS` e `/J#` em fluxo binário passam (vermelho no código antigo), 6 variantes maliciosas seguem recusadas; o PDF real de 7,9 MB agora é aceito. Limite conhecido, anterior à correção e inalterado: marcadores dentro de `/ObjStm` comprimido não são vistos pela regra (o antivírus continua a varredura). Medições H4: 3 saídas, amostra pequena; **não** substitui p50/p95 sob carga.

### 7.8 H6 — chamado de ponta a ponta (2026-12-12, autorizado pelo dono)
Autorização do dono: criar um chamado de teste na empresa K3G Solutions. Caminho real do produto: cliente simulado (…2864) abriu conversa nova, o dono assumiu e clicou em "Abrir chamado" na tela. Resultado: chamado **28684** criado no CRM de produção e projetado localmente (`provider=k3g`, `sync_status=synced`, status "Novo"; sincronização em 170 s contados da criação do registro local até `last_synced_at`, incluindo o tempo do operador na tela). Leitura posterior só GET: ticket 200 em 424 ms; timeline 200 em 427 ms com 1 entrada (`ticket.created`, pública, 0 privadas); o CRM já atribuiu técnico. **Nenhuma mensagem automática ao cliente** (aviso de protocolo desligado; só a mensagem de entrada na conversa). Nenhuma escrita adicional no 28684 por esta homologação; o chamado fica aberto no CRM e deve ser encerrado pelo dono/CRM (sem autorização para mudar status). Evidência: `h6-crm-28684-read.txt`, `h6-watch.log`.
Achado F3 (baixa, CORRIGIDO em 2026-12-12, branch `fix/hom01-f2-f3`; teste vermelho antes/verde depois): o painel "Chamado" não relê o estado depois que a conversa é assumida; mostra o aviso antigo (`forbidden`) e esconde o formulário até recarregar a página.

### 7.9 H2b — anexo sintético no follow-up privado do 28677: EXECUTADA (2026-12-13)
Autorização expressa do dono: **uma** operação de upload de arquivo TXT sintético no 28677, reutilizando o follow-up privado da H2 (`67394adf-4bc7-4547-879a-77604d676e5c`), com o risco residual de efeitos colaterais ainda não esclarecidos aceito só para este teste (nada de outros chamados, arquivos ou dados de cliente). (A pasta de evidência chama-se `h7/` por engano de nome; não é o H7 do Workspace.) Evidência: `/data/cafegpt/tmp/omnira-evidence/hom01/h7/` (scripts sem segredo, instantâneos redigidos, `after-post-response.json`, `after-download-check.json`, trava `h7-attachment.lock` mantida de propósito).

| Item | Resultado |
|---|---|
| Ambiente | CRM de **produção** `api.k3gsolutions.com.br`; credencial da conexão `ad4cdcfa` do dev lida só em memória (formato JSON `{base_url, token}`; tipo da chave e permissões **desconhecidos**); stack dev `20-omnira` (`OMNIRA_ENV=development`, ramo `dev/omnira-devops-local` `76c5d04a`; docs em `integ` `a51244fe`) |
| Flags (api e worker) | `AI_ENABLED`, `COPILOT_ENABLED`, `AI_TOOL_GATEWAY_ENABLED`, `FLOWS_*`, `TICKET_OPEN_NOTICE`, `SERVICE_PROTOCOL_NOTICE`, `TICKET_STATUS_POLL`, `SERVICE_AUTO_OPEN_ON_CLAIM`, `SERVICE_FINALIZE_HOOK`, `AUTO_TICKET_POLICY`, `TOPIC_AI_ROUTING`, grupos (observador, memória, propostas, mídia, import, auto-analyze) = **false** |
| Pré-condições (GET 200 ×2, reverificadas imediatamente antes do POST) | empresa = K3G Solutions (mesmo id da H1); **sem solicitante** (`users_id_requester`, `requesterContactId`, `requesterName` nulos); follow-up da H2 existe nesta timeline, privado, `ITILFollowup`, 0 anexos; status 1 "Novo", prioridade 3, urgência 3, responsável (1 usuário do CRM), `time_to_resolve` nulo (**não há campo de SLA além dele**), `date_mod` = `date` = 2026-12-09T17:09:14.865Z; 7 entradas (6 privadas), 2 anexos antigos |
| Caminho efetivo | **Teste restrito do contrato externo** (script, mesma montagem multipart do conector: `followupId` primeiro, depois `attachments`; uma requisição, sem retry, sem seguir redirecionamento, lock atômico). O mecanismo do OMNIRA **não** permite reutilizar um follow-up: o caso de uso sempre cria o follow-up (`AddTicketNote`) e o upload só usa o `followupId` de uma tentativa gravada (`attempt_id`); a H2 foi feita por script e não deixou tentativa. **O conector completo (caso de uso e rota) segue pendente de execução real.** |
| Arquivo | `omnira-hom01-h7-synthetic-20261213T054638Z-d47e6e9c.txt`, `text/plain`, 246 bytes, ASCII, só texto de homologação |
| Resultado HTTP | **201 em 294 ms**, `ok:true`, `attached:1`, `failed:0`, `failures:[]`, `source:crm`; `attachments[0].eventId` = `67394adf-…` = followupId autorizado |
| Depois (GET 200 ×2) | **nenhum** campo do chamado mudou (status, responsável, prioridade, urgência, `time_to_resolve`, `date_mod` etc.); timeline 7→7 entradas, **nenhuma entrada nova** (nenhum evento do CRM visível), 6→6 privadas; anexos 2→3: **exatamente um novo**, dentro do follow-up da H2, mesmo nome, mime e tamanho; follow-up da H2 intacto (`dateMod` igual, `edited:false`) |
| Download (só o arquivo novo) | `url` = `/support/tickets/28677/attachments/<id>` (relativa, mesmo chamado e id; sem host, nada a seguir). Autenticado em `/api`+url: **200**, `text/plain`, 246 bytes, SHA-256 igual ao enviado. **Anônimo: 401** `Token não fornecido`. Perfil de teste sem permissão de notas privadas: **não executado** (não existe/autorizado aqui; não foi procurado) |
| Notificações/eventos | nenhum observável: sem entrada nova na timeline, sem mudança no chamado; OMNIRA dev sem `outbox_events` nem tentativas novas na janela. **Canais externos (e-mail/WhatsApp/push) não são observáveis daqui; caixas de terceiros não foram acessadas** |
| Reconciliação | desnecessária (resposta e leitura concordam; 1 tentativa; sem retry) |

Achados novos: (1) a nota privada da H2 (2026-12-12) **não alterou o `date_mod`** do chamado (continua 2026-12-09), e o anexo também não; (2) na listagem `GET .../timeline` os `attachments[]` **não trazem `eventId`** (3 de 3, inclusive o novo): a associação ao follow-up só aparece pelo aninhamento e pela resposta do `POST`; a confirmação do conector (`eventId == followupId`) depende da resposta do upload; (3) a mesma credencial autorizou `POST .../attachments` e `GET` do arquivo (parte de P1, sem revelar o tipo da chave, IP allowlist nem expiração).

**Decisão específica:** anexos **sintéticos** no chamado de teste 28677, via contrato externo: **GO** (provado ao vivo: 1 upload, associado, baixável, sem efeito observável). Anexos **confidenciais** ou de cliente: **NO-GO**, porque seguem sem prova (a) herança da privacidade do follow-up pelo arquivo (o 401 anônimo não a prova), (b) bloqueio no download para perfil sem permissão de notas privadas, (c) ausência de notificação externa, (d) escopo da chave, (e) idempotência e órfãos, (f) o conector completo contra o CRM real.

**Aceite (2026-12-13):** o dono aprovou a H2b **só no escopo do contrato externo com arquivo sintético**; o upload não se repete e a trava `h7-attachment.lock` é preservada. Este documento foi incorporado à `integ/omnira-copilot-ops-readiness` (fast-forward `a51244fe` → `3866f917`, só `docs/`). Verificação do parser (sem rede, snapshot redigido): anexo aninhado sem `eventId` é lido e reconciliado corretamente, sem defeito; detalhes em `HOM01-NEXT-JOURNEYS.md` §1. O próximo teste real **não** será por script: jornada preparada em `HOM01-NEXT-JOURNEYS.md` §2 (não executar sem autorização específica).

**As cinco perguntas ao time do CRM continuam abertas** (esta execução não as encerra): 1. efeitos colaterais de `isPrivate=true`; 2. herança de privacidade dos anexos; 3. autorização no endpoint de download; 4. escopo da chave opaca; 5. idempotência e recuperação de anexos órfãos.

### 7.10 HML atualizado para o candidato consolidado (2026-12-13, autorizado pelo dono)
Autorização: atualizar o `omnira-hml` existente para a versão consolidada da branch integrada; dev, lab-sim, sessões WAHA e produção **não** foram tocados. Evidência: `/data/cafegpt/tmp/omnira-evidence/hom01/hml-update/` (`before.txt`, `after.txt`, `up.log`, dump do banco do HML antes, 600).

| Item | Resultado |
|---|---|
| Versão executada | `integ/omnira-copilot-ops-readiness` = **`05431787`**, construída de um worktree limpo (`/data/cafegpt/tmp/wt-hml-05431787`, 0 alterações). Era `0b9f8dc3`; o candidato é `0b9f8dc3` + F2 (PDF, `classify.go`) + F3 (painel do chamado, `TicketPanel.tsx`) + documentação. **Sem as correções visuais** (`fix/cp09-visual-review` fica fora até ser aprovada) |
| Imagens | api `cdcef8c2eadc`→`37e3641ebc3b`; worker `581166dff6cb`→`8375133c7f09`; web `9ea82c9f6ead`→`bff18d2afea9` (construídas 2026-12-13 07:31–07:32Z). As anteriores ficam marcadas `omnira-hml-*:rollback-0b9f8dc3`; o worktree `wt-hml-0b9f8dc3` foi mantido |
| Migrations | **nenhuma nova** (`migrations up to date (0 applied now)`); 231 aplicadas, última `000244_copilot_message_blocks`; sem linha sem checksum; RLS em todas as tabelas com `tenant_id`; `omnira_app` sem superuser/bypassrls |
| Configuração | `stack.env` (600, fora do git) com backup `stack.env.before-h2b-update-20261213`; acrescentadas **10 flags explícitas `false`** (Copilot, gateway de ferramentas de IA, aviso de abertura, roteamento por tópico/IA, análise multimodal, política automática de chamado, observador e mídia de grupo) para não depender do padrão do código. Dump do banco do HML antes da subida (sintético) |
| Flags efetivas (api e worker) | IA, Copiloto, gateway, fluxos (+IA, +HTTP), avisos de abertura e de protocolo, auto-abrir/finalizar, política automática, poller do CRM, roteamento por IA, Meta = **`false`**; `OMNIRA_ENV=staging`, `OMNIRA_AUTH_ADMIN_MFA=enforce`. Só `WAHA_ENABLED=true` (motor sem sessão) e `HUB_LEGACY_INBOX_ENABLED=true` (padrão); as demais ficaram vazias (padrão do código), como antes |
| Conexões | **0** conexões de canal; **0** sessões WAHA; nenhuma conexão com CRM (o desenho do HML recusa o CRM de produção) |
| Isolamento | projeto compose `omnira-hml`, rede e volumes próprios, 13 serviços, **nenhuma porta fora de `127.0.0.1`**, edge TLS em loopback, sem exposição pública, `/internal` fechado (404). Nada copiado do dev; o seed é o sintético do laboratório |
| Allowlist | **fechada** (`+99999999999`): o worker não alcança ninguém |
| Workspace CP.09 | presente no bundle web (flag `omnira.copilot.panel` e painel "OMNIRA Copilot"); servidor com Copiloto/IA **desligados**; o painel segue atrás da flag do navegador |
| Correções de mídia/PDF | F2 e F3 estão no candidato (diff de `classify.go` +18/-3 e `TicketPanel.tsx` +5/-2 sobre `0b9f8dc3`); testes de domínio de mídia (`go test ./internal/media/domain`, incl. `TestObfuscatedPDFNamesAreNoLongerAWayAround`) passam na árvore do candidato |
| Saúde | `status.sh` **PASS, 52 OK, 0 FAIL**; preflight estático e `-check-config` PASS |
| Rollback | retag `omnira-hml-*:rollback-0b9f8dc3` e `up -d --no-deps` a partir de `wt-hml-0b9f8dc3`; como não houve migration, o banco não precisa voltar |
Limite do HML: sem canal, sem CRM e com allowlist fechada **por desenho**, ele não hospeda a J-CRM nem envios reais. Testes de saída real continuam no **dev antigo** (`76c5d04a`, sem F2/F3/CP.09); o HML só cobre o código do candidato por simulação.

### 7.11 J-CRM — EXECUTADA pelo dono na UI (2026-12-14); excedeu o limite em +1 follow-up e +1 upload
Autorização do dono (2026-12-13): uma jornada pelo fluxo normal, só K3G Solutions e dado sintético; máx. **1 chamado novo, 1 follow-up privado, 1 upload TXT**; sem nota pública, sem mudar status; o dono encerra o chamado. Ambiente: **dev antigo** (`76c5d04a`; o HML não tem canal nem CRM). Evidência: `/data/cafegpt/tmp/omnira-evidence/hom01/jcrm/` (`jcrm_preflight.sh`, `g1/` com os snapshots mascarados do chamado e da timeline antes e depois).
**Preparação.** Pré-voo somente leitura: 38 OK, 1 FAIL (allowlist do dev com o colega `…2183`, autorização não registrada). O dono mandou remover: 3 entradas retiradas (`+…2183`, `@c.us`, `@lid …9230`), backup guardado, api+worker do dev recriados sem rebuild; allowlist efetiva = só `…2864`. Houve também indisponibilidade da sessão WAHA `475fe23c` (loop de reconexão `failed to read frame header: EOF` / `biz vname fetch error 500`; reinício pelo WAHA a pedido do dono; a sessão voltou sozinha depois). Nenhuma escrita foi feita até a conversa existir.
**Execução (tudo pela tela, nenhum script de escrita, nenhum SQL de vínculo).** Do `…2864` à linha `475fe23c`: texto + `arquivo_70db1ef2.txt` (297 B, `clean`). O dono assumiu a conversa `b970d90f` e abriu o chamado pela UI: **CRM 28689** (tentativa de criação `confirmed_success`, `synced`). G1 (leitura do CRM antes de qualquer follow-up): status "Novo", **sem solicitante** (`requesterContactId`/`users_id_requester` nulos), empresa com 13 caracteres (K3G Solutions), só `ticket.created`. Depois o dono usou "Adicionar ao chamado (mensagens e arquivos)" **duas vezes**:
| | Tentativa 1 (15:40:15) | Tentativa 2 (15:40:45) |
|---|---|---|
| Conteúdo | só o arquivo (20 caracteres, 0 mensagens) | 2 mensagens citadas + arquivo (98 caracteres) |
| Follow-up no CRM | `27bcc1ef`, **privado** | `b1628c70`, **privado** |
| Anexo no CRM | `9e8e9a61`, 297 B | `b26ef86b`, 297 B |
Foram duas submissões deliberadas (chaves de idempotência e hashes de requisição diferentes), as duas `confirmed_success`, `send_count=1` cada; **não houve reenvio de incerteza nem reconciliação**. O limite autorizado (1/1) foi excedido em +1 follow-up e +1 upload por ação do dono na UI, não do agente.
**Validação (somente leitura).** Chamado: exatamente 1; **nenhum campo mudou** (diff mascarado vazio), status "Novo", sem nota pública. Timeline do CRM = `ticket.created` + 2 follow-ups privados, ids e anexos idênticos aos do banco do OMNIRA. **Integridade:** os 2 anexos baixados autenticados (HTTP 200, 297 B, UTF-8) têm SHA-256 igual ao do arquivo original (`8f136c47…`); download anônimo = 401 (não prova herança de permissão). Auditoria: 2 × `ticket.followup_submitted` (sucesso), sem conteúdo no metadata (0 ocorrências do texto, do nome do arquivo). Efeitos locais: 0 saídas WhatsApp na conversa, 0 notas locais privadas, outbox 0/0, 1 chamado local `synced`, nenhuma outra escrita ao CRM nos logs da api.
**Não provado.** (a) Ausência de notificação externa do CRM: só "não observada"; o chamado não tem solicitante, o que reduz o risco. (b) O histórico dos follow-ups no Workspace do OMNIRA: o dev antigo não tem o Workspace novo (CP.09) nem F3; não confirmado. (c) O CRM exibe a criação às 02:18 e os follow-ups às 15:40 (≈13 h de diferença); o fuso de exibição não explica; não investigado. (d) Anexo confidencial segue NO-GO.
**Pendência do dono:** encerrar o chamado 28689 manualmente. Não repetir nenhuma escrita.

### 7.12 WhatsApp real e worker de saída — preparação e linha de base (dev antigo, 2026-12-13)
Coletor somente leitura `hom01/jcrm/wa_metrics.py <ISO-UTC> [dev|hml]` (log do worker: início da 1ª tentativa → `sent`, tentativas por mensagem; banco: estado final, criação→última atualização, mídia de saída, outbox). **Linha de base do dev antigo (não é o candidato):** na linha real `475fe23c`, 4 saídas (3 `read`, 1 `delivered`), todas com 1 tentativa e sem duplicata; no log do worker (recriado em 2026-12-12) só 1 envio aparece, com 1 s de latência. **n é pequeno demais para p95.** Saídas totais desde 12-09 no dev: 7 entregues/lidas na linha de teste, 2 `failed` por allowlist (esperado), 0 retentativas na outbox, fila vazia.
Amostra controlada proposta (só `…2864`, janela com o dono ao telefone, enviada pela tela do Inbox, sem rajadas): 10 textos + 2 imagens + 1 documento, intervalo ≥ 20 s entre envios, medindo p50/p95 de envio, retentativas, entrega/leitura, mídia e ocupação (outbox/conexão). Não há envio nesta etapa: faltam a janela e a confirmação do destino. Teste do dev antigo ≠ teste do candidato: o candidato (HML) não tem canal; amostra real do candidato exige decisão sobre atualizar o dev ou ligar uma linha ao HML.

### 7.6 GO / NO-GO por integração
| Integração | Decisão |
|---|---|
| Dev local sem IA | GO (IA efetivamente desligada; atendimento convencional íntegro) |
| Ambiente HML 0b9f8dc3 | GO como ambiente interno isolado (status PASS; sem canal, sem CRM, sem IA) |
| Worker de saída — simulado | GO (sem perda/duplicidade nos cenários acima; 59 testes) |
| Worker de saída — canal real | GO limitado: 3 saídas reais ao telefone de teste (texto, imagem, texto), 1 tentativa cada, sem duplicata; falta amostra maior e p50/p95 |
| CRM K3G — leitura | GO (verificado ao vivo, 4×200, 400–424 ms, 600/min) |
| CRM K3G — escrita privada no 28677 | GO (1 nota privada gravada, 201, sem duplicata, status inalterado); nota pública fora de escopo |
| CRM K3G — anexo no 28677 (H2b) | GO **só para arquivo sintético** (1 upload, 201, `eventId` = follow-up privado, download 200 autenticado/401 anônimo, nenhum campo alterado). **NO-GO para anexo confidencial/de cliente** (herança de privacidade, ACL de download, notificações e escopo da chave sem prova); conector completo não exercido |
| WhatsApp real (H3/H4) | GO com cliente simulado `…2864` (texto/áudio/imagem; PDF com ressalva F2). Linha …8736 é real: nada enviado a ela. H6 GO (chamado 28684 criado e sincronizado; F3 ressalva de UX) |
| Copiloto/Gemini com dados reais | NO-GO (HIGH de revogação; Free Tier; inalterado) |
| HML candidato `05431787` (2026-12-13) | GO como ambiente interno isolado (status PASS 52/52; sem canal, sem CRM, allowlist fechada, IA/Copiloto/automações off; F2/F3 e CP.09 presentes; sem as correções visuais) |
| J-CRM (follow-up privado + TXT pelo produto, CRM 28689) | GO sintético, com ressalva: 2 follow-ups + 2 uploads em vez de 1+1 (ação do dono); integridade, privacidade e ausência de efeitos locais comprovadas; notificação externa só "não observada" |
| WhatsApp/worker real — amostra ampliada | NÃO EXECUTADA: linha de base fraca (n=4), faltam janela e confirmação do destino; coletor pronto |
| Anexo confidencial de cliente | NO-GO (inalterado) |

## 8. Dependem do dono (lista mínima)
1. (feito pelo dono em 2026-12-12) chamado de teste 28684 encerrado no CRM.
2. Integrar `fix/hom01-f2-f3` (F2 e F3) em `integ/omnira-copilot-ops-readiness`: exige nova autorização de fast-forward local.
3. **H7:** avaliador e horário do Workspace.
4. Standing: HIGH de revogação, Gemini pago/chave PROD separada, LGPD/retenção.
5. Enviar ao time do CRM as 5 perguntas da §7.9 (efeitos de `isPrivate`, herança de privacidade do anexo, ACL do download, escopo da chave, idempotência/órfãos); sem resposta, anexos confidenciais ficam NO-GO.
6. Decidir sobre a jornada J-CRM (`HOM01-NEXT-JOURNEYS.md` §2): o 28677 não é alcançável pelo fluxo normal (conversa fechada, canal desconectado, sem "ligar chamado existente"); a opção recomendada cria 1 chamado de teste novo na K3G Solutions e precisa de autorização específica.
7. Ambiente para Workspace/H7 (CP.09 não está no dev) e integração das correções visuais (`fix/cp09-visual-review`).
