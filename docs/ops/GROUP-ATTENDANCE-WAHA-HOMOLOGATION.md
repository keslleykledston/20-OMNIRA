# Homologação real: atendimento de grupo pelo WAHA (ADR-0061)

Estado: **preparação completa; homologação real NÃO executada.** Nada aqui foi rodado contra WAHA real, número real ou grupo real. A
coluna "simulado local" registra o resultado de uma execução contra um **WAHA SIMULADO** (`scripts/waha-homologation/sim/fake-waha.py`),
Postgres descartável e a api/worker reais desta branch — prova os caminhos do OMNIRA e os scripts, **não** prova o WhatsApp. Só vale como
aprovado depois de executado de verdade, com evidência anexada na tabela do fim.

## O que o dono precisa fornecer (pedido único)

1. **Ambiente de homologação** isolado da produção: host, banco, NATS e MEDIA_DIR próprios, com esta branch implantada (commit
   registrado). Nunca o `omnira-remoto` de produção. `OMNIRA_ENV` diferente de `production`.
2. **Instância WAHA de homologação** (container próprio, chave própria) com uma sessão pareada num **número de teste** — não o número de
   atendimento real. Engine registrada (GOWS/NOWEB/WEBJS) e versão do WAHA.
3. **Grupo exclusivo de teste** criado por esse número, com **2 participantes autorizados** (celulares de pessoas da K3G que aceitam
   receber mensagens de teste) e mais ninguém. Nenhum cliente real no grupo.
4. **Pessoas e acessos no OMNIRA:**
   - um usuário `tenant_agent` do tenant de teste, membro da fila do grupo;
   - um agente de um Hub (organização operadora) com **contrato** do Hub com o tenant de teste com escopo de filas `listed` contendo a
     fila do grupo e teto (`delegable_permissions`) com `conversation.read/claim/reply/finalize`, `media.read`, `group.read`,
     `service.read/create/update/close`; e **grant** da pessoa com as mesmas chaves e `can_reply` (via `omnira-hubctl`: `contract create
     --queues <fila>`, `serving ceiling --keys ...,group.read`, `grant add --reply`, `serving grant --keys ...`);
   - o projetor do Hub ligado no worker (`OMNIRA_HUB_PROJECTOR_ENABLED=true`) ou um `omnira-hubctl reconcile` depois de abrir a conversa.
5. **Allowlist de destinatários preenchida** no worker de homologação: `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=<id do grupo>@g.us,<+E164 do
   participante A>,<+E164 do participante B>` — e mais nada. Com ela, qualquer outro destino falha como `recipient_not_allowlisted`
   **antes** de chamar o WAHA (ver "Guarda de destinatários").
6. **Credenciais** entregues pela forma segura abaixo (arquivo de homologação 600 fora do git) — nunca por chat, argumento de linha de
   comando, commit ou log.
7. Uma janela de ~1 h com os 2 participantes disponíveis para mandar texto, mídia, áudio e documento do celular.

## Credenciais (forma segura)

- Um único arquivo `~/.config/omnira-homolog/homolog.env` (modelo: `scripts/waha-homologation/homolog.env.example`), **modo 600**, dono =
  quem roda, **fora de qualquer repositório git**. Os scripts recusam o arquivo se o modo não for 600/400, se o dono for outro ou se ele
  estiver dentro de uma árvore git (testado: modo 644 → `ABORT ... must be 600`).
- Chave do WAHA: vai ao `curl` pela entrada padrão (`-K -`), nunca em `argv`. Senha do Postgres: variáveis `PG*` do libpq, nunca URL em
  `argv`. Toda sessão SQL dos scripts é forçada a `default_transaction_read_only=on`.
- Saídas (evidência) em `~/.local/state/omnira-homolog/evidence` (700, arquivos 600): só contagens, estados e classes — nunca conteúdo
  de mensagem, nunca telefone completo (máscara `+…0001`, `…0077@g.us`).
- Hosts de produção (`omnira.k3gsolutions.com.br`, `auth.omnira.k3gsolutions.com.br`, `omnira-remoto`; ajustável em
  `HOMOLOG_PRODUCTION_HOSTS`) são recusados como alvo de WAHA, webhook e banco.

## Guarda de destinatários (`OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST`)

- Opcional; vazia = comportamento atual. Definida = lista completa de destinos permitidos: `+E164`, `<dígitos>@c.us`,
  `<dígitos>@s.whatsapp.net` (viram o mesmo telefone), `<id>@lid`, `<id>@g.us`; separados por vírgula/espaço/ponto e vírgula. Entrada
  inválida = o worker **não sobe**.
- Aplicada no ponto único de saída: `ChannelService` (`internal/channels/application/recipient_guard.go`) — `SendText`, `SendMedia`,
  `SendTemplate`, `SendInteractive`. Todos os caminhos passam por ali: resposta do agente e do agente do Hub, fluxo/automação, avisos
  automáticos, lembretes, sugestões do copiloto enviadas (todos via fila de `messages` → worker de entrega) e o alerta de SLA de grupo.
- Estrita: todo endereço que a mensagem carrega (chat id do provedor **e** E.164, quando ambos existem) tem de estar na lista. Um contato
  endereçado por `@lid` exige o `@lid` na lista.
- Recusa: erro `ports.ErrRecipientNotAllowed` → mensagem `failed` com motivo `recipient_not_allowlisted` (texto na UI: "Envio bloqueado:
  este ambiente de homologação só envia para os destinos de teste autorizados"), nunca retentada. Log
  `channel: outbound recipient refused ... recipient_kind=group recipient_hint=…0078` e métrica
  `channel_outbound_recipient_blocked_total{operation,recipient_kind}` — sem endereço completo.
- Limite conhecido: a reserva de id (`GET /api/{sessão}/new-message-id`, sem efeito de entrega) ainda acontece antes da recusa.
- Testes: unitários (`internal/channels/application/recipient_guard_test.go`, `internal/worker/delivery/group_send_test.go`) e
  integração em Postgres real (`internal/worker/delivery/recipient_guard_integration_test.go`: outro grupo e contato fora da lista →
  `failed/recipient_not_allowlisted` sem chamar o provedor; o grupo da lista sai).

## Configuração (feita por nós no ambiente de homologação)

- api: `OMNIRA_WAHA_ENABLED=true`, `OMNIRA_GROUP_CONVERSATIONS_ENABLED=true`, `OMNIRA_WORKSPACE_OPS_ENABLED=true`,
  `OMNIRA_HUB_API_ENABLED=true`, `OMNIRA_HUB_SERVE_ENABLED=true`, `OMNIRA_SERVICE_CONTEXT_ENABLED=true`; para mídia de saída
  `OMNIRA_OUTBOUND_MEDIA_ENABLED=true` + `OMNIRA_MEDIA_DIR` + `OMNIRA_CLAMAV_ADDR` (antivírus real).
- worker: `OMNIRA_WAHA_ENABLED=true`, `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=...` (item 5), `OMNIRA_HUB_PROJECTOR_ENABLED=true`, mesmo
  `OMNIRA_MEDIA_DIR`.
- Conexão: Canais → criar conexão WAHA (aceite de risco) → iniciar sessão (o webhook é registrado com `OMNIRA_PUBLIC_BASE_URL` do ambiente
  de homologação) → parear o número de teste. A conexão só fica `active` (e o webhook só é aceito) depois que o status da sessão é lido
  como WORKING.
- Grupo: Grupos → adicionar o grupo de teste e deixá-lo `enabled` (nunca `pending`/`excluded`). Com
  `OMNIRA_GROUP_CONVERSATIONS_ENABLED` a primeira mensagem de participante abre a conversa do grupo na fila da linha/padrão.
- Registrar antes de começar: commit, versão do WAHA, engine; `HOMOLOG_SINCE` = horário de início no arquivo de homologação.

## Scripts (`scripts/waha-homologation/`)

| Script | O que faz | Escreve? |
|---|---|---|
| `preflight.sh` | aborta se faltar algo: arquivo seguro; alvos não-produção; flags de api/worker; commit implantado = `HOMOLOG_EXPECTED_COMMIT`; WAHA alcançável e sessão WORKING (só `GET /api/sessions/{nome}`); número da sessão = número de teste; webhook = `HOMOLOG_EXPECTED_WEBHOOK_PREFIX/<conexão>`; grupo registrado, `enabled`, na conexão certa; allowlist definida e **só** com o grupo + 2 participantes; grant vivo do agente do Hub com `group.read`, teto com `group.read`, escopo `listed` | não |
| `evidence.sh <passo>` | contagens por passo: conversas do grupo, contatos (total e criados desde T0), mensagens por direção/estado, por pessoa × device, motivos de falha, tipos, citações, **duplicatas por `provider_message_id`**, presas em `queued`, captura, webhooks por tipo, sessões de serviço, tarefas, `audit_events` do agente do Hub | não (só o arquivo de evidência) |
| `reconnect-check.sh` | depois de cada passo (obrigatório nos 8–10): sessão WORKING, 0 duplicata, 0 mensagem gravada na captura e na conversa, 0 presa em `queued` > 2 min; mostra `uncertain`/`failed` | não |
| `sim/stack.sh`, `sim/run-roteiro.py`, `sim/fake-waha.py`, `sim/fake-clamd.py` | **só simulação local**: stack descartável e o roteiro contra o WAHA/clamd simulados | só no stack descartável |

Origem das flags/versão no preflight: `HOMOLOG_SERVICE_ENV=docker` (lê `docker inspect` dos containers; versão pela tag `sha-<commit>`
da imagem) ou `file` (arquivos KEY=VALUE 600; versão = `git rev-parse` de `HOMOLOG_DEPLOYED_TREE`, recusando árvore com alteração). A api
não expõe o commit em HTTP.

## Roteiro (executar em ordem; `evidence.sh <passo>` e `reconnect-check.sh` depois de cada um; parar no primeiro "abortar")

Simulado local = execução de 2026-12-08 (ver "Execução simulada"). SIM_PASS = os caminhos do OMNIRA fizeram o esperado contra o WAHA
simulado; SIM_PARTIAL = só parte do passo é simulável; nada disso substitui a coluna "homologação real".

| # | Passo | Esperado | Evidência | Simulado local | Homologação real |
|---|---|---|---|---|---|
| PF | `preflight.sh` | PASS; com allowlist suja ou arquivo 644, aborta | saída do preflight | SIM_RESULT_PF | não executado |
| 1 | Participante A manda texto no grupo | Conversa do grupo aparece no Workspace do `tenant_agent`; autor = nome de A (ou fallback), sem contato criado | print + `contacts.total` antes/depois | SIM_RESULT_1 | não executado |
| 2 | Agente assume e responde texto | Mensagem chega no grupo uma única vez; aparece com o nome do agente; estado vai a enviado → entregue (se o WAHA mandar ack de grupo) | print do celular + `messages.outbound.*` | SIM_RESULT_2 | não executado |
| 3 | Eco do passo 2 | Nenhuma linha duplicada em `messages` (eco descartado como nosso) | `duplicates.provider_message_id` = 0 | SIM_RESULT_3 | não executado |
| 4 | Agente responde **citando** a mensagem de A | Citação aparece no WhatsApp | print | SIM_RESULT_4 | não executado |
| 5 | Agente envia imagem, documento (PDF) e áudio | Chegam uma vez cada; citação em mídia: registrar se o WAHA respeitou `reply_to` (hoje não confirmado) | prints + `messages.type.*` | SIM_RESULT_5 | não executado |
| 6 | Participante B manda imagem, áudio e documento | Mídia baixada e visível no Workspace; remetente B | print | SIM_RESULT_6 | não executado |
| 7 | Participante digita do **celular do número de teste** | Entra como saída "device" na conversa aberta; nunca abre atendimento | `messages.outbound.device_echo_or_system` | SIM_RESULT_7 | não executado |
| 8 | Reenvio/duplicata: mesmo webhook entregue 2× (repetir pelo painel do WAHA, se houver) | Uma linha só | `duplicates.provider_message_id` = 0 | SIM_RESULT_8 | não executado |
| 9 | Derrubar e religar a sessão WAHA | Mensagens do período chegam ou ficam explicitamente pendentes; nada duplicado | `reconnect-check.sh` | SIM_RESULT_9 | não executado |
| 10 | Envio com falha (desligar a sessão e enviar) | Mensagem fica `failed`/`uncertain` visível ao agente; nada reenviado sozinho em duplicata | print + `messages.failure_reason.*` | SIM_RESULT_10 | não executado |
| G | Guarda: resposta a um contato fora da allowlist | `failed` / `recipient_not_allowlisted`, nenhuma chamada ao WAHA | `messages.failure_reason.recipient_not_allowlisted` + log | SIM_RESULT_G | não executado (só provocar com um 3º número da K3G, nunca cliente) |
| 11 | Agente do Hub (operação do cliente) vê o grupo, lê histórico, responde e cria/conclui tarefa | Funciona dentro do escopo; identidade real do agente na auditoria | `audit.hub_agent.*`, `tasks.*` | SIM_RESULT_11 | não executado |
| 12 | Encerrar atendimento; A manda nova mensagem | Novo atendimento abre; histórico anterior preservado | print + `group.conversations.*` | SIM_RESULT_12 | não executado |
| 13 | Revogar o grant do agente do Hub com o Workspace aberto | Grupo some sem reload (SSE) e API passa a negar | print + resposta 403/404 | SIM_RESULT_13 | não executado |

**Abortar** e reportar se: mensagem chegar duplicada no grupo, mensagem for para outro grupo/contato, o agente do Hub ver grupo fora da
fila, algo for enviado sem ação de pessoa, `preflight.sh` ou `reconnect-check.sh` falhar.

## Execução simulada (local, 2026-12-08)

SIM_RUN_DETAILS

## Resultado (homologação real)

| Data | Commit | WAHA/engine | Passos OK | Falhas | Responsável |
|---|---|---|---|---|---|
| — | — | — | não executado | — | — |
