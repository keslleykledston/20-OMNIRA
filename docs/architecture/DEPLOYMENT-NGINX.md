# Implantação: ambientes, Compose, produção com Keycloak e borda Nginx

Documento canônico de implantação (CLAUDE.md aponta para cá). Atualizado em 2026-12-08 (branch `simp/compose-prod`).
Estados honestos: o que está marcado **VALIDADO** foi executado em ambiente isolado (seção 9); o que depende do host de
produção está marcado **PENDENTE (dono)** e não foi executado.

## 1. Topologia de produção (K3G)

```text
Internet -> NPM externo (proxy.k3gsolutions.com.br, TLS Let's Encrypt)
         -> nginx do host destino (/etc/nginx/sites-available/omnira, ACL: só o NPM entra)
         -> omnira-web (nginx do container: SPA + proxy de /api e /webhooks) -> omnira-api
Keycloak: https://auth.omnira.k3gsolutions.com.br (mesmo NPM) -> omnira-keycloak (:8888)
```

Host canônico: `https://omnira.k3gsolutions.com.br` (os nomes `*.devops.*` só redirecionam). Produção roda no host destino
(`/opt/omnira/20-OMNIRA`, `docker compose` como root porque o `.env` não é legível por outros usuários). Este host antigo só
faz build e guarda worktrees.

Rotas que **nunca** saem pela borda: `/internal/*` (o `web/nginx.conf` devolve o index da SPA, não o backend), `/debug/*`,
`/pprof/*` (não existem no binário). Health para a borda: `GET /healthz` no container. Encaminhar `Host`, `X-Forwarded-For`,
`X-Forwarded-Proto`, `X-Request-ID`. SSE (`.../events`) já tem `proxy_buffering off` no `web/nginx.conf`.

**Copiloto (CP.06/CP.08):** `POST …/copilot/messages` e `POST …/copilot/proposals/{id}/confirm` podem levar bem mais de 15 s (laço de chamadas ao modelo e ao CRM). Só essas duas rotas têm prazo longo; o resto da plataforma não muda. A cadeia, do menor para o maior prazo:

| Elo | Prazo | Onde está |
|---|---|---|
| Cliente HTTP do Gemini / do CRM | 15 s por chamada (configurável) | `internal/ai/adapters/gemini.go`, `internal/tool/connectors/k3gcrm.go` |
| Ferramenta do Copiloto | 25 s por chamada, no máximo 4 por rodada e 8 por resposta | `internal/copilot/application/tools.go` |
| **Teto de UMA resposta** (modelo + ferramentas) | **120 s** → `503 ai_unavailable` (nada gravado, pode repetir) | `askBudget` em `internal/copilot/application/service.go` |
| Confirmação de proposta | 2 min (`context.WithoutCancel`: termina mesmo se o navegador sair) | `ConfirmProposal` |
| Proxy do contêiner `web` | **150 s** só nas duas rotas (as demais, 60 s) | `web/nginx.conf` — provado por `scripts/test-web-nginx-copilot-timeout.sh` |
| Proxy público (NPM) | **150 s** só nas duas rotas | trecho pronto em `deploy/nginx/omnira-copilot-timeouts.conf` — **a aplicar pelo dono; não foi aplicado** |
| `WriteTimeout` do servidor da API | 15 s no geral; **4 min** nessas duas rotas | `extendWriteDeadline` em `internal/copilot/adapters/http.go` |

Sem o ajuste do proxy público, uma resposta entre 60 s e 120 s recebe 504 do proxy embora a API a grave (a repetição devolve a mesma resposta, por idempotência do `client_request_id`).

**Anexo de uma resposta (ADR-0024):** as rotas `.../attachments` aceitam 17 MB (16 MiB do arquivo mais o envelope); as demais ficam no padrão de 1 MB. Vale no contêiner `web` (`web/nginx.conf`, provado por `scripts/test-web-nginx-upload-limit.sh`) e **também** no nginx do host de destino, com o trecho `deploy/nginx/omnira-attachment-limit.conf`: faltando em um deles, arquivo acima de 1 MB recebe 413.

## 2. Ambientes

Um único `docker-compose.yml` serve todos os ambientes. O que muda é o `.env` (e, num host específico, um arquivo pequeno do
host listado em `COMPOSE_FILE`). Não existe mais `docker-compose.override.yml` versionado (era carregado sozinho por qualquer
`docker compose` no repositório, inclusive em desenvolvimento) nem `docker-compose.prod.yml` (era um laboratório com login mock e
chave de criptografia em claro).

| Ambiente | Arquivos | `OMNIRA_ENV` | Login | O que a aplicação recusa |
|---|---|---|---|---|
| Desenvolvimento | `docker-compose.yml` + `.env` copiado de `.env.example` (+ `--profile dev`: seed e Mailpit) | `development` | `mock` + `OMNIRA_DEV_AUTH_ENABLED=true`, escritos no `.env` | mock sem `OMNIRA_ENV` e `OMNIRA_AUTH_MODE` explícitos |
| Teste (scripts, CI, gate) | nenhum compose: os scripts sobem binários/containers descartáveis com o ambiente na linha de comando | `test` | `mock` explícito (ou `oidc` em `e2e-hub-keycloak.sh`) | idem |
| Laboratório | `docker-compose.yml` + `.env` do lab; projeto e portas isolados (`scripts/headless-lab-stack.sh`, `scripts/cleanroom-compose.sh`) | `lab` | `mock` explícito ou `oidc` | idem |
| Homologação | `docker-compose.yml` + `.env` de homologação (+ arquivo do host, se houver) | `staging` | `oidc` (Keycloak) | tudo da produção |
| Produção | `docker-compose.yml` + `deploy/compose/k3g-production.yml` (via `COMPOSE_FILE`) + `.env` | `production` | `oidc` (Keycloak) | ver seção 4 |

`OMNIRA_ENV` e `OMNIRA_AUTH_MODE` não têm padrão no compose: sem eles `docker compose` nem monta a configuração
(`required variable OMNIRA_ENV is missing a value`). Um valor desconhecido (`prod`, `homolog`) é recusado pela aplicação.

## 3. Inventário: o que depende de cada arquivo

| Arquivo | Quem usa | Situação |
|---|---|---|
| `docker-compose.yml` | host de produção (`docker compose` em `/opt/omnira/20-OMNIRA`); `scripts/deploy.sh`; `Makefile` (`docker-up`/`docker-down`); `scripts/cleanroom-compose.sh`; `scripts/cleanroom-production.sh`; `scripts/headless-lab-stack.sh` (lê o YAML e gera o do lab); Update Agent (`OMNIRA_AGENT_COMPOSE_BASE_FILES`, padrão agora `docker-compose.yml`); `release/components.yaml` (nomes de serviço) | mantido; modo obrigatório e login de desenvolvimento desligado por padrão |
| `docker-compose.override.yml` (antigo, versionado) | host de produção (carregado automaticamente: `extra_hosts` do Keycloak via NPM, mídia em `/opt/omnira-media`, `TZ`, porta do WAHA); exceção em `scripts/deploy.sh`; padrão do Update Agent; docs `MEDIA.md`, `TIMEZONE.md`, `HOST-MIGRATION-RUNBOOK.md`, runbooks do agente | movido para `deploy/compose/k3g-production.yml`, carregado só via `COMPOSE_FILE`; `docker-compose.override.yml` agora está no `.gitignore` |
| `docker-compose.prod.yml` (removido) | nenhum script nem pipeline; só docs históricos (`FIX-PRODUCTION-AUTH.md`, `P8-EVIDENCE-REPORT.md`, auditoria de release) e um comentário do `e2e-inbox.sh` | removido; a chave que ele continha segue no histórico (seção 8) |
| `.github/workflows/*` | não usam compose (build/teste de Go e web) | sem mudança |
| `helm/` | caminho Kubernetes separado, não usado em produção | sem mudança |

## 4. O que a produção exige (e recusa) — `internal/platform/config`

Em `OMNIRA_ENV=production` **e** `staging`, api e worker listam **todos** os problemas de uma vez e não iniciam. A mensagem nomeia
a variável e a regra, nunca o valor. Testes: `internal/platform/config/config_production_test.go` (uma recusa por caso, nos dois
ambientes, verificando que nenhum segredo aparece na mensagem; mais o teste de que uma configuração completa passa).

| Regra | Variável |
|---|---|
| login real obrigatório; mock e login de desenvolvimento proibidos | `OMNIRA_AUTH_MODE=oidc`, `OMNIRA_DEV_AUTH_ENABLED` ≠ true |
| obrigatórias, sem valor de exemplo (`CHANGE_ME`, `REPLACE_WITH_...`) e sem o padrão embutido `localhost` | `OMNIRA_DATABASE_URL`, `OMNIRA_NATS_URL`, `OMNIRA_AUTH_ISSUER`, `OMNIRA_AUTH_AUDIENCE`, `OMNIRA_AUTH_CLIENT_ID`, `OMNIRA_AUTH_CLIENT_SECRET`, `OMNIRA_AUTH_REDIRECT_URL`, `OMNIRA_SESSION_CTX_KEY` |
| senha do papel da aplicação não pode ser vazia nem a de desenvolvimento (`omnira_app`, `omnira`, ...) | `OMNIRA_DATABASE_URL` (defina `OMNIRA_APP_DB_PASSWORD`; o `migrate` a aplica) |
| chave AES-256 (ADR-0009): base64 de 32 bytes, não previsível (bytes repetidos, bloco que se repete, < 16 valores distintos), não a chave publicada no histórico do Git | `OMNIRA_CREDENTIALS_KEY` |
| chave do HMAC do contexto de sessão (ADR-0042): hexadecimal, ≥ 64 caracteres, mesma regra de previsibilidade; modo enforce obrigatório | `OMNIRA_SESSION_CTX_KEY`, `OMNIRA_SESSION_CTX_REQUIRE_ENFORCE` ≠ false |
| HTTPS: issuer, redirect e (se definido) frontend | `OMNIRA_AUTH_ISSUER`, `OMNIRA_AUTH_REDIRECT_URL`, `OMNIRA_WEB_BASE_URL` |
| cookie de sessão `Secure` | `OMNIRA_AUTH_COOKIE_SECURE=true` |
| defesa CSRF ligada; origens extras só `https://`, sem curinga (não há CORS aberto no binário) | `OMNIRA_ORIGIN_CHECK` ≠ false, `OMNIRA_ALLOWED_ORIGINS` |
| sem papel privilegiado (ignora RLS) | `OMNIRA_ALLOW_PRIVILEGED_DB` ≠ true |
| sem arquivo sem antivírus | `OMNIRA_GROUP_IMPORT_ALLOW_UNSCANNED` ≠ true |
| SMTP com TLS | `OMNIRA_SMTP_TLS` ≠ none |
| segredos opcionais ligados sem valor de exemplo | `OMNIRA_WAHA_API_KEY`, `OMNIRA_KEYCLOAK_PROVISIONER_SECRET` |

Fora do alcance da aplicação (garantido pela implantação e conferido pelo `scripts/cleanroom-production.sh`): `/internal` não
sai pela borda; seed/Mailpit só existem no perfil `dev`; não existe chave "pular verificação TLS" no código (não há
`InsecureSkipVerify`).

### Preflight: `scripts/production-preflight.sh` (falha fechada, nunca imprime valor)

| Etapa | Quando | O que recusa |
|---|---|---|
| `--static` (só `docker compose config`, lido dentro do processo) | sempre, antes de recriar qualquer coisa | em staging/production: `POSTGRES_PASSWORD`, `OMNIRA_APP_DB_PASSWORD`, `KEYCLOAK_DB_PASSWORD`, `KEYCLOAK_ADMIN_PASSWORD` ausentes, iguais aos padrões de desenvolvimento do compose (`omnira`, `omnira_app`, `keycloak`, `admin`), com valor de exemplo ou com menos de 16 caracteres; `KEYCLOAK_ADMIN` vazio. Também recusa (mensagem aponta o §5.1): arquivo do host fora do `COMPOSE_FILE` (`OMNIRA_HOST_COMPOSE_FILE`, padrão `deploy/compose/k3g-production.yml`); `api`/`worker` sem rota para o host do `OMNIRA_AUTH_ISSUER` (`extra_hosts` ou alias de rede); `api`/`worker` sem a mídia esperada em `/var/lib/omnira/media` (`OMNIRA_MEDIA_SOURCE`, padrão `/opt/omnira-media`); perfil `edge` ativo. Desenvolvimento mantém os padrões `:-`. Teste: `scripts/test-production-preflight.sh` |
| sem flag = `--static` + `-check-config` de api e worker (imagens novas) | depois do `docker load`, antes do `migrate` | a tabela acima |
| `--db` (`omnira-api -check-db`: conecta com `OMNIRA_DATABASE_URL` e usa o `RequireUnprivilegedRole`) | atualização: antes do `migrate`; instalação nova: logo após o primeiro `migrate` (é ele que cria `omnira_app`) | papel superuser ou `BYPASSRLS` (sem exceção, mesmo com `OMNIRA_ALLOW_PRIVILEGED_DB`) |

O `-check-config` é estático: não sabe qual papel o banco dá à URL. Por isso o `--db` existe. Binários anteriores a esta mudança não
conhecem `-check-config`/`-check-db`: o preflight usa as imagens novas.

### Keycloak: senha do admin e console

`KEYCLOAK_ADMIN`/`KEYCLOAK_ADMIN_PASSWORD` só criam o admin na **primeira** subida de um Keycloak sem banco. Num Keycloak já existente
(caso da produção), trocar a variável **não troca** a senha do admin: o preflight passa a exigir um valor forte no `.env`, mas a senha
real só muda pelo caminho nativo, `kcadm.sh set-password -r master --username <admin> --new-password ...` (dentro do container,
senha por stdin/arquivo, nunca em linha de comando registrada) — em produção, só com autorização do dono. O console admin e o realm
`master` ficam restritos na borda (fora do nginx público): procedimento em `docs/ops/KEYCLOAK-2FA.md`, seção "Console e realm
`master` fora do nginx público" (fatia `simp/keycloak-2fa`).

### `.env` de produção (chaves; valores nunca no Git)

```text
COMPOSE_FILE=docker-compose.yml:deploy/compose/k3g-production.yml
OMNIRA_ENV=production
OMNIRA_AUTH_MODE=oidc
OMNIRA_DEV_AUTH_ENABLED=false
OMNIRA_DB_NAME=omnira_dev                 # nome atual do banco de produção; instalação nova pode usar outro
POSTGRES_PASSWORD=...                     # dono do banco (só o migrate usa)
OMNIRA_APP_DB_PASSWORD=...                # papel omnira_app (api/worker)
OMNIRA_CREDENTIALS_KEY=...                # head -c 32 /dev/urandom | base64  (NUNCA trocar numa instalação existente sem o plano da seção 8)
OMNIRA_SESSION_CTX_KEY=...                # scripts/session-ctx.sh gen-key
OMNIRA_SESSION_CTX_REQUIRE_ENFORCE=true
OMNIRA_AUTH_ISSUER=https://auth.omnira.k3gsolutions.com.br/realms/omnira
OMNIRA_AUTH_AUDIENCE=omnira-web
OMNIRA_AUTH_CLIENT_ID=omnira-web
OMNIRA_AUTH_CLIENT_SECRET=...             # Keycloak > Clients > omnira-web > Credentials
OMNIRA_AUTH_REDIRECT_URL=https://omnira.k3gsolutions.com.br/api/v1/auth/oidc/callback
OMNIRA_AUTH_COOKIE_SECURE=true
OMNIRA_WEB_BASE_URL=https://omnira.k3gsolutions.com.br
OMNIRA_PUBLIC_BASE_URL=http://api:8080
KEYCLOAK_ADMIN=...  KEYCLOAK_ADMIN_PASSWORD=...  KEYCLOAK_DB_PASSWORD=...
KEYCLOAK_HOSTNAME=https://auth.omnira.k3gsolutions.com.br
# + chaves das funcionalidades ligadas (WAHA, SMTP, IA, flags) — ver .env.example e docs/ops/*
```

## 5. Atualização em produção (receita usada desde 2026-11-20)

O host destino tem pouca RAM: o build é feito aqui e as imagens vão por `docker save | docker load`. `scripts/deploy.sh` é a
variante de host único das mesmas etapas (build local, preflight, migrate, recriar, smoke) e não é usada no K3G.

1. Testar num worktree limpo de `origin/main` (nunca no checkout compartilhado).
2. Push só por ordem do dono.
3. Build aqui: `docker build -f Dockerfile.api --build-arg COMMIT=<sha> -t 20-omnira-api:sha-<sha> .` (idem `Dockerfile.worker`;
   `docker build -t 20-omnira-web:sha-<sha> ./web`).
4. Backup novo do banco no destino (como o usuário `omnira`, nunca root: `docs/ops` e `scripts/backup-omnira-db.sh`).
5. `docker save ... | gzip -1 | ssh omnira-remoto 'for s in api worker web; do docker tag 20-omnira-$s:latest 20-omnira-$s:rollback-pre-<sha>; done; gunzip | docker load'`.
6. No destino (`cd /opt/omnira/20-OMNIRA`): `git fetch && git merge --ff-only origin/main` (o `migrate` monta `./migrations`).
7. Preflight com a imagem nova já etiquetada (`docker tag 20-omnira-api:sha-<sha> 20-omnira-api:latest`, idem worker):
   `scripts/production-preflight.sh` e `scripts/production-preflight.sh --db`. Falhou: não rodar `migrate` nem recriar nada; corrigir o `.env`.
8. `docker compose up migrate` (forward only), depois `docker compose up -d --no-deps --no-build --force-recreate api worker web`
   e esperar `healthy`.
9. Smoke no host canônico: `/` 200; `POST /webhooks/v1/whatsapp/meta` 401 (nunca 502); login real no navegador.
10. Rollback: `docker tag 20-omnira-<s>:rollback-pre-<sha> 20-omnira-<s>:latest` e recriar; banco só com migration corretiva
    forward (`docs/operations/PILOT-RUNBOOK.md` §5).

### 5.1 Uma única vez, ao trazer esta mudança para produção — PENDENTE (dono)

Hoje a produção roda com `OMNIRA_ENV=development` + `OMNIRA_AUTH_MODE=oidc` (auditoria `docs/release/00-audit.md`) e com o
override carregado sozinho. Sem estes passos o `api` perde a rota do Keycloak via NPM e cai na validação OIDC do boot.

1. Antes do `git merge`: copiar `docker-compose.override.yml` e o `.env` para `/opt/omnira/private/` (backup).
2. `git merge --ff-only origin/main`. Se o git recusar porque o override foi editado localmente, comparar com
   `deploy/compose/k3g-production.yml`, levar as diferenças sem segredo para lá (ou para um arquivo privado listado no `COMPOSE_FILE`).
3. `printf 'COMPOSE_FILE=docker-compose.yml:deploy/compose/k3g-production.yml\n' >> .env` (append preserva inode e ACL).
4. `docker compose config --quiet` (nunca imprimir o `config`: ele mostra segredos).
   O preflight (passo 5) recusa se o arquivo do host não estiver no `COMPOSE_FILE`, se `api`/`worker` não tiverem a rota do
   Keycloak pelo NPM (`extra_hosts`) ou a mídia `/opt/omnira-media`: é este passo que está faltando.
   Perfil `edge`: publica 80/443 em todas as interfaces; em staging/production o preflight o recusa, a menos que `OMNIRA_ALLOW_EDGE_PROFILE=true` esteja explícito no `.env`.
5. Carregar as imagens novas e rodar o preflight **já em modo produção**, sem trocar o `.env` ainda:
   `OMNIRA_ENV=production scripts/production-preflight.sh` (a variável do ambiente vence o `.env`) e `scripts/production-preflight.sh --db`.
   Prováveis pendências que só o preflight responde sem expor valor: senha padrão do `omnira_app`, `OMNIRA_SESSION_CTX_KEY`/enforce,
   `OMNIRA_AUTH_COOKIE_SECURE`, chave de criptografia igual à publicada (seção 8), senhas de infraestrutura no padrão (`--static`;
   para o admin do Keycloak, ver "Keycloak: senha do admin e console" acima).
6. Preflight limpo: `printf 'OMNIRA_ENV=production\n' >> .env` (a última linha vence) e conferir só a linha:
   `docker compose config | grep -c 'OMNIRA_ENV: production'` → 2 (api e worker). Seguir a receita normal (passos 8–9).
7. Rollback desta etapa: remover as duas linhas acrescentadas (voltar o backup do `.env`) e recriar.

## 6. Instalação limpa (host novo) com Keycloak

Provado ponta a ponta pelo `scripts/cleanroom-production.sh` (seção 9), com um proxy TLS no lugar do NPM.

1. Clonar o repositório; escrever o `.env` da seção 4 (modo 600) com `OMNIRA_SESSION_CTX_MODE=enforce` (instalação nova não tem
   sessão antiga: o `migrate` instala a chave e já liga o modo enforce).
2. Borda TLS (NPM ou nginx) para dois nomes: o app → `web` (porta 3000 do host, loopback) e o Keycloak → `keycloak` (8888).
   Os containers `api` e `worker` precisam resolver o nome do Keycloak para essa borda (no K3G: `extra_hosts` em
   `deploy/compose/k3g-production.yml`) e confiar no certificado dela.
3. Imagens: build local ou `docker load`.
4. `docker compose up -d --no-build postgres nats valkey keycloak-postgres keycloak`; no Keycloak (realm importado de
   `deploy/keycloak/omnira-realm.json`): gerar o secret do cliente `omnira-web` e colocá-lo em `OMNIRA_AUTH_CLIENT_SECRET`, conferir
   os redirect URIs e criar as pessoas (ou ligar o provisionamento por convite, `docs/ops/KEYCLOAK.md`).
5. `scripts/production-preflight.sh`; `docker compose up migrate`; `scripts/production-preflight.sh --db`; `docker compose up -d --no-build api worker web` (+ `clamav` e `waha`
   se usados).
6. Primeiro login: a pessoa é criada sem empresa (`/api/v1/auth/session` → 403); dar a empresa e o papel
   (`docs/operations/PILOT-RUNBOOK.md`, "Provisionamento de tenant após o primeiro login", ou o Hub).
7. Backup: cron do `scripts/backup-omnira-db.sh` (como usuário não-root) e o restore da seção 7.

## 7. Backup e restauração

Backup: `scripts/backup-omnira-db.sh` (`PG_CONTAINER`, `DB_NAME`, `BACKUP_DIR`). Restauração de incidente (destrutiva, só com
decisão humana): `docs/operations/PILOT-RUNBOOK.md` §2 — parar api/worker, `pg_restore --clean --if-exists`, `docker compose up
migrate`, subir api/worker. Prova periódica sem risco: `scripts/backup-restore-check.sh`.

## 8. Chave de criptografia publicada no histórico — plano, sem rotação

Fato: o `docker-compose.prod.yml` do laboratório trouxe um `OMNIRA_CREDENTIALS_KEY` em claro de `bcf0d65c` (2026-09-20) até a
remoção nesta branch; continua no histórico do Git. Não se sabe (e não foi verificado: o `.env` de produção não foi lido) se a
produção usa o mesmo valor. A aplicação agora recusa essa chave em `staging/production` comparando só o SHA-256
(`publishedCredentialsKeySHA256`), então o preflight do passo 5.1 responde a pergunta sem expor a chave.

Plano (executar só com ordem do dono):
1. Preflight em modo produção. Se não acusar a chave publicada, a produção não a usa: encerrar a pendência (o laboratório antigo
   que a usava não está mais de pé neste host).
2. Se acusar: a chave protege tudo que passa pelo cifrador (inventário: chamadores de `.Encrypt(`: credenciais de canal
   `channel_credentials.ciphertext`, colunas `*secret_ciphertext` de integrações de IA/CRM e webhooks externos, `raw_enc`/`normalized_enc`
   das importações de grupo). Não há suporte a duas chaves: a rotação é offline.
3. Ferramenta de recriptografia a escrever (fatia própria, com teste em Postgres real): lê `OLD`/`NEW` do ambiente, decifra e
   recifra cada coluna numa transação, conta linhas por tabela e aborta em qualquer falha de decifração.
4. Janela: backup verificado → parar api/worker → recriptografar → trocar `OMNIRA_CREDENTIALS_KEY` no `.env` → subir → testar uma
   credencial de cada tipo (canal, IA, webhook) → guardar o backup anterior cifrado até o fim da retenção.
5. Reescrever o histórico do Git **não** é parte do plano: a chave já foi publicada; a defesa é deixar de usá-la.

## 9. Validação isolada (`scripts/cleanroom-production.sh`)

Projeto compose próprio (`omnira-pv-<pid>`), sem `container_name`, sem porta publicada além do proxy TLS (loopback, porta livre),
volumes próprios removidos com `down -v` ao final, imagens `omnira-pv-*` removidas. Não toca os containers `omnira-*`.
Etapas: recusas (imagem real, `-check-config`), instalação limpa de `main` em modo produção, Keycloak real atrás de TLS, login
real (formulário do Keycloak, código + PKCE, cookie `Secure`/`HttpOnly`), atualização para `HEAD` com as migrations novas,
backup → perda simulada → restauração → login de novo.

Execução de 2026-12-09 (HEAD `f890c820`, imagens v2 de `5c4213b0`): `PV_KEEP_IMAGES=1 scripts/cleanroom-production.sh` → **PASS**
(E2E VERIFIED no ambiente isolado; nada em produção). Recusas OK (mock, `.env.example`, chaves/switches inseguros, mock implícito,
senha padrão do admin do Keycloak, compose sem modo; nenhuma mensagem com segredo); api sobe primeiro em volume de mídia novo (a
imagem de `main` falha com `read-only file system`); instalação limpa de `main` (migrations até 000207, enforce, tudo `healthy`);
login real pelo formulário do Keycloak com cookie `Secure`+`HttpOnly`, 403 antes da empresa e 200 depois; `/api/v1/auth/dev/login`
404; `/internal` respondido pelo nginx do web (404); atualização com preflight (`--static`, `-check-config`, `--db`; URL do dono
recusada) e 17 migrations novas (000207 → 000228), login de novo; backup → perda simulada → restauração em 94 s, dados de volta,
login de novo; `down -v`: 0 containers e 0 volumes restantes. Não provado aqui: DNS/TLS reais, NPM, Keycloak e `.env` de produção.
