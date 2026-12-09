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
  `<dígitos>@s.whatsapp.net` (viram o mesmo telefone), `<id>@lid`, `<id>@g.us`; separados por vírgula/espaço/ponto e vírgula, numa linha só (quebra de linha = erro). Entrada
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
- Marcador de homologação do banco (uma vez, como dono do banco de homologação; **nunca** em produção). Prova para o preflight que api,
  worker e scripts usam o banco de homologação, e não produção nem uma réplica dela:

  ```sql
  CREATE SCHEMA omnira_homolog;
  CREATE TABLE omnira_homolog.marker (id uuid PRIMARY KEY, created_at timestamptz NOT NULL DEFAULT now());
  INSERT INTO omnira_homolog.marker (id) VALUES (gen_random_uuid()) RETURNING id;   -- copiar o id para HOMOLOG_DB_MARKER
  GRANT USAGE ON SCHEMA omnira_homolog TO omnira_app;                             -- usuário da OMNIRA_DATABASE_URL dos serviços
  GRANT SELECT ON omnira_homolog.marker TO omnira_app;
  GRANT USAGE ON SCHEMA omnira_homolog TO <usuário PGUSER dos scripts>;            -- se for outro
  GRANT SELECT ON omnira_homolog.marker TO <usuário PGUSER dos scripts>;
  ```

  O schema fica fora do schema da aplicação (as migrations não o tocam). O valor vai para `HOMOLOG_DB_MARKER` no arquivo de homologação.
  O banco de homologação tem nome próprio (ex. `omnira_hl`), em `HOMOLOG_DB_NAME`: o `current_database()` das três conexões (scripts, api,
  worker) precisa ser esse nome, e ele não pode estar em `HOMOLOG_FORBIDDEN_DB_NAMES` (padrão `omnira_dev,omnira,omnira_prod,
  omnira_production,postgres`; `omnira_dev` é o nome padrão do banco no `docker-compose.yml` de produção).
  **O marcador nunca sai da homologação:** todo dump do banco de homologação para outro ambiente usa
  `pg_dump --exclude-schema=omnira_homolog`; dump de homologação nunca é restaurado em produção. Se o schema `omnira_homolog` aparecer em
  qualquer banco fora da homologação, o operador o remove lá: `DROP SCHEMA omnira_homolog CASCADE;`.
- Registrar antes de começar: commit, versão do WAHA, engine; `HOMOLOG_SINCE` = horário de início no arquivo de homologação.

## Scripts (`scripts/waha-homologation/`)

| Script | O que faz | Escreve? |
|---|---|---|
| `preflight.sh` | aborta se faltar algo: arquivo seguro (caminho canônico, symlink resolvido); alvos não-produção; flags de api/worker; `OMNIRA_DATABASE_URL` da api e do worker leva ao mesmo banco que os scripts leem: o `dbident` (mesmo parser `pgxpool` dos serviços, compilado sempre do fonte do repo) **conecta** somente leitura com a URL do serviço — no modo docker de um container efêmero na rede do serviço, URL por stdin — e exige, nela e na conexão dos scripts (`PG*`), `omnira_homolog.marker` = `HOMOLOG_DB_MARKER` (uma linha) e `pg_is_in_recovery()` = false (réplica recusada) e `current_database()` = `HOMOLOG_DB_NAME` (fora de `HOMOLOG_FORBIDDEN_DB_NAMES`); sem marcador, outro marcador ou erro = FAIL (falha fechada — produção não tem o schema); host de produção conhecido = FAIL; a URL nunca é impressa nem vai para argv; cada variável conferida aparece uma única vez no ambiente do serviço; commit implantado = `HOMOLOG_EXPECTED_COMMIT` (docker: tag `sha-<commit>` **e** id da imagem em execução = id atual dessa tag); WAHA alcançável e sessão WORKING (só `GET /api/sessions/{nome}`); número da sessão = número de teste; webhook = `HOMOLOG_EXPECTED_WEBHOOK_PREFIX/<conexão>`; grupo registrado, `enabled`, na conexão certa; allowlist definida, numa linha, cada entrada válida pelas mesmas regras do worker e exatamente o grupo + 2 participantes distintos após normalização (falta de qualquer um = FAIL); `HOMOLOG_HUB_AGENT_USER_ID` obrigatório (ausente = FAIL, os passos 11 e 13 fazem parte do roteiro); grant vivo do agente do Hub com `group.read`, teto com `group.read`, escopo `listed` | não |
| `evidence.sh <passo>` | contagens por passo: conversas do grupo, contatos (total e criados desde T0), mensagens por direção/estado, por pessoa × device, motivos de falha, tipos, citações, **duplicatas por `provider_message_id`**, presas em `queued`, captura, webhooks por tipo, sessões de serviço, tarefas, `audit_events` do agente do Hub | não (só o arquivo de evidência) |
| `reconnect-check.sh` | depois de cada passo (obrigatório nos 8–10): sessão WORKING, 0 duplicata, 0 mensagem gravada na captura e na conversa, 0 presa em `queued` > 2 min; mostra `uncertain`/`failed` | não |
| `sim/stack.sh`, `sim/run-roteiro.py`, `sim/fake-waha.py`, `sim/fake-clamd.py` | **só simulação local**: stack descartável e o roteiro contra o WAHA/clamd simulados | só no stack descartável |

Origem das flags/versão no preflight: `HOMOLOG_SERVICE_ENV=docker` (lê `docker inspect` em JSON dos containers, valor inteiro; versão pela
tag `sha-<commit>` da imagem e pelo id imutável da imagem em execução, `docker inspect -f '{{.Image}}'`, igual a `docker image inspect -f '{{.Id}}' <repo>:sha-<commit>`) ou `file` (arquivos KEY=VALUE com as mesmas regras do arquivo de homologação — 600, dono, fora do git —, recusados
se alguma linha não for KEY=VALUE ou tiver aspas desbalanceadas; versão = `git rev-parse` de `HOMOLOG_DEPLOYED_TREE`, recusando árvore com
alteração). Testes: `scripts/waha-homologation/test-scripts.sh` (bash puro, sem rede/banco; temporário em `TEST_TMPDIR`/`TMPDIR`/`/tmp`) e
`scripts/waha-homologation/test-service-db.sh` (dois clusters Postgres descartáveis + modo docker; precisa de docker e go). O preflight
precisa de `go`: compila o `dbident` do fonte do repo a cada execução (sem binário externo); sem `go` = FAIL. A réplica
(`pg_is_in_recovery()` = true) é testada só com um dbident falso em `test-scripts.sh`; não subimos réplica física nos testes. A api
não expõe o commit em HTTP.

## Roteiro (executar em ordem; `evidence.sh <passo>` e `reconnect-check.sh` depois de cada um; parar no primeiro "abortar")

Simulado local = execução de 2026-12-08 (ver "Execução simulada"). SIM_PASS = os caminhos do OMNIRA fizeram o esperado contra o WAHA
simulado; SIM_PARTIAL = só parte do passo é simulável; nada disso substitui a coluna "homologação real".

| # | Passo | Esperado | Evidência | Simulado local | Homologação real |
|---|---|---|---|---|---|
| PF | `preflight.sh` | PASS; com allowlist suja ou arquivo 644, aborta | saída do preflight | SIM_PASS (PASS; allowlist com número extra → exit 1; arquivo 644 → exit 2; árvore com alteração não commitada → FAIL) | não executado |
| 1 | Participante A manda texto no grupo | Conversa do grupo aparece no Workspace do `tenant_agent`; autor = nome de A (ou fallback), sem contato criado | print + `contacts.total` antes/depois | SIM_PASS (conversa aberta; autor "Participante A"; contatos 0→0) | não executado |
| 2 | Agente assume e responde texto | Mensagem chega no grupo uma única vez; aparece com o nome do agente; estado vai a enviado → entregue (se o WAHA mandar ack de grupo) | print do celular + `messages.outbound.*` | SIM_PASS (1 chamada sendText ao grupo; `delivered` com ack DEVICE simulado) | não executado |
| 3 | Eco do passo 2 | Nenhuma linha duplicada em `messages` (eco descartado como nosso) | `duplicates.provider_message_id` = 0 | SIM_PASS (eco fromMe com o mesmo id: 1 linha) | não executado |
| 4 | Agente responde **citando** a mensagem de A | Citação aparece no WhatsApp | print | SIM_PASS (`reply_to` enviado ao WAHA; aparência no WhatsApp não simulável) | não executado |
| 5 | Agente envia imagem, documento (PDF) e áudio | Chegam uma vez cada; citação em mídia: registrar se o WAHA respeitou `reply_to` (hoje não confirmado) | prints + `messages.type.*` | SIM_PASS (PNG, PDF, OGG: 1 chamada cada, `reply_to` nas 3; se o WAHA real respeita `reply_to` em mídia continua não confirmado) | não executado |
| 6 | Participante B manda imagem, áudio e documento | Mídia baixada e visível no Workspace; remetente B | print | SIM_PASS (3 mídias baixadas do WAHA simulado → `clean` com antivírus SIMULADO; remetente B) | não executado |
| 7 | Participante digita do **celular do número de teste** | Entra como saída "device" na conversa aberta; nunca abre atendimento | `messages.outbound.device_echo_or_system` | SIM_PASS (saída device sem `sent_by_user_id`; nenhuma conversa nova) | não executado |
| 8 | Reenvio/duplicata: mesmo webhook entregue 2× (repetir pelo painel do WAHA, se houver) | Uma linha só | `duplicates.provider_message_id` = 0 | SIM_PASS (webhook reentregue + mesmo id em outro evento: 1 linha) | não executado |
| 9 | Derrubar e religar a sessão WAHA | Mensagens do período chegam ou ficam explicitamente pendentes; nada duplicado | `reconnect-check.sh` | SIM_PARTIAL (STOPPED→WORKING, mensagem pós-religar 1×, `reconnect-check` PASS; a fila do celular durante a queda não é simulável) | não executado |
| 10 | Envio com falha (desligar a sessão e enviar) | Mensagem fica `failed`/`uncertain` visível ao agente; nada reenviado sozinho em duplicata | print + `messages.failure_reason.*` | SIM_PASS (WAHA simulado responde 422 → `failed`/`rejected`; 1 tentativa, sem reenvio). O código real do WAHA com sessão caída fica para confirmar | não executado |
| G | Guarda: resposta a um contato fora da allowlist | `failed` / `recipient_not_allowlisted`, nenhuma chamada ao WAHA | `messages.failure_reason.recipient_not_allowlisted` + log | SIM_PASS (`failed`/`recipient_not_allowlisted`, 0 chamadas ao WAHA; log só `recipient_hint=…0000`) | não executado (só provocar com um 3º número da K3G, nunca cliente) |
| 11a | O `tenant_agent` **libera** a conversa do grupo (Desatribuir / `POST .../inbox/conversations/{id}/unassign`) | Conversa fica sem responsável; só um responsável por vez (ADR-0061 G4), sem isso o agente do Hub recebe 409 ao assumir | `audit.all.conversation.unassigned.success` | SIM_PASS (unassign 200 antes do passo 11) | não executado |
| 11 | Agente do Hub (operação do cliente) vê o grupo, lê histórico, responde e cria/conclui tarefa | Funciona dentro do escopo; identidade real do agente na auditoria | `audit.hub_agent.*`, `tasks.*` | SIM_PASS (projeção no Hub; ler 200, assumir 200, responder 202→`sent` com autor = agente do Hub; sessão de serviço, tarefa criada e concluída; 5 `audit_events` com o id do agente) | não executado |
| 12 | Encerrar atendimento; A manda nova mensagem | Novo atendimento abre; histórico anterior preservado | print + `group.conversations.*` | SIM_PASS (finalizar pelo agente do Hub 200; nova mensagem abriu conversa nova; 14 mensagens preservadas na anterior) | não executado |
| 13 | Revogar o grant do agente do Hub com o Workspace aberto | Grupo some sem reload (SSE) e API passa a negar | print + resposta 403/404 | SIM_PARTIAL (grant revogado → API 404; sumiço sem reload via SSE só no navegador) | não executado |

**Abortar** e reportar se: mensagem chegar duplicada no grupo, mensagem for para outro grupo/contato, o agente do Hub ver grupo fora da
fila, algo for enviado sem ação de pessoa, `preflight.sh` ou `reconnect-check.sh` falhar.

## Execução simulada (local, 2026-12-08)

Comando: `SIM_DIR=<dir fora do repo> scripts/waha-homologation/sim/stack.sh up && SIM_DIR=... python3 scripts/waha-homologation/sim/run-roteiro.py`
(depois `stack.sh down`, que remove containers e volumes). Componentes: **WAHA SIMULADO** (`sim/fake-waha.py`: endpoints de sessão, `new-message-id`,
`sendText/Image/File/Voice/Video`, `groups`, `files`, webhooks `message.any`/`message.ack`/`session.status` assinados HMAC-SHA512, eco fromMe e acks
SERVER/DEVICE; responde 422 a envio com sessão parada), **clamd SIMULADO** (`sim/fake-clamd.py`, sempre `stream: OK`), Postgres 16 e NATS
descartáveis (containers rotulados `com.omnira.integration-test`, portas só em 127.0.0.1), migrations 000001→000225 em modo de contexto de
sessão `measure` (o sim cria fixtures como owner), seed de desenvolvimento, **api e worker reais** compilados desta branch, login de
desenvolvimento, worker com `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=<grupo>,<A>,<B>`. Agente do Hub semeado como o `hubctl` faz (contrato
`listed` na fila padrão, teto e grant com `group.read`).

Resultado da execução final (run4, 2026-12-08): 20 verificações, **0 SIM_FAIL**, 2 SIM_PARTIAL (9 e 13). Fim: `duplicates.provider_message_id=0`,
`stuck.queued_over_2min=0`. As execuções anteriores acharam e corrigiram defeitos **do próprio harness/scripts** (cabeçalho do psql lido como
valor; coluna de autor; o agente elegível para atribuir é o `tenant_agent`, não o admin; o agente do tenant precisa liberar a conversa antes do
agente do Hub assumir) — nenhum defeito do OMNIRA apareceu.

O que a simulação **não** prova: comportamento real do WhatsApp/WAHA (entrega, ack de grupo, citação visível, `reply_to` em mídia, código de
erro com sessão caída, reconexão com fila do celular, `@lid` dos participantes), antivírus real, SSE no navegador, Keycloak/OIDC.

## Resultado (homologação real)

| Data | Commit | WAHA/engine | Passos OK | Falhas | Responsável |
|---|---|---|---|---|---|
| — | — | — | não executado | — | — |
