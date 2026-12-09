# Hub — guia do operador

Estado: `LAB` (piloto interno supervisionado; **não** é produção geral). Sinais e alertas: `HUB-ALERTS.md`. Roteiro de teste ao vivo: `HUB-LIVE-TEST-SCRIPT.md`. Implantação/reversão: `docs/architecture/HUB-MIGRATION-GUIDE.md`.

## 1. Chaves de funcionamento (`.env` do compose)

| Variável | Valor em produção | Efeito |
|---|---|---|
| `OMNIRA_HUB_API_ENABLED` | true | rotas do agente (`/hubs/...`, caixa agregada, sinal de mudança) |
| `OMNIRA_HUB_ADMIN_API_ENABLED` | true | painel de instâncias/empresas (operador/administrador) |
| `OMNIRA_HUB_ACCESS_API_ENABLED` | true | painel `/acessos` (somente `hub_admin`) |
| `OMNIRA_HUB_SERVE_ENABLED` | true | atender uma empresa pelo Hub (`X-Omnira-Acting-As`) |
| `OMNIRA_HUB_LEGACY_INBOX_ENABLED` | true (padrão) | inbox legado por item (`/hubs/{id}/inbox/{item}…`, `/hubs/{id}/events`); `false` = 410 Gone apontando para o Workspace, e a tela mostra aviso em vez da lista. Reversível; uso em `omnira_hub_legacy_inbox_requests_total{route}` |
| `OMNIRA_HUB_PROJECTOR_ENABLED` / `_INTERVAL_SECONDS` | true / 60 | projeção da caixa agregada (worker) |
| `OMNIRA_HUB_DISTRIBUTOR_ENABLED` / `_INTERVAL_SECONDS` | true / 15 | distribuição automática dos pools (worker) |
| `OMNIRA_SESSION_CTX_KEY` | (segredo, arquivo 600) | chave do contexto de sessão assinado (ADR-0042) |
| `OMNIRA_SESSION_CTX_REQUIRE_ENFORCE` | true | o processo recusa subir se o banco não estiver em `enforce` |
| `OMNIRA_ORIGIN_CHECK`, `OMNIRA_ALLOWED_ORIGINS` | padrão ligado | checagem de mesma origem nas escritas por cookie |

Desligar uma flag some a rota (404 uniforme) sem tocar nos dados.

## 2. Rotina

- **Saúde:** cron `*/5` roda `scripts/hub-health-check.sh` (estado e último resultado em `/var/log/omnira/hub-health-check.log`). `OK reason=hub_signals_fresh` é o normal; `WARN`/`CRIT` trazem o motivo (projetor atrasado, contexto assinado recusado, enforce desligado).
- **Provisionar:** `omnira-hubctl` (`hub create|status`, `member add|remove`, `contract create|status`, `grant add|revoke`, `serving ceiling|grant`, `platform-operator add|revoke|list`, `reconcile`, `distribute`, `show`). Dia a dia pelo painel `/acessos`; `hubctl` é o caminho de emergência/auditoria.
- **Filas do contrato (migration 000219, ADR-0062 "Escopo do Hub"):** três modos explícitos. `contract create ... --queues all` (todas as filas e conversas sem fila), `--queues ID,ID` (só essas), `--queues none` ou sem `--queues` (nenhuma: o padrão de contrato novo e de instância criada pelo painel). Trocar: `contract scope --hub H --tenant T --queues all|none|ID,...` ou o painel de Instâncias (Todas/Filas específicas/Nenhuma, com confirmação). Contrato anterior à 000219 sem lista aparece como `legacy_all` ("NEEDS REVIEW" no `show`, aviso no painel): continua com todas as filas até alguém escolher.
- **Modos do painel = chaves (migration 000229, W5/W6 passo 2):** "Só leitura" grava o preset `leitura` (conversas das filas do contrato, anexos recebidos, ficha do contato) e "Ler e responder" grava `atendimento` + `conversation.transfer` (também assume, responde e transfere a colega, como o inbox do Hub permitia; o preset `atendimento` do hubctl não muda), sempre dentro do teto do contrato (`serving ceiling`). "Responder" nunca estreita chaves escolhidas antes pelo hubctl (ex.: `completo_fin`); "Ler" mantém só a parte de leitura delas; concessão revogada e renovada começa do preset. A coluna de cada instância mostra as filas do contrato e avisa quando o teto não tem `conversation.read` (o Workspace não abre; subir o teto é `serving ceiling`). `hubctl grant add` continua sem chaves: complete com `serving grant --preset`.
- **Revisão das concessões antigas (000229):** concessões vivas sem chaves receberam só o que o inbox do Hub já dava (ler → `conversation.read`; responder → + `conversation.claim`, `conversation.reply`, `conversation.transfer`), dentro do teto, e ficaram marcadas "Revisar" na matriz, com o que não foi liberado (anexos, ficha do contato, ou chave fora do teto). Respostas: "Manter como está" (auditado `hub.grant.review_kept`) ou "Liberar o modo completo" (grava as chaves do modo). Qualquer escrita de chaves (painel, `serving grant`, "Manter") vira decisão explícita: o down da 000229 só devolve `{}` a quem ainda tem exatamente as chaves do backfill sem ninguém ter escolhido depois. Antes de aplicar a 000229 em produção, rodar `docs/ops/HUB-GRANTS-PROD-COUNT.sql` (só leitura, só agregados) com o papel dono (as tabelas têm RLS: outro papel conta menos).
- **Contratos `legacy_all` (aba Instâncias):** a tabela "Contratos para revisar" lista empresa titular, hub, operação, escopo, filas da instância e atendentes; a escolha (Todas / Filas específicas / Nenhuma) é feita no cartão da instância e só vale depois de "Confirmar filas" (auditado `platform.company.queue_scope_changed`). Sem confirmação nada muda.
- **Grupos de WhatsApp pelo Hub (ADR-0062 G4, migration 000217):** fechado por padrão. Abrir para uma empresa: `serving ceiling --keys ...,conversation.read,group.read` (teto do contrato) e `serving grant --keys ...,conversation.read,group.read` (cada pessoa). Nenhum preset inclui `group.read`. Quais grupos = as filas que o contrato já cobre (`service_scope.queue_ids`). `group.manage`/`group.ai.*` são recusados pelo hubctl (nunca delegáveis). Antes de reverter a 000217, retirar `group.read` de todos os tetos e concessões (o down recusa).
- **Quando algo para de aparecer na aba "Todas":** (1) `hub-health-check`; (2) o projetor está vivo? (`omnira_hub_projector_last_success_timestamp_seconds`); (3) contrato/concessão vigentes? (`hubctl show`); (4) a empresa está suspensa? (suspensa = nenhum caminho a serve).
- **Revogar:** desativar a concessão/contrato corta o acesso em até ~15 s nos fluxos abertos (vigia do SSE) e imediatamente nas próximas requisições.

## 3. O que NÃO fazer

Desligar RLS, usar o papel dono para atender, editar `app.*` à mão, publicar segredo em fila/audit, mexer em Keycloak/host/ACL de NATS/Valkey sem ordem do dono (ver a lista de pendências do dono em `HUB-VERIFICATION-STATUS.md`).

## 4. Backup e restauração

Backup antes de toda migration. Restauração provada em cluster novo (`scripts/backup-restore-hub-check.sh`). Procedimento completo em `docs/ops/BACKUP-CLOUD.md` e `HUB-MIGRATION-GUIDE.md`.
