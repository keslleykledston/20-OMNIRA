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
