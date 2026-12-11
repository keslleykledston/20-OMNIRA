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
