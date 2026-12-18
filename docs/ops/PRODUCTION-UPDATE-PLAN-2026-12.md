# Plano de atualização da produção — candidato `767e4083` (2026-12-18)

Estado: **PREPARADO, NÃO EXECUTADO.** Nada foi implantado, nenhuma tag foi criada, o `main` não foi movido. A execução só acontece por ordem
explícita do dono. Este documento é a lista de verificação do dia; os números vêm de leituras somente-leitura feitas em 2026-12-18.

## 1. De onde para onde

| | Produção hoje | Candidato |
|---|---|---|
| Código | `origin/main` = `ce9c8b02` (checkout do host em `ce9c8b0`, árvore limpa) | `integ/omnira-copilot-ops-readiness` = `767e4083` |
| Diferença | — | 589 commits, 1001 arquivos; `ce9c8b02` é ancestral (fast-forward limpo, sem conflito) |
| Schema | `000210_community_user_preferences` (198 linhas em `schema_migrations`) | `000244_copilot_message_blocks` (34 migrations novas: 211–244, a 223 não existe) |
| Banco | `omnira_dev` (usuário `omnira`, 80 MB), container `omnira-postgres` | igual |
| Contêineres | `omnira-api`, `omnira-worker`, `omnira-web` (saudáveis), WAHA `gows-2026.8.2`, Keycloak 25 | api, worker, web novos; WAHA e Keycloak **não são tocados** |

## 2. O que muda na produção SEM ninguém ligar uma flag (decidir antes)

1. **IA passa a exigir orçamento (`OMNIRA_AI_REQUIRE_BUDGET`, padrão `true`).** A produção tem `OMNIRA_AI_ENABLED=true`. Depois da atualização toda
   chamada paga é recusada até existir limite global e preço do modelo em `/admin/consumo-ia`. Resultado: resumo, copiloto e IA de grupo **param**
   até alguém configurar. Opções: (a) deixar o padrão e configurar o orçamento depois — mais seguro, a IA fica fora do ar até lá, coerente com o
   bloqueio HIGH de revogação da IA com dado real; (b) escrever `OMNIRA_AI_REQUIRE_BUDGET=false` no `.env` — mantém o comportamento de hoje (chave
   Free Tier, ver `gemini-key-free-tier-lab-prod`). **Decisão do dono.**
2. **Verificação de origem em requisições com cookie (`OMNIRA_ORIGIN_CHECK`, padrão ligado).** A produção já tem `OMNIRA_AUTH_REDIRECT_URL` e
   `OMNIRA_WEB_BASE_URL` apontando para `https://omnira.k3gsolutions.com.br`, então o host canônico passa. Acessos por outro host (IP, `*.devops.*`
   sem 301) levam 403 em POST. O smoke testa uma escrita pela tela.
3. **Motor de roteamento deixa de ter flag** (`OMNIRA_ROUTING_ENGINE_ENABLED/SINCE` aposentadas, round-robin antigo removido). A produção já roda com o
   motor ligado, então o comportamento fica igual; as duas chaves no `.env` viram inertes.
4. **Imagem padrão do WAHA mudou** no compose para `gows-2026.11.1` (a produção roda `gows-2026.8.2` e `WAHA_IMAGE` não está no `.env`). O deploy usa
   `--no-deps` e nunca recria o WAHA; mesmo assim, **antes de tudo**, fixar `WAHA_IMAGE=devlikeapro/waha:gows-2026.8.2` no `.env` para que um
   `docker compose up` futuro não troque a versão do WhatsApp sem querer.
5. **O compose passou a exigir `OMNIRA_ENV` e `OMNIRA_AUTH_MODE`** (sem padrão). Ambos já existem no `.env` da produção (`development` e `oidc`).
   Não mudar `OMNIRA_ENV` para `production` nesta atualização: isso ativa recusas extras na partida e merece janela própria.
6. `stop_grace_period: 45s` em api/worker: o reinício leva até 45 s por serviço (drenagem), não 10 s.
7. `OMNIRA_HUB_LEGACY_INBOX_ENABLED` vazio = ligado (igual a hoje); `OMNIRA_SERVICE_EXTERNAL_ORDERS_ENABLED` foi removida (sem efeito).
8. **O `docker-compose.override.yml` era VERSIONADO no `main` antigo e esta atualização o remove do repositório** (agora ele é ignorado pelo git e o
   arquivo de host é `deploy/compose/k3g-production.yml`, ligado por `COMPOSE_FILE`). O fast-forward apagou o arquivo do host e a API nova subiu sem o
   `extra_hosts` do Keycloak (falha de descoberta OIDC, não ficou `healthy`). Corrigido em 2026-12-18 restaurando o arquivo exato de `ce9c8b0`
   (`git show ce9c8b0:docker-compose.override.yml > docker-compose.override.yml`, agora untracked/ignorado). **Em qualquer reinstalação ou novo
   checkout, esse arquivo (ou `COMPOSE_FILE` com o `k3g-production.yml`) é obrigatório.** Migrar para `COMPOSE_FILE` fica para depois.

## 3. Continua DESLIGADO (padrões do código; nada a fazer)

`OMNIRA_COPILOT_WORKSPACE_ENABLED`, `OMNIRA_GROUP_CONVERSATIONS_ENABLED`, `OMNIRA_WORKSPACE_OPS_ENABLED`, `OMNIRA_COPILOT_DELEGATED_ENABLED`,
`OMNIRA_COPILOT_MEDIA_ENABLED`, `OMNIRA_RETENTION_EXECUTE_ENABLED`, `OMNIRA_RETENTION_MEDIA_FROM_POLICY`, `OMNIRA_TICKET_STATUS_POLL_ENABLED`,
`OMNIRA_FLOWS_HTTP_ENABLED`, `OMNIRA_AUTH_ADMIN_MFA` (=off), `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST` (vazio = sem guarda, como hoje).
O banco recebe as tabelas dessas funções (migrations), mas nenhuma rota/worker as usa sem a flag. Nenhuma delas deve ser ligada junto com esta
atualização; cada uma tem a sua homologação (`docs/ops/HOM01-OPERATIONAL-HOMOLOGATION.md`).

## 4. Migrations (211–244)

Passam por `tools/migrate-sql.sh` (serviço `migrate`, roda como dono do banco). Política: **só para frente** — `migrate down` não é estratégia de
rollback (PILOT-RUNBOOK §5). Statements que mexem em dado ou em constraint:

| Migration | O que faz | Risco |
|---|---|---|
| 000212 | troca CHECKs de `conversations` (tipo de conversa, parte) | baixo; valida linhas existentes |
| 000217 | troca CHECK de `permission_domains`; remove trigger/função de bloqueio de grupo | baixo |
| 000219 | `UPDATE` em `hub_tenant_service_contracts` (escopo de filas) | backfill; conferir contagem antes/depois |
| 000222 | mescla mensagens de grupo num só armazenamento (promove "gêmeas", move referências) | **maior**: reescreve dados; down recusa se perder histórico |
| 000225 | recria policy RLS de `membership_invitations` | RLS; testes cruzados de tenant cobrem |
| 000227 | amplia CHECK de `messages.message_type` | `ALTER` em tabela grande: validar tempo/lock |
| 000229 | `UPDATE` em `effective_access_grants` (backfill do Hub) | backfill |
| 000239 | política de retenção; função com `DELETE` em `copilot_sessions` | só executa com `OMNIRA_RETENTION_EXECUTE_ENABLED` |

Ensaio local (banco descartável, nunca o real): `scripts/test-migration-sequence.sh 000210_community_user_preferences` — baixa da linha-base de
produção, com dados representativos, aplica 211–244, confere contagens, testa os downs e instalação limpa. **Resultado (2026-12-18): PASS** — `000210 → 000244` com dados representativos (incluindo gêmeas de mensagens de grupo da 000222), downs protegidos recusando quando apagariam histórico, volta à linha-base com esquema idêntico e dados intactos, e instalação limpa. Log: `/data/cafegpt/tmp/omnira-evidence/prod-update-2026-12/migration-sequence-from-210.log`. **Ensaio com dado real (2026-12-18, no próprio host de produção, banco descartável sem porta publicada, limite de 1 GB; o dado não saiu do host):**
restaurado o dump `omnira_dev_20261218T180145Z` (0 erros), `migrate up` terminou com saída 0 em **11 s**, 33 migrations aplicadas, schema `000244_copilot_message_blocks`.
Das 174 tabelas existentes, só mudaram as de semente: `permission_domains` 24→26, `permissions` 65→66, `role_permissions` 107→111 e `schema_migrations`;
**nenhuma linha de dado perdida**; 18 tabelas novas. Contagens: `/data/cafegpt/tmp/omnira-evidence/prod-update-2026-12/prod-rehearsal-counts-{before,after}.txt`.
Não prova o comportamento do código novo sobre o dado migrado; isso é o smoke do §7.

## 5. Antes de começar (nenhum passo abaixo foi feito)

0. **[FEITO 2026-12-18] Backup corrigido.** O cron horário de backup do banco **falha desde 2026-12-07 21:03** (1000 falhas): um `/tmp/omnira-backup.err` vazio, de
   `root`, bloqueia o usuário `omnira` (mesmo defeito de 2026-11-20). Último backup bom: `omnira_dev_20261207T200502Z.dump`. Corrigido em 2026-12-18 (arquivo removido, backup rodado como `omnira`, dump `omnira_dev_20261218T180145Z`, 2780 entradas, schema 000210). Repetir imediatamente antes do `migrate`. Procedimento: remover o arquivo e rodar
   `su -s /bin/bash omnira -c "/usr/local/sbin/omnira-cron-env env BACKUP_DIR=/var/backups /opt/omnira/20-OMNIRA/scripts/backup-omnira-db.sh"`
   (nunca como root); conferir `ls -lt /var/backups/omnira_dev | head` e `tail /var/log/omnira/backup.log`. A cópia externa
   (`/mnt/omnira-backup-external`) estava com erro de I/O em 2026-11-20 e não foi reverificada.
1. Dono confirma a decisão do §2.1 (IA/orçamento) e o horário (api/worker reiniciam; WhatsApp segue conectado porque o WAHA não é tocado).
2. **[FEITO]** `WAHA_IMAGE=devlikeapro/waha:gows-2026.8.2` gravado no `.env` (cópia prévia em `/opt/omnira/private/env-backups/env.pre-waha-pin.20261218`). Era: fixar `WAHA_IMAGE` (§2.4) e copiar o `.env` para `/opt/omnira/private/env-backups/` antes de editar (usar `printf >>`, preserva inode/ACL).
3. **[FEITO]** tags `rollback-pre-767e4083` criadas na produção (api, worker, web) e imagens `sha-767e4083` carregadas lá (nenhum contêiner recriado). Era: imagens do candidato construídas AQUI a partir de worktree limpo em `767e4083` (`20-omnira-{api,worker,web}:sha-767e4083`) e `docker save | gzip |
   ssh omnira-remoto 'docker load'`. Antes: `docker tag 20-omnira-X:latest 20-omnira-X:rollback-pre-767e4083` na produção (api, worker, web).
4. `scripts/production-preflight.sh --static` com o `.env` real (não imprime valores) e `--db` antes do `migrate`.
5. Janela com o dono presente para o smoke; avisar quem opera o WhatsApp.

Imagens do candidato já construídas localmente (worktree limpo em `767e4083`, nada enviado à produção): `20-omnira-api:sha-767e4083`
(`sha256:14da7d5e…`, 141 MB), `20-omnira-worker:sha-767e4083` (62 MB), `20-omnira-web:sha-767e4083` (112 MB).

## 6. Execução (somente com ordem do dono)

Receita de `deploy-recipe-destination-host` (build aqui, `docker save/load`, `scripts/deploy.sh` **não** é usado):

1. Push de `main` só por ordem: ver §8 (fast-forward `ce9c8b02 → 767e4083`, sem tag).
2. No destino: `cd /opt/omnira/20-OMNIRA && git fetch && git merge --ff-only origin/main` (o `migrate` monta o diretório vivo de migrations).
3. `docker compose up migrate` — esperar saída 0; conferir `max(version)=000244_copilot_message_blocks`.
4. `docker tag ...:sha-767e4083 ...:latest` (api, worker, web) e
   `docker compose up -d --no-deps --no-build --force-recreate api` → aguardar `healthy`; depois `worker`; depois `web`.
5. **Não** rodar `up` sem `--no-deps`/serviço nomeado; **não** recriar `waha`, `keycloak`, `postgres`, `nats`, `valkey`.

## 7. Smoke e critérios de parada

- `/` 200 em `https://omnira.k3gsolutions.com.br`; `POST /webhooks/v1/whatsapp/meta` = 401 (nunca 502); login pelo Keycloak.
- Uma **escrita pela tela** com cookie (confirma a verificação de origem, §2.2) — ex.: editar uma preferência própria.
- Inbox abre; conversa existente carrega; mensagem de teste entra e sai pelo número de teste (nunca contato real); sessão WAHA continua `WORKING`.
- Logs de api/worker sem `panic`, sem laço de reinício; `docker ps` com os 3 `healthy`.
- Console `/admin/consumo-ia` mostra o estado do orçamento (§2.1).
- **Parar e reverter** se: migrate sai ≠ 0; api/worker não ficam `healthy`; webhook devolve 5xx; login falha; escrita pela tela dá 403.

## 8. Git

- Branch `integ/omnira-copilot-ops-readiness` já está no origin (`767e4083`). A mudança de `main` é fast-forward (`ce9c8b02` é ancestral) e
  pode ser feita por **PR** (merge commit ou fast-forward conforme a política do repositório) ou por push direto de `main` — qualquer um só por
  ordem do dono. Nenhuma tag.
- `fix/cp09-visual-review` (revisão visual) **não** entra: sem aprovação.

## 9. Rollback

1. **Imagens (rápido):** `docker tag 20-omnira-X:rollback-pre-767e4083 20-omnira-X:latest` + `docker compose up -d --no-deps --no-build
   --force-recreate api worker web`. Funciona se o código antigo aceitar o schema novo. **Isso não foi provado**; as migrations 211–244 só
   adicionam tabelas/colunas e ampliam CHECKs (000227), mas 000212/000217/000222 mudam constraints e dados de grupo.
2. **Banco (se o schema novo quebrar o código antigo):** parar api/worker, restaurar o dump feito no passo 0 (`scripts/backup-restore-check.sh`
   descreve a restauração), subir as imagens `rollback-pre`. Perde-se tudo que entrou depois do backup — por isso o backup é feito imediatamente
   antes do `migrate` e a janela é curta.
3. `migrate down` **não** é rollback (PILOT-RUNBOOK §5).

## 10. Não provado / fora desta atualização

- Rollback das imagens contra o schema novo (§9.1).
- Comportamento do código novo sobre o dado migrado (smoke do §7). Cópia externa do backup: `/mnt/omnira-backup-external` não está montado (só cópia local).
- Ligar qualquer flag do §3; o módulo de atualização (`/admin/plataforma`, ADR-0054) continua sem agente instalado.
- `OMNIRA_ENV=production`, migração para `COMPOSE_FILE`, atualização do WAHA (`gows-2026.11.1`), revisão visual CP.09.

## 11. Execução registrada (2026-12-18, ordem do dono)

Backup `omnira_dev_20261218T221900Z` → `.env` com `OMNIRA_AI_REQUIRE_BUDGET=false` (IA como estava; cópia do `.env` em `env-backups/env.pre-deploy-767e4083.20261218`)
→ checkout da produção em fast-forward para `a70dd5a5` (a partir da branch, sem mexer em `origin/main`) → `migrate` (33 migrations, saída 0, `000244`, 231 linhas)
→ api recriada (1ª tentativa sem `extra_hosts`: não saudável, §2.8) → override restaurado → api, worker e web `healthy` com `sha-767e4083`; WAHA e Keycloak intocados.
Smoke público: `/` 200, webhook Meta 401, `/healthz` 200, realm OIDC 200, `/admin/` 200, `/internal/*` 404, API sem token 401. Sessões WhatsApp do WAHA estavam
desconectadas ANTES do deploy (erros horários de websocket há 48 h; última mensagem entrada em 2026-12-05): não relacionado.
