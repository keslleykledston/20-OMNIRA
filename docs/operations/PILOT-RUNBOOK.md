# Pilot Runbook — Auth, Backup, TLS, Frontend, Deploy/Rollback

Procedimentos operacionalmente verificados (PILOT.1–PILOT.3, 2026-09-26).
Cada um foi executado de ponta a ponta neste ambiente antes de ser
documentado aqui — isto não é uma spec aspiracional (para isso, ver
`DISASTER-RECOVERY.md`).

## 1. Autenticação (Keycloak / OIDC)

### Health check

```bash
docker inspect -f 'health={{.State.Health.Status}} restarts={{.RestartCount}}' omnira-keycloak
```

Esperado: `health=healthy restarts=0`. Se `restarts` cresce continuamente, o
container está em crash-loop — ver logs (`docker logs omnira-keycloak --tail
50`) antes de qualquer outra ação.

### Smoke test de login (sem navegador)

```bash
curl -s https://auth.devops.k3gsolutions.com.br/realms/omnira/.well-known/openid-configuration \
  | python3 -c "import json,sys; print(json.load(sys.stdin)['issuer'])"
```

Esperado: `https://auth.devops.k3gsolutions.com.br/realms/omnira`, byte-idêntico
ao valor de `OMNIRA_AUTH_ISSUER` no `.env` — se divergir, todo login real
falhará com `iss` mismatch na validação do ID token, mesmo com credenciais
corretas. A API deve alcançar esse MESMO endpoint público (não um hostname
Docker-only) com validação TLS normal:

```bash
docker exec omnira-api sh -c "wget -qO- https://auth.devops.k3gsolutions.com.br/realms/omnira/.well-known/openid-configuration" | head -c 100
```

### O que fazer se o login real falhar

1. Confirmar `docker logs omnira-keycloak` — se aparecer `Unrecognized
   field "X"`, o `deploy/keycloak/omnira-realm.json` tem um campo inválido
   para a versão do Keycloak em uso; a importação falha por inteiro, não
   parcialmente.
2. Confirmar `clientAuthenticatorType` do client `omnira-web` é
   `"client-secret"` — outros valores (`client-secret-post`,
   `client-secret-basic`) não são reconhecidos pelo fluxo de autenticação de
   client desta instalação e todo `client_secret` é rejeitado com
   `invalid_client`/`client_not_found`, mesmo com o secret certo.
3. Confirmar `OMNIRA_AUTH_CLIENT_SECRET` no `.env` bate com o secret ativo
   no Keycloak (Admin Console → Clients → omnira-web → Credentials).
4. Um 401 "invalid identity token" no callback com o token exchange OK é
   esperado apenas se o código de validação (`internal/platform/authn/oidc.go`)
   tentar resolver a identidade antes de provisioná-la — isso já foi
   corrigido; se reaparecer, é uma regressão nesse arquivo.

### Provisionamento de tenant após o primeiro login

Um usuário que loga pela primeira vez é criado automaticamente
(`ProvisionIdentity`), mas sem nenhuma `membership` — `/api/v1/auth/session`
retorna `403 no active tenant membership` até uma membership ser atribuída:

```sql
INSERT INTO memberships (tenant_id, user_id, role_id, status)
SELECT '<tenant_id>', id, '<role_id>', 'active'
FROM users WHERE email = '<email>';
```

## 2. Backup do banco `omnira_dev`

### Comando canônico

```bash
scripts/backup-omnira-db.sh
```

- Formato: `pg_dump -Fc` (mesmo formato provado restaurável por
  `scripts/backup-restore-check.sh`).
- Destino: `backups/omnira_dev/` (git-ignorado).
- Cada dump vem com um `.meta.json` irmão (timestamp, tamanho,
  `schema_version`, operador).
- Falha (exit non-zero) se o dump não rodar ou o artefato for suspeito
  (< 1KB); nunca imprime credenciais.

### Automação

Cron do usuário `suporte` neste host:

```
5 * * * * cd <repo> && ./scripts/backup-omnira-db.sh >> backups/omnira_dev/backup.log 2>&1
```

- **Frequência:** a cada hora.
- **RPO declarado:** ≤ 1 hora (tempo desde o último dump bem-sucedido).
- **Retenção:** 7 dias (poda automática no próprio script).
- **Responsável operacional:** quem administra este host (`suporte`); o
  cron roda como esse usuário via `docker exec`, sem senha de banco exposta.
- Isto é o mecanismo apropriado para escala de LAB/pilot. Não é a estratégia
  de PITR/off-host multi-AZ descrita como alvo em `DISASTER-RECOVERY.md` para
  produção geral — ver aquele documento para o que falta antes de qualquer
  promoção de estado além de `LIMITED_INTERNAL_PRODUCTION`.

**Importante — isto é estado do HOST, não do repositório.** O crontab acima
foi instalado manualmente neste host (`crontab -e` do usuário `suporte`);
clonar este repositório em outra máquina, ou reconstruir este host do zero,
**não recria o agendamento**. `scripts/backup-omnira-db.sh` é versionado;
a entrada de cron que o invoca periodicamente não é.

**Verificar que o cron existe** (rodar após qualquer rebuild/troca de host):

```bash
crontab -l | grep backup-omnira-db.sh
```

Deve retornar a linha `5 * * * * ...` acima. Se retornar vazio, o
agendamento não existe neste host e o RPO de 1h não está sendo cumprido —
reinstalar com:

```bash
( crontab -l 2>/dev/null | grep -v "backup-omnira-db.sh" ; \
  echo "5 * * * * cd $(pwd) && ./scripts/backup-omnira-db.sh >> backups/omnira_dev/backup.log 2>&1" ) | crontab -
```

### Verificar um backup

```bash
ls -la backups/omnira_dev/*.dump | tail -5
cat backups/omnira_dev/<arquivo>.meta.json
```

Um `.dump` com `size_bytes` compatível com o histórico (ver `.meta.json`
anteriores) e um `schema_version` igual à última migration em
`migrations/*.up.sql` é um backup válido. O próprio script já recusa
(exit 1) qualquer artefato menor que 1KB.

### Cópia secundária em disco externo (OPS.DISK.1 follow-up)

Além da cópia local em `backups/omnira_dev/` (fonte primária e obrigatória),
o script tenta copiar cada dump+meta para um HD externo USB já existente
neste host (Seagate 3.6TB, montado em `/mnt/omnira-backup-external`,
subpasta `Backup/omnira_dev/`, `nofail` em `/etc/fstab` — **entrada de
fstab também é estado do HOST, não do repositório**, mesmo padrão desta
seção; ver `/etc/fstab` diretamente para reinstalar após rebuild).

**Esta cópia é estritamente best-effort e nunca pode quebrar o backup
principal:**

- Se o disco estiver desconectado/desmontado, o script detecta via
  `mountpoint -q` (não apenas "a pasta existe") e **pula silenciosamente**
  a cópia externa, terminando com exit 0 normalmente — o backup local já
  aconteceu e é o que importa.
- O NTFS do disco não é (e não deve ser) usado para dado "vivo" (data
  directory do Postgres, volume do NATS) — só para guardar os arquivos de
  dump já prontos.
- Testado nos dois cenários: disco montado (cópia confirmada) e disco
  ausente (skip confirmado, exit 0 em ambos).

Verificar manualmente:

```bash
mountpoint /mnt/omnira-backup-external      # confirma se está montado agora
ls -la /mnt/omnira-backup-external/Backup/omnira_dev/*.dump | tail -5
```

Variáveis de ambiente para customizar (raramente necessário):
`EXTERNAL_MOUNT` (default `/mnt/omnira-backup-external`),
`EXTERNAL_BACKUP_DIR` (default `$EXTERNAL_MOUNT/Backup/omnira_dev`).

### Restore — mecanismo já provado (não destrutivo)

```bash
scripts/backup-restore-check.sh
```

Roda dump/restore contra bancos **descartáveis** (`omnira_bkp_src`,
`omnira_bkp_restored`) e um container Postgres **descartável**
(`omnira-bkp-fresh`) — nunca toca `omnira_dev`. Usar isto para validar
periodicamente que o mecanismo de restore continua funcionando, e para
medir RTO, sem qualquer risco ao banco vivo.

### Restore de incidente real (destrutivo — só sob decisão humana)

Nenhum restore contra o `omnira_dev` vivo foi executado nesta sessão — o
procedimento abaixo é o que `backup-restore-check.sh` já prova funcionar,
adaptado para o banco real, e exige aprovação explícita antes de rodar:

```bash
# 1. Parar API/worker (evita escritas durante o restore)
docker compose stop api worker

# 2. Restaurar o dump escolhido para o omnira_dev real
#    (pg_restore --clean recria objetos; --if-exists evita erro em objetos ausentes)
docker exec -i omnira-postgres pg_restore -U omnira -d omnira_dev --clean --if-exists \
  < backups/omnira_dev/<arquivo>.dump

# 3. Confirmar schema_version pós-restore bate com o .meta.json do dump usado
docker exec omnira-postgres psql -U omnira -d omnira_dev -tA -c \
  "SELECT MAX(version) FROM schema_migrations"

# 4. Rodar migrations pendentes se o restore for de um dump mais antigo que o código atual
docker compose up migrate

# 5. Subir API/worker de novo e confirmar health
docker compose up -d api worker
```

Distinção importante: isto é uma restauração de **dados** a partir de um
dump — não confundir com `migrate down` (rollback de schema), que é uma
operação diferente e não substitui um restore de desastre.

## 3. TLS / borda pública

Dois hostnames públicos, dois vhosts, dois certificados Let's Encrypt
separados (não wildcard) — ambos emitidos e geridos pelo `certbot.timer`
(systemd) já ativo neste host, sem cron adicional:

| Hostname | vhost | Upstream | Propósito |
|---|---|---|---|
| `omnira.devops.k3gsolutions.com.br` | `/etc/nginx/conf.d/00-omnira.conf` | `127.0.0.1:28080` (`/api/`), `127.0.0.1:3000` (`/`) | app + API |
| `auth.devops.k3gsolutions.com.br` | `/etc/nginx/conf.d/01-omnira-auth.conf` | `127.0.0.1:8888` | Keycloak (browser + API, issuer canônico) |

- Terminação TLS real acontece no Nginx do **host**, não no Nginx interno do
  container (`web/nginx.conf`, HTTP puro, uso exclusivo da rede Docker).
- Redirect HTTP→HTTPS confirmado nos dois vhosts; proxy headers e cabeçalhos
  de segurança presentes; timeout longo (3600s) para SSE no vhost do app.
- A porta de management do Keycloak (9000) nunca é exposta publicamente — o
  vhost `auth.*` só faz proxy para a porta browser-facing (8888).
- `OMNIRA_AUTH_COOKIE_SECURE=true` é obrigatório com esses hostnames
  públicos (HTTPS real) — nunca volte para `false` fora de teste local puro.

### Verificação rápida

```bash
curl -Ik https://omnira.devops.k3gsolutions.com.br/ | head -3   # espera 200, sem aviso de certificado
curl -Ik https://auth.devops.k3gsolutions.com.br/realms/omnira/.well-known/openid-configuration | head -3
```

Nunca aceitar `-k`/`--insecure` como prova válida de TLS — se a validação
normal falhar, o certificado está com problema, não o comando.

### Renovação

```bash
systemctl is-active certbot.timer   # espera "active"
sudo certbot certificates           # confirma os dois hostnames, dias até expirar
```

## 4. Frontend — topologia de produção

**Antiga:** processo `vite` rodando diretamente no host (`web/node_modules/.bin/vite`),
na porta 3000, fora do Docker Compose. Nunca mais usar isso para o pilot.

**Atual (PILOT.3):** o serviço `web` do `docker-compose.yml` já implementava a
topologia correta — só nunca tinha sido ativado (a porta 3000 estava ocupada
pelo Vite). Build multi-stage (`web/Dockerfile`): `npm run build` (que já
roda `tsc` — typecheck incluso) gera `web/dist/`, servido por
`nginx:alpine` (`web/nginx.conf`) com:

- SPA fallback (`try_files $uri $uri/ /index.html`) — rotas diretas
  (`/inbox`, `/contacts`, `/tickets`, `/ticket-reconciliation`,
  `/supervisor`, `/channels`, etc.) funcionam em reload direto do navegador.
- Assets com hash (`index-<hash>.js/css`) servidos com
  `Cache-Control: public, immutable, max-age=31536000`; `index.html` nunca
  cacheado indefinidamente (`expires -1`).
- Source maps: **desabilitados** em produção (não gerados pelo `vite build`
  por padrão neste projeto) — aceitável para o estágio atual do pilot.
- `/api/` proxied internamente para `api:8080` (redundante com o host Nginx,
  que já roteia `/api/` diretamente para `127.0.0.1:28080` — mantido por se
  alguém acessar o container `web` sem passar pelo host Nginx).

O host Nginx (`00-omnira.conf`) **não precisou de nenhuma mudança**: já
apontava `/` para `localhost:3000`; a troca foi só o que ocupa essa porta
(Vite → container `omnira-web` de produção).

### Ativar (se `omnira-web` estiver `Created`/parado)

```bash
# a porta 3000 do host precisa estar livre — se o Vite manual ainda estiver
# rodando, encerre-o primeiro (não mate a esmo: confirme o PID antes)
docker compose up -d web
docker inspect -f 'health={{.State.Health.Status}}' omnira-web   # espera "healthy"
```

## 5. Deploy e rollback

### Comando canônico

> 2026-12-08: o procedimento de produção (K3G: build aqui + `docker save/load`, preflight `-check-config`, `COMPOSE_FILE`) está em
> `docs/architecture/DEPLOYMENT-NGINX.md` §5. `scripts/deploy.sh` é a variante de host único e o texto abaixo descreve só ele.

```bash
scripts/deploy.sh
```

Builda e recria **somente** frontend, API, worker e migrations forward —
**nunca** reinicia infraestrutura compartilhada (Postgres, NATS, Valkey,
Keycloak, e especialmente **WAHA**, cujo restart arrisca a sessão real do
WhatsApp). O script:

1. valida pré-requisitos (docker, compose v2, `.env`);
2. roda testes + typecheck + build de produção do frontend;
3. builda as imagens `api`, `worker`, `web`;
4. etiqueta cada imagem com o SHA curto do commit atual (`docker tag
   20-omnira-<svc>:latest 20-omnira-<svc>:<sha>`) — a imagem anterior
   permanece no image store local até ser explicitamente removida, servindo
   de alvo de rollback;
5. valida `docker compose config`;
6. aplica migrations **forward only** (`docker compose up migrate`);
7. recria `api`, `worker`, `web` (nesta ordem), aguardando cada um ficar
   `healthy` antes de seguir;
8. roda um smoke público (app + issuer OIDC) com validação TLS normal.

Falha em qualquer etapa aborta com exit não-zero antes de seguir adiante.

### Identificação de versão

```bash
docker images | grep -E "20-omnira-(api|worker|web)"
```

Cada imagem relevante fica etiquetada com o SHA curto do commit que a gerou
(além de `:latest`). Nenhum registry externo é necessário para o pilot — as
tags vivem no image store local do Docker deste host.

### Rollback de aplicação — nunca `migrate down` como estratégia

**Sempre confirme que a imagem-alvo do rollback existe antes de qualquer
retag.** Se não existir, o artefato "bom anterior" não está disponível
localmente — pare e não tente reconstruir aquele SHA a partir da working
tree atual (que pode já ter mudado): isso geraria uma imagem diferente sob
o mesmo rótulo, exatamente o problema que a etiquetagem por SHA existe para
evitar.

```bash
docker image inspect 20-omnira-web:<sha-anterior-bom> >/dev/null \
  || { echo "rollback target image not found locally — aborting"; exit 1; }
docker tag 20-omnira-web:<sha-anterior-bom> 20-omnira-web:latest
docker compose up -d --force-recreate web
```

**API:** mesmo padrão (checar `docker image inspect` antes) com
`20-omnira-api`.

**Worker:** mesmo padrão, com `20-omnira-worker`.

**Banco de dados:** a política é **forward corrective migration**, nunca
`migrate down` como mecanismo geral de rollback (PILOT.2 provou que 16 das
52 migrations down fazem `DROP TABLE` e 16 fazem `DROP COLUMN` — destrutivas
de dados reais). Se uma release exigir mudança de schema incompatível com o
build anterior, o rollback de aplicação por si só não é suficiente — pare e
trate como incidente: escreva uma migration corretiva forward, não reverta
a anterior.

### Prova de rollback (PILOT.3, executada neste ambiente)

Falha simulada: container `web` parado deliberadamente → app público
retornou `502` → container reiniciado → app público voltou a `200` em ~5s.
Confirma o mecanismo (detectar → restaurar → recuperar); não substitui um
teste de uma imagem `N` realmente quebrada quando uma existir.

### Health gate de um deploy

Um deploy só é considerado bem-sucedido quando:
- `omnira-api`, `omnira-worker`, `omnira-web` todos `healthy`;
- app público (`https://omnira.devops.k3gsolutions.com.br/`) responde 200
  com TLS válido;
- issuer OIDC público responde 200 com TLS válido;
- banco permanece saudável (nenhuma migration falhou);
- **WAHA continua `WORKING`** se não fizer parte da release — nunca é
  reiniciado como parte de um deploy de aplicação.

## 6. Drift de rede Docker (WAHA)

Achado do PILOT.2B/PILOT.3: o `docker-compose.yml` já declara
`waha: networks: [omnira-network]` corretamente, mas o container real
(criado antes desta sessão, rodando há vários dias) estava preso apenas na
rede `default` — drift de execução, não defeito do compose. Um
`docker compose up -d --force-recreate waha` normal restauraria
automaticamente a topologia declarada (**não fazer isso na sessão real
"WORKING" sem necessidade** — reiniciar o container WAHA arrisca exigir
reautenticação/QR da conta WhatsApp conectada). Se precisar reaplicar sem
recriar o container:

```bash
docker network connect --alias waha 20-omnira_omnira-network 20-omnira-waha-1
```

## 7. Verificar WAHA após qualquer deploy

```bash
# nunca reiniciar o container só para checar — apenas consultar o estado
python3 -c "
import subprocess, requests
key = subprocess.run(['docker','exec','20-omnira-waha-1','printenv','WAHA_API_KEY'], capture_output=True, text=True).stdout.strip()
r = requests.get('http://192.168.112.3:3000/api/sessions/omnira_85af82d7-6f01-40cf-8d15-0e04df66736a', headers={'X-Api-Key': key})
print(r.json().get('status'))
"
```

Esperado: `WORKING`, inalterado por qualquer deploy de frontend/API/worker.

## 8. Visibilidade operacional da sessão WAHA (PILOT.4C)

Três conceitos permanecem **separados** — nunca junte WAHA ao liveness do
Docker: um WAHA fora do ar nunca deve tornar a API "unhealthy" nem disparar
restart loop. Degradação do provedor é visível ao operador, não acoplada a
restart.

- **Process liveness** — o processo OMNIRA está vivo? (`vibe health`,
  healthcheck do Docker de `omnira-api`/`omnira-worker`.)
- **Application readiness** — a API consegue servir suas dependências
  internas (Postgres, NATS)?
- **External provider status** — o WAHA/sessão está utilizável? É isto que
  esta seção cobre.

### Endpoint operador (já existente, reaproveitado)

`GET /api/v1/tenants/{tenant_id}/channels/waha/connections/{connection_id}`
(mesma rota do painel de conexões — `channel.manage`, hoje só `tenant_admin`;
nenhuma permissão nova foi criada nesta fase). Resposta relevante:

```json
{
  "status": "active",
  "session_status": "working",
  "checked_at": "2026-09-26T20:00:00Z"
}
```

- `session_status` vem de uma leitura **read-only** ao WAHA (`GET
  /api/sessions/{name}` — nunca reinicia, nunca gera QR).
- `checked_at` (PILOT.4C) marca quando essa leitura realmente aconteceu —
  ausente em respostas que não chamaram o provedor (list/create).
- Nunca retorna API key, credencial, QR ou payload bruto do provedor.
- **Modelo de resposta**: quando o provedor está inacessível (timeout,
  connection reset, 5xx) ou rejeita a chamada (auth), a requisição retorna um
  **erro HTTP real** (502/503) — nunca um 200 disfarçado. Quando o provedor
  responde mas a sessão não está `WORKING` (ex.: `stopped`, `failed`), a
  resposta é **HTTP 200** com `session_status` refletindo o valor real — a
  degradação faz parte do estado, não é uma falha de requisição.

### Checagem periódica (somente leitura)

`scripts/waha-session-check.sh` — chama o mesmo endpoint read-only do WAHA
(`GET /api/sessions/{name}`) diretamente, sem depender da API OMNIRA. Nunca
reinicia, reconecta ou gera QR; sai com código 0 apenas quando a sessão
esperada está `WORKING`.

```bash
WAHA_SESSION=omnira_<connection-id> \
  STATE_FILE=/var/log/omnira/waha-session-check.log \
  scripts/waha-session-check.sh
```

Cron ativo neste host (`crontab -l` do usuário `suporte`), a cada 5 min:

```
*/5 * * * * WAHA_URL=http://192.168.112.3:3000 WAHA_SESSION=omnira_85af82d7-6f01-40cf-8d15-0e04df66736a STATE_FILE=/var/log/omnira/waha-session-check.log /data/home-moved/Projects/_legacy_lowercase_projects/20-OMNIRA/scripts/waha-session-check.sh >/dev/null 2>&1
```

**Importante — isto é estado do HOST, não do repositório** (mesmo padrão da
seção 2): clonar este repositório ou reconstruir o host do zero **não
recria o agendamento**. `scripts/waha-session-check.sh` é versionado; a
entrada de cron que o invoca não é.

**Verificar que o cron existe** (rodar após qualquer rebuild/troca de host):

```bash
crontab -l | grep waha-session-check.sh
```

Se vazio, reinstalar (ajustando `WAHA_URL`/`WAHA_SESSION` para a conexão
real do piloto — `WAHA_URL` é o IP de bridge do container WAHA, obtido via
`docker inspect 20-omnira-waha-1 --format '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}'`,
já que essa porta não é publicada no host):

```bash
( crontab -l 2>/dev/null | grep -v "waha-session-check.sh" ; \
  echo "*/5 * * * * WAHA_URL=http://<ip-do-container-waha>:3000 WAHA_SESSION=omnira_<connection-id> STATE_FILE=/var/log/omnira/waha-session-check.log $(pwd)/scripts/waha-session-check.sh >/dev/null 2>&1" ) | crontab -
```

**ACTIVE NOTIFICATION (PILOT.4E1): implementado, ainda NÃO ativado neste
host.** Não afirme `ACTIVE NOTIFICATION: SIM` até a ativação real
(PILOT.4E2) ocorrer.

`scripts/run-check-with-alert.sh` (junto com `scripts/lib/notify.sh`) envolve
qualquer check existente sem reimplementar sua semântica de saúde: roda o
check **uma vez**, classifica a severidade a partir do exit code desta
própria execução (`3`→`CRITICAL`, `1`→`FAIL`, `0`+2º campo da última linha
`WARN`→`WARN`, `0` caso contrário→`OK` — nunca lendo um log compartilhado
que uma execução concorrente/antiga possa ter escrito) e decide, via um
pequeno estado local por check em `/var/lib/omnira/notify-state/<check>.state`
(escrita atômica: arquivo temporário + `sync -f` best-effort + `mv`,
protegida por `flock` por check — duas execuções de cron sobrepostas do
mesmo check nunca disparam dois alertas), se um `ALERT`/`REMINDER`/
`RECOVERY` externo é devido agora:

- saudável/degradado (`OK`/`WARN`) → falhando (`FAIL`/`CRITICAL`): `ALERT`
- falhando → mesma severidade: suprimido até passar `NOTIFY_REMINDER_SECONDS`
  (padrão 3600s/1h) desde o **último envio bem-sucedido**; então `REMINDER`
- falhando → severidade diferente (ex.: `FAIL`↔`CRITICAL`): `ALERT`
  imediato (mudança material), reinicia o relógio do lembrete
- falhando → `OK` **ou** falhando → `WARN`: `RECOVERY` único (no segundo
  caso, a mensagem indica que a condição de alerta foi resolvida mas o check
  permanece `WARN` localmente)
- `OK`↔`WARN` em qualquer direção: silêncio — é isto que impede o `WARN` de
  70% de virar tempestade de notificação externa

O exit code do wrapper **sempre** reflete o check real: se o check falhou,
o wrapper sai com o código do check, não importa o resultado do envio. Se o
check está saudável mas um `ALERT`/`RECOVERY` devido não pôde ser enviado, o
wrapper sai `10` (código distinto de camada de notificação) em vez de `0`
silenciosamente. Um envio que falha nunca avança `LAST_NOTIFIED_AT`, então a
**próxima** execução tenta reenviar imediatamente, mesmo dentro da janela do
lembrete — nunca fica presa esperando 1h por causa de uma falha de rede.

**Canal**: `ntfy`-compatible (`NTFY_BASE_URL`, padrão `https://ntfy.sh`;
`NTFY_TOKEN` opcional para instância self-hosted autenticada). O tópico
(`NTFY_TOPIC`) é tratado como segredo: nunca aparece em argv de nenhum
processo (o corpo JSON, que legitimamente contém o tópico, é entregue ao
`curl` inteiramente via heredoc/stdin — nunca como parte da URL nem como
argumento literal), nunca é logado, nunca vai para o Git. Lido de
`/etc/omnira/notify.env` (root:root, `0600`), sourced apenas se o arquivo
existir — sua ausência é um "canal não configurado", nunca um erro.

**Uso do `ntfy.sh` público — aceitável apenas com**: tópico de alta entropia
(≥128 bits, caracteres aceitos pelo ntfy — nunca `omnira`/nome da
empresa/hostname/data por si só, ver geração em PILOT.4E2), e payload
estritamente operacional (ambiente, nome do check, severidade, timestamp,
categoria do motivo, nome do consumer/stream, `utilization_percent`, estado
`WORKING`/não-`WORKING` do WAHA). **Nunca**: telefone, corpo de mensagem,
chat ID, nome de cliente, dado de tenant, chave de provedor, bearer token,
credencial, payload de webhook cru. O serviço público pode reter o payload —
por isso o payload nunca pode conter nada além de metadado operacional.

**Log local de notificação** (distinto do `STATE_FILE` de cada check, que os
crons atuais redirecionam para `/dev/null`): `/var/log/omnira/notification.log`
— uma linha por decisão (`alert_sent`/`reminder_sent`/`recovery_sent`/
`suppressed`/`notification_failed`), com motivo saneado e status HTTP quando
útil. Nunca contém o tópico, o bearer token, a URL completa com segredo, ou
conteúdo de mensagem/cliente.

Prova disposable completa (catcher HTTP local no lugar do `ntfy.sh` real;
nenhum WAHA/NATS/produto real tocado; nenhum segredo real criado):
`scripts/test-notify-wrapper.sh` — cobre entrega sintética, alerta inicial,
deduplicação, lembrete (tempo injetado via `NOTIFY_TEST_NOW_EPOCH`, sem
sleep real), mudança de severidade em falha contínua, recuperação, silêncio
saudável-para-saudável, semântica completa de `WARN` (incluindo
`FAIL`→`WARN`), duas execuções concorrentes do mesmo check (`flock`), e
indisponibilidade do backend de notificação (falha registrada localmente,
exit code do check preservado, reenvio permitido na execução seguinte, sem
vazamento de segredo).

**PILOT.4E2 (ativação real, gate separado, ainda pendente)** precisa:

1. Gerar o tópico (≥128 bits de entropia criptográfica, apenas caracteres
   aceitos pelo `ntfy`) e gravar em `/etc/omnira/notify.env` (root:root,
   `0600`, nunca no Git, nunca impresso no Human Gate final).
2. Numa **única** edição de crontab, para o check do NATS: remover o
   `CONSUMER=worker-channel-send` legado (deixando o padrão canônico do
   script cobrir `worker-channel-send` **e** `worker-routing`) **e** trocar
   a invocação direta pelo wrapper. Linha-alvo documentada (o teste
   `scripts/test-notify-wrapper.sh` valida que esta linha nunca reintroduz
   um `CONSUMER=` singular):

   <!-- PILOT.4E2-FUTURE-CRON-NATS -->
   ```
   */5 * * * * NATS_MONITOR_URL=http://127.0.0.1:8222 STREAM=OMNIRA_JOBS STATE_FILE=/var/log/omnira/nats-jetstream-check.log /data/home-moved/Projects/_legacy_lowercase_projects/20-OMNIRA/scripts/run-check-with-alert.sh nats-jetstream /data/home-moved/Projects/_legacy_lowercase_projects/20-OMNIRA/scripts/nats-jetstream-check.sh >/dev/null 2>&1
   ```

3. Mesma troca para o check do WAHA (variáveis `WAHA_URL`/`WAHA_SESSION`/
   `STATE_FILE` inalteradas, semântica de saúde do WAHA inalterada):

   <!-- PILOT.4E2-FUTURE-CRON-WAHA -->
   ```
   */5 * * * * WAHA_URL=http://<ip-do-container-waha>:3000 WAHA_SESSION=omnira_<connection-id> STATE_FILE=/var/log/omnira/waha-session-check.log /data/home-moved/Projects/_legacy_lowercase_projects/20-OMNIRA/scripts/run-check-with-alert.sh waha-session /data/home-moved/Projects/_legacy_lowercase_projects/20-OMNIRA/scripts/waha-session-check.sh >/dev/null 2>&1
   ```

4. Provar, contra o `ntfy.sh` real (nunca contra WAHA/NATS reais para
   *gerar* a falha — usar os mesmos endpoints inválidos/disposable já
   provados neste gate), que um `ALERT` real chega ao destinatário
   configurado, seguido de um `RECOVERY` real.
5. Observar pelo menos um ciclo automático real do cron pós-ativação.

Enquanto PILOT.4E2 não ocorrer, o comportamento observável permanece
idêntico ao anterior (log local apenas via `STATE_FILE`) — o operador do
piloto supervisionado ainda precisa checar por conta própria.

### O que fazer quando a sessão não está `WORKING`

**Nunca comece por "reiniciar o WAHA".** Ordem correta:

1. Consultar o status (endpoint acima ou o script) — confirmar se é
   `session_status` degradado (provedor respondeu) ou erro de requisição
   (provedor inacessível) — são causas diferentes.
2. Inspecionar os logs de entrega recentes por `message_id` (PILOT.4B —
   `channel delivery: ...`) para entender se mensagens já estavam falhando
   antes da degradação aparecer.
3. Verificar alcançabilidade do provedor (o container está rodando? a rede
   Docker está correta — ver seção 6?).
4. Só então avaliar se uma reautenticação/QR é **realmente** necessária.
5. Qualquer remediação do provedor/sessão (restart, novo QR) exige aprovação
   humana explícita — nunca automática.

## 9. Monitoramento NATS JetStream (PILOT.4D)

**Somente localhost.** `8222` está publicado como `127.0.0.1:8222:8222` —
nunca `0.0.0.0`, nunca exposto pelo Nginx público, nunca com DNS. O modelo de
segurança é host-local only; não confie apenas em firewall.

```bash
curl -s http://127.0.0.1:8222/healthz          # liveness básico do processo NATS
curl -s "http://127.0.0.1:8222/jsz?streams=1&consumers=1"  # detalhe de streams/consumers
```

### Stream e consumer relevantes

- Stream: `OMNIRA_JOBS` (subjects `job.>`, `retention: limits`, sem
  `max_msgs`/`max_age`/`max_bytes`).
- Consumer do envio de WhatsApp: **`worker-channel-send`** (durable,
  `filter_subject=job.channel.send_text.v1`, `max_deliver=10`,
  `max_ack_pending=8`, `ack_wait=60s`). Saudável no PILOT.4D:
  `pending=0 ack_pending=0 redelivered=0`.

### Achados do PILOT.4D — apenas registrados, NÃO investigados/corrigidos

Ambos classificados **P1 antes de operação não supervisionada**; a causa não
foi inferida nesta fase — só o fato observado:

1. **`OMNIRA_JOBS` sem limite de retenção**: `max_msgs=-1`, `max_age`
   ilimitado, `max_bytes=-1` — a stream cresce indefinidamente. Observado
   com ~261 mil mensagens armazenadas desde 2026-09-20 (2026-09-26). Não é
   um P0 deste piloto.
2. **Consumer `worker-routing`** (mesma stream, não relacionado ao envio de
   WhatsApp): `num_redelivered=14504` observado em 2026-09-26. Pode ser
   comportamento por design (ex.: o "routing liveness sweep" que reprocessa
   conversas não atribuídas periodicamente) ou um problema real — não
   diagnosticado. Ver PILOT.4D1 para a investigação.

### Como interpretar `pending` vs `ack_pending` vs `redelivered`

- `num_pending` — mensagens no stream ainda não entregues a este consumer.
  Backlog puro; não é falha por si só.
- `num_ack_pending` — mensagens já entregues, aguardando ack/nak do worker.
  Alto e crescente sem parar pode indicar worker travado; um valor pequeno e
  estável é normal (deliveries em voo).
- `num_redelivered` — total histórico de redeliveries (timeout de ack,
  crash, nak). Um número absoluto alto por si só **não** prova problema atual
  — pode refletir histórico acumulado ou um padrão de retry por design de
  outro consumer (ex.: `worker-routing`, que reprocessa conversas não
  atribuídas periodicamente — não investigado nesta fase, fora do escopo do
  PILOT.4D).

Nenhum limiar numérico de alerta foi inventado nesta fase — a carga real
ainda não justifica um threshold confiável. `pending`/`ack_pending`/
`redelivered` são informativos; o script/gate abaixo falha apenas por
condições objetivas (endpoint fora do ar, stream ausente, consumer ausente).

### Checagem periódica (somente leitura)

```bash
NATS_MONITOR_URL=http://127.0.0.1:8222 STREAM=OMNIRA_JOBS \
  CONSUMER=worker-channel-send STATE_FILE=/var/log/omnira/nats-jetstream-check.log \
  scripts/nats-jetstream-check.sh
```

Sai `0` quando o endpoint de monitoramento responde, JetStream está
habilitado, a stream e o consumer existem — nunca reinicia, nunca purga
consumer, nunca recria stream, nunca dá ack/nak em mensagens.

Cron ativo neste host, a cada 5 min:

```
*/5 * * * * NATS_MONITOR_URL=http://127.0.0.1:8222 STREAM=OMNIRA_JOBS CONSUMER=worker-channel-send STATE_FILE=/var/log/omnira/nats-jetstream-check.log /data/home-moved/Projects/_legacy_lowercase_projects/20-OMNIRA/scripts/nats-jetstream-check.sh >/dev/null 2>&1
```

**Importante — isto é estado do HOST, não do repositório** (mesmo padrão das
seções 2 e 8): um clone novo do repositório, ou um host reconstruído do
zero, **não recria o agendamento**. `scripts/nats-jetstream-check.sh` é
versionado; a entrada de cron não é.

**Verificar que o cron existe** (rodar após qualquer rebuild/troca de host):

```bash
crontab -l | grep nats-jetstream-check.sh
```

Se vazio, reinstalar:

```bash
( crontab -l 2>/dev/null | grep -v "nats-jetstream-check.sh" ; \
  echo "*/5 * * * * NATS_MONITOR_URL=http://127.0.0.1:8222 STREAM=OMNIRA_JOBS CONSUMER=worker-channel-send STATE_FILE=/var/log/omnira/nats-jetstream-check.log $(pwd)/scripts/nats-jetstream-check.sh >/dev/null 2>&1" ) | crontab -
```

**ACTIVE NOTIFICATION (PILOT.4E1): implementado, ainda NÃO ativado neste
host.** Ver a seção 8 (WAHA) acima para a descrição completa do canal, do
modelo de estado/dedup/lembrete, das regras de payload e do procedimento de
ativação PILOT.4E2 — o mesmo `scripts/run-check-with-alert.sh` +
`scripts/lib/notify.sh` envolve este check sem alterar sua semântica; este
script já expõe `CRITICAL`/`FAIL`/`WARN`/`OK` como o 2º campo da última
linha (ou via exit code `3`/`1`/`0`), exatamente o contrato que o wrapper
espera. **Não afirme `ACTIVE NOTIFICATION: SIM`** até PILOT.4E2.

Nota correlata (PILOT.4D3-C2): a linha de cron atual usa
`CONSUMER=worker-channel-send`, que ativa o modo legado de consumer único do
script e faz a checagem **não supervisionada** ignorar `worker-routing`; a
linha-alvo documentada na seção 8 (marcador `PILOT.4E2-FUTURE-CRON-NATS`)
já remove esse override — a correção e a troca para o wrapper acontecem
juntas, numa única edição de cron, nunca duas.

### Se o monitoramento estiver indisponível ou o consumer sumir

**Nunca reinicie o NATS automaticamente.** Ordem correta:

1. Confirmar que é o monitoramento (porta 8222) que caiu, não o NATS em si —
   checar `docker ps`/healthcheck do container `omnira-nats` (porta 4222).
2. Se o NATS real estiver saudável mas `worker-channel-send` sumiu, verificar
   se o `omnira-worker` está rodando e reconectando (ele recria o consumer
   automaticamente ao subir — ver `internal/worker/delivery/consumer.go`).
3. Inspecionar logs de entrega recentes por `message_id` (PILOT.4B) para
   saber se mensagens já estavam presas antes do consumer sumir.
4. Qualquer restart/recreate de NATS ou purge de consumer exige aprovação
   humana explícita — nunca automático.

## 10. Estabilidade do ID de mensagem WAHA (PILOT.4A0/4A1)

O worker reserva um id de mensagem estável (`reserved_provider_message_id`)
ANTES de qualquer chamada `sendText`, e reusa esse mesmo id em toda
redelivery/retry — isso fecha a janela de envio duplicado numa
crash/timeout entre o `sendText` bem-sucedido e o commit de `MarkSent`. A
garantia depende de uma propriedade RUNTIME-PROVADA (não documentada pelo
vendor) da versão exata do WAHA/GOWS hoje pinada em produção:
**gows-2026.8.2** — enviar duas vezes o mesmo id de mensagem resulta em
exatamente UMA entrega visível no WhatsApp (PILOT.4A0).

**Isso não é garantido para nenhuma outra versão.** Antes de atualizar a
imagem/engine do WAHA:

1. repetir o smoke test de idempotência do PILOT.4A0 (dois `POST
   /api/sendText` com o mesmo `id`, contato de teste dedicado, confirmar
   exatamente uma entrega visível — dois HTTP 200 sozinhos NÃO bastam como
   evidência);
2. só depois atualizar a imagem, sob pena de reabrir a janela de envio
   duplicado sem aviso.

Não é uma garantia de exactly-once global — apenas fecha a janela
específica de crash entre `sendText` e `MarkSent`, e a de timeout com
retry, para esta combinação de provedor/versão.

## 11. Se qualquer P0 falhar

Não declare o pilot pronto. Volte para a seção correspondente acima,
reproduza o smoke test e corrija a causa raiz antes de tentar novamente —
não há atalho de mock/dev auth, restore destrutivo não testado, TLS
degradado, `migrate down` como rollback, ou restart de WAHA que seja
aceitável para um piloto com tenant real e sessão WhatsApp real.
