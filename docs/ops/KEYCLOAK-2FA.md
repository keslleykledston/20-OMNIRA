# Verificação em duas etapas (2FA) e console do Keycloak fora da internet

Estado (2026-12-08): **IMPLEMENTED; verificado em Keycloak 25 descartável e no OMNIRA real apontado para ele (ver "Evidência"). NÃO
aplicado em produção.** Nada aqui muda o login de ninguém até os passos de implantação serem executados, na ordem abaixo.

## O que muda para cada pessoa

| Quem | Login |
|---|---|
| Operador da plataforma, administrador de empresa (`tenant_admin` ativo), administrador de Hub (`hub_admin`), quem tem convite `tenant_admin` pendente | senha **e** código de 6 dígitos (TOTP). Sem autenticador ainda: no próximo login, logo depois da senha, o Keycloak mostra o QR code e só deixa seguir depois de registrar (ação `CONFIGURE_TOTP`). Ninguém fica trancado: a senha abre o caminho até o cadastro. |
| Supervisor, agente | só senha. Pode ligar o código por conta própria: **Alterar senha > Configurar verificação em duas etapas** (`/api/v1/auth/oidc/start?action=totp`). A partir daí o código é pedido sempre. |
| Qualquer pessoa, obrigatório por decisão do administrador | um administrador do Keycloak põe a pessoa no grupo `omnira-mfa-required` (console > Users > a pessoa > Groups > Join). |

Aplicativos: Google Authenticator, Microsoft Authenticator, FreeOTP, 1Password etc. (TOTP, SHA1, 6 dígitos, 30 s). WebAuthn (chave de
segurança/biometria) não foi ligado nesta fatia: o fluxo aceita uma etapa com referência AMR `hwk` se for acrescentada depois.

## Como funciona (e por quê)

- **Só o Keycloak tem segundo fator.** Nenhum código, segredo TOTP ou tela de 2FA no OMNIRA. Recursos nativos do Keycloak 25:
  required action `CONFIGURE_TOTP`, fluxo de navegador `omnira-browser-mfa` com subfluxos condicionais (`Condition - user role`,
  `Condition - user configured`, `OTP Form`), grupo `omnira-mfa-required` que carrega o papel de realm `omnira-mfa-required`, e o mapeador
  AMR nos clientes `omnira-web` e `omnira-mobile` (quando existe) (`amr: ["pwd","otp"]`).
- **Fluxo `omnira-browser-mfa`** (criado por `deploy/keycloak/configure-2fa.sh`):
  cookie (SSO) | redirecionador de IdP | formulários: usuário+senha, depois
  (a) quem tem o papel `omnira-mfa-required`: código sempre (registra na hora se não tiver);
  (b) os demais: código só se registraram um autenticador.
- **Papel do OMNIRA → grupo do Keycloak.** O OMNIRA decide quem administra algo (consulta única,
  `PostgresIdentityResolver.RequiresAdminMFA`: operador ativo, `tenant_admin` ativo em qualquer empresa, `hub_admin`, convite
  `tenant_admin` pendente e não vencido para o e-mail da pessoa). No **callback do login** (o único ponto por onde toda sessão passa) ele
  põe a conta do Keycloak (`sub` do token = id do usuário no Keycloak) no grupo, com o cliente `omnira-provisioner` que já existe
  (`manage-users` basta; nenhum privilégio novo). Não há gancho em cada tela que muda papel: a próxima entrada sincroniza.
- **Ninguém sai do grupo automaticamente.** Quem deixou de ser administrador continua com o código até um administrador do Keycloak tirá-lo
  do grupo: mais rígido, nunca mais fraco, e sem corrida entre telas.
- **`OMNIRA_AUTH_ADMIN_MFA`** (api): `off` (padrão; nada muda) | `sync` (põe administradores no grupo; nunca bloqueia) | `enforce` (sync e
  confere o token). Exige `OMNIRA_AUTH_MODE=oidc` e o provisionador (`OMNIRA_INVITE_PROVISION_LOGIN=true`); senão a api não sobe.
- **Decisão sobre `amr`/`acr` (rotas administrativas).** No navegador o OMNIRA não lê o token a cada requisição: o token só existe
  no callback, que cria a sessão opaca. Por isso, para o navegador, a conferência é **no callback**, uma vez por login, e não por rota
  (Bearer e app: ver "Uma regra, todas as portas"). Em `enforce`, um administrador cujo token não
  traz `otp` em `amr` não ganha sessão: o navegador é mandado de volta ao Keycloak com `prompt=login` (agora o fluxo pede o código, porque a
  conta acabou de entrar no grupo), **no máximo duas vezes**: cadastrar o autenticador (`CONFIGURE_TOTP`, uma ação obrigatória) não põe
  `otp` no `amr` no Keycloak 25, então quem ainda não tinha autenticador digita o primeiro código na segunda volta. Se ainda vier sem código
  (realm sem o fluxo, por exemplo), volta à tela de login com log `administrator ... signed in without a second factor even after 2 fresh
  sign-ins` — sem laço. Por isso a implantação liga o fluxo no Keycloak (passo 7) **antes** do `enforce` do OMNIRA (passo 8): quem já
  cadastrou não vê volta nenhuma. Se o OMNIRA não conseguir saber se a
  pessoa é administradora (erro de banco), `enforce` recusa login sem código (falha fechada); um token com `otp` passa sempre.
  `acr` não foi usado: o Keycloak devolve `acr=0` em login por cookie SSO, o que forçaria novo login a cada entrada; `amr` (mapeador AMR,
  com as referências `pwd`/`otp` gravadas nas etapas do fluxo) é preservado no SSO (provado). Armadilha achada no teste: sem
  `default.reference.maxAge` nas etapas, o Keycloak 25 só conta a etapa feita no mesmo segundo do token (o `amr` vinha vazio ou só com
  `otp`); o script grava o máximo da sessão SSO do realm (36000 s) e corrige um fluxo antigo ao rodar de novo.
- **Uma regra, todas as portas** (`adminMFAGate`, `oidc_admin_mfa.go`). Além do callback do navegador, a mesma função vale para:
  - **token OIDC como Bearer** (ferramentas, scripts; `Middleware`/`WebMiddleware`): em `enforce`, token de administrador sem `otp` no
    `amr` recebe **403 `admin_mfa_required`** em toda requisição (um token *password grant* do Keycloak não traz `otp`: é exatamente o
    atalho que isso fecha). Agente passa como antes. Um token com `otp` não custa consulta; sem `otp`, uma consulta por requisição.
    Nenhuma chamada ao Keycloak por requisição (a entrada no grupo acontece nos logins).
  - **login do app** (`POST /api/v1/auth/mobile/token`): sincroniza o grupo e, em `enforce`, administrador sem `otp` recebe 403
    `{"error":"admin_mfa_required"}` e nenhuma instalação; o app abre o login de novo (o Keycloak agora pede o código).
  - **uso e renovação da sessão do app**: a instalação guarda se o login provou o segundo fator (`auth_families.second_factor_at`,
    migration 000227). Quem entrou no app como agente e virou administrador recebe 403 `admin_mfa_required` no **próximo uso** do access
    token e no **refresh** (o refresh recusado não gasta o token; se o papel sair, volta a funcionar). Instalações anteriores à migration
    contam como "sem segundo fator": administradores entram de novo no app uma vez.
- **Lacuna conhecida (só navegador).** Quem vira administrador com uma sessão **do navegador** já aberta continua nela até ela acabar (no
  máximo `OMNIRA_SESSION_MAX_LIFETIME`, hoje 10 h) ou ser revogada; o código passa a ser pedido no login seguinte. Para cortar na hora:
  revogar sessões (abaixo). Streams SSE abertos com token Bearer ou do app caem no recheck seguinte à promoção.

## Peças versionadas

| Arquivo | O que é |
|---|---|
| `deploy/keycloak/configure-2fa.sh` | `status` / `prepare` / `enforce` / `rollback`, idempotente, com backup do realm antes de mudar |
| `deploy/nginx/keycloak-public-locations.conf`, `keycloak-proxy-params.conf` | o que o nginx público abre e fecha no host do Keycloak |
| `internal/platform/authn/oidc_admin_mfa.go`, `oidc.go` | modo, a regra única (`adminMFAGate`), callback, Bearer, `action=totp` |
| `internal/platform/authn/mobile.go`, `device_store.go`, `migrations/000227_*` | regra no login, uso e refresh do app |
| `internal/platform/authn/postgres.go` (`RequiresAdminMFA`) | quem é administrador |
| `internal/tenancy/adapters/keycloak_mfa.go` (`RequireMFA`) | entra no grupo |
| `web/src/pages/PasswordChangePage.tsx` | botão "Configurar verificação em duas etapas" |
| `scripts/test-keycloak-2fa.sh` (+ `.py`, `keycloak-2fa-browser.py`) | prova em Keycloak descartável e no OMNIRA real |
| `scripts/test-keycloak-nginx.sh` | prova do snippet nginx com curl e login real através dele |

## Implantação em produção (só com ordem do dono)

Pré-requisitos: Keycloak 25 (o fluxo usa recursos dessa versão); o cliente `omnira-provisioner` já configurado (ADR-0046,
`scripts/keycloak-provisioner-setup.sh`); `OMNIRA_KEYCLOAK_ADMIN_URL` da api apontando para o endereço **interno** do Keycloak
(`http://keycloak:8888`), não para o nome público (senão o bloqueio do `/admin/` no nginx derruba convites e desligamento de pessoas);
SMTP do realm funcionando (recuperação de senha).

Variáveis do `configure-2fa.sh` no destino: `KEYCLOAK_CONTAINER=omnira-keycloak`, `KEYCLOAK_INTERNAL_URL=http://localhost:8888`,
`KEYCLOAK_ADMIN_PW_FILE=<arquivo 0600 com a senha do admin do master>`, `KEYCLOAK_BACKUP_DIR=/opt/omnira/private/keycloak-backups`.

1. **Backup.** Banco do Keycloak (usuários, credenciais, sessões): `docker exec omnira-keycloak-postgres pg_dump -U keycloak -Fc keycloak >
   /opt/omnira/private/keycloak-backups/keycloak-$(date -u +%Y%m%dT%H%M%SZ).dump` (0600). O script grava sozinho o export parcial do
   realm (papéis, grupos, clientes, fluxos; segredos mascarados) antes de cada mudança.
2. **Código.** Implantar a api com `OMNIRA_AUTH_ADMIN_MFA=off` (padrão): nada muda.
3. **`configure-2fa.sh status`, depois `prepare`.** Cria papel, grupo, política TOTP, fluxo (não ligado) e o claim `amr` (`omnira-web` e,
   se existir, `omnira-mobile`; outro nome: `OMNIRA_MOBILE_CLIENT`). Login de todos
   continua igual (o fluxo do realm ainda é `browser`). `status` deve terminar com `flow=ok browserFlow=browser`.
4. **O operador primeiro.** O dono/operador registra o próprio autenticador: OMNIRA > Alterar senha > **Configurar verificação em duas
   etapas** (ou `https://auth.../realms/omnira/account/` > Signing in). Sai e entra de novo: o Keycloak já pede o código (o fluxo padrão
   pede para quem registrou). Só siga com o login com código funcionando.
5. **Admin do Keycloak (realm master) e break-glass** (seção abaixo) antes de fechar o console no nginx.
6. **`OMNIRA_AUTH_ADMIN_MFA=sync`** no `.env` (append com `printf >>`, backup antes) e recriar a api. A cada login de administrador o log diz
   `put in the two-step group`. Conferir quem já entrou: console > Groups > `omnira-mfa-required` > Members (ou `configure-2fa.sh status`,
   campo `members`). Avisar os administradores: "no próximo login o OMNIRA vai pedir para cadastrar um autenticador no celular".
7. **`configure-2fa.sh enforce`.** Grava o fluxo de navegador atual no atributo do realm `omnira2faPreviousBrowserFlow` (e confere
   que gravou) e só então liga o fluxo. A partir daí, membros do grupo: senha + código (cadastram na hora se ainda não têm).
   Testar com uma conta administradora de teste em janela anônima.
8. **Depois de todos os administradores ativos terem entrado ao menos uma vez:** `OMNIRA_AUTH_ADMIN_MFA=enforce` e recriar a api. Agora o
   OMNIRA também recusa sessão de administrador sem código (pega quem tinha sessão SSO antiga ou foi promovido sem estar no grupo).
9. **nginx** (seção abaixo).

**Gate: quando se pode dizer "2FA ativo".** Só com **`OMNIRA_AUTH_ADMIN_MFA=enforce`** na api **e** `configure-2fa.sh status` mostrando
`browserFlow=omnira-browser-mfa flow=ok`. Com `off` ou `sync` o estado é "2FA preparado / em adoção", nunca "ativo": administradores
ainda podem entrar sem código. Produção sem `enforce` é permitida (o dono decide quando ligar, e nada bloqueia quem ainda não cadastrou),
mas nunca silenciosa:
- no boot, em `OMNIRA_ENV=production`, a api loga `WARN: two-step verification for administrators is NOT enforced
  (OMNIRA_AUTH_ADMIN_MFA=...)`;
- `/metrics` expõe `omnira_auth_admin_mfa_enforced` (1 = enforce, 0 = não imposto). Conferir: `curl -s http://127.0.0.1:<porta>/metrics |
  grep omnira_auth_admin_mfa_enforced`. Um relatório ou status que diga "2FA ativo" com esse valor em 0 está errado.

**Rollback** (qualquer passo, em minutos, sem perder dados), nesta ordem: (1) `OMNIRA_AUTH_ADMIN_MFA=off` (ou `sync`) e recriar a api;
(2) `configure-2fa.sh rollback` (volta o fluxo **gravado pelo `enforce`** em `omnira2faPreviousBrowserFlow`, não um nome fixo; quem
registrou autenticador continua dando o código, pelo fluxo padrão; quem não registrou entra só com senha). Se o registro não existe (realm
ligado por uma versão antiga do script, atributo apagado) ou aponta para um fluxo que não existe mais, o rollback **para sem mudar nada**
e diz o comando manual: ver o campo `browserFlow` no export do realm feito antes do `enforce` (`realm-omnira-before-2fa-enforce-*.json`)
e `kcadm.sh update realms/omnira -s browserFlow=<fluxo>`. Na ordem inversa, uma api ainda em `enforce` mandaria administradores sem código de volta à tela de login.
Papel, grupo e fluxo sem uso não mudam nada e podem ficar. Para voltar ao estado exato anterior: o dump do passo 1.

## Console e realm `master` fora do nginx público

`deploy/nginx/keycloak-public-locations.conf` abre só: `/realms/omnira/protocol/openid-connect/*` (authorize, token, certs, userinfo,
logout), `/realms/omnira/login-actions/*` (login, recuperação de senha, ações obrigatórias), `/realms/omnira/.well-known/*`,
`/realms/omnira/account` (a pessoa gerencia o próprio autenticador e sessões) e `/resources/*`. Tudo o mais responde 404 sem chegar ao
Keycloak: `/admin/` (console **e** API admin REST), `/realms/master/*`, outros realms, registro de clientes, health/metrics. Caminhos com
`..`, `%2e`, `%2f`, `%5c` ou `;` antes da query respondem 400.

Onde aplicar: no `server {}` do host de autenticação do nginx que fala com o Keycloak (no destino, o vhost do `auth.*` em
`/etc/nginx/sites-available/`), trocando o `location /` atual pelo `include`. Ordem:

1. Conferir que a api usa o endereço interno: `docker exec omnira-api printenv OMNIRA_KEYCLOAK_ADMIN_URL` (sem imprimir segredos) deve ser
   `http://keycloak:8888` (ou vazio = esse padrão).
2. Dar ao Keycloak um endereço administrativo interno: `KC_HOSTNAME_ADMIN=http://127.0.0.1:8888` no serviço `keycloak` (override privado)
   e recriar o Keycloak. Testar **antes** de fechar: `ssh -L 8888:127.0.0.1:8888 omnira-remoto` e abrir `http://127.0.0.1:8888/admin/`.
   O `kcadm` dentro do contêiner continua funcionando (`--server http://localhost:8888`).
3. Copiar os dois arquivos para `/etc/nginx/snippets/`, declarar `upstream omnira_keycloak { server 127.0.0.1:8888; }` e o `include` no
   vhost; `nginx -t`; backup do vhost anterior; `systemctl reload nginx`.
4. Conferir de fora (pelo nome público): `/realms/omnira/.well-known/openid-configuration` 200; `/admin/` 404;
   `/realms/master/.well-known/openid-configuration` 404; um login real no OMNIRA; um convite (a api cria a conta no Keycloak); recuperação
   de senha (o link do e-mail abre).
5. Rollback: restaurar o vhost anterior e `reload`.

Os nginx externos (NPM, origem) só repassam; o bloqueio no nginx mais próximo do Keycloak vale para todos. Se o Keycloak for publicado por
outro caminho, aplicar o mesmo snippet nele.

## Recuperação

### Perdi o autenticador (celular trocado, app apagado)
1. A pessoa avisa por um canal em que já é conhecida (não por e-mail novo); quem atende confirma a identidade (ex.: chamada de vídeo ou
   pergunta combinada) e registra num chamado: quem pediu, quem confirmou, quando.
2. Um administrador do Keycloak remove a credencial: console > realm `omnira` > Users > a pessoa > **Credentials** > `otp` > Delete; e
   **Sessions > Sign out** (ou o equivalente abaixo).
   ```
   kcadm.sh get users -r omnira -q email=<email> --fields id
   kcadm.sh get users/<id>/credentials -r omnira            # anota o id da credencial type=otp
   kcadm.sh delete users/<id>/credentials/<cred-id> -r omnira
   kcadm.sh create users/<id>/logout -r omnira               # encerra as sessões do Keycloak da pessoa
   ```
3. No próximo login a pessoa usa a senha e **registra um novo** autenticador (a conta continua no grupo: não existe bypass; nada fica
   desligado). O evento fica no log do Keycloak (`REMOVE_TOTP` quando é a pessoa; ação de admin no log do servidor) e no chamado.
4. Perdeu senha **e** autenticador: o "Esqueci minha senha" do realm pede o código para quem tem autenticador (fluxo padrão de reset);
   então o administrador faz o passo 2 e manda o e-mail de redefinição (`execute-actions-email` com `UPDATE_PASSWORD`, ver
   `KEYCLOAK-RECUPERACAO-DE-SENHA.md`).

### Revogar sessões (conta comprometida, celular roubado)
- **OMNIRA** (sessões e apps, na hora): console `/admin/plataforma` > Pessoas > Desligar, ou `omnira-hubctl --operator NOME person
  deactivate --email E`. Também desliga a conta no Keycloak (atributo `omnira_deactivated`). Provado: a sessão aberta da pessoa recebe 401
  na requisição seguinte.
- **Keycloak** (SSO, refresh tokens): Users > a pessoa > Sessions > Sign out, ou `kcadm.sh create users/<id>/logout -r omnira`. Todas as
  sessões do realm: Realm settings > Sessions > "Sign out all active sessions" (`kcadm.sh create logout-all -r omnira`). Isso **não**
  encerra sessões já abertas no OMNIRA (são opacas, do OMNIRA): para elas use o desligamento acima.
- Depois: trocar a senha (e-mail `UPDATE_PASSWORD`), remover o autenticador se o celular foi o comprometido, reativar
  (`person reactivate`).

### Acesso administrativo emergencial (break-glass) — documentado, não criado em produção
Uma conta de emergência **desligada por padrão**. Não existe porta dos fundos ligada: a conta só abre algo nos minutos em que alguém a liga,
e cada passo fica nos eventos do Keycloak.

**Criar (uma vez, só com ordem do dono)**
- Realm **master**, usuário `breakglass-<aaaamm>`, papel `admin`, senha longa aleatória, **`enabled=false`** desde a criação. Ligar
  `bruteForceProtected` no master.
  ```
  kcadm.sh create users -r master -s username=breakglass-<aaaamm> -s enabled=false
  kcadm.sh add-roles -r master --uusername breakglass-<aaaamm> --rolename admin
  kcadm.sh set-password -r master --username breakglass-<aaaamm>      # pede a senha no terminal; nunca na linha de comando
  ```
- Senha guardada **offline** (envelope lacrado no cofre, ou cofre de senhas offline com dois responsáveis); nunca em repositório, chat,
  e-mail ou `.env`. O TOTP é registrado no primeiro uso (required action `CONFIGURE_TOTP` na conta) e a semente vai para o mesmo cofre.
- Só alcançável pela rede interna: com o nginx abaixo, o master e o console não existem de fora; o caminho é o túnel SSH ao host
  (`ssh -L 8888:127.0.0.1:8888 omnira-remoto`), exigindo a chave SSH de quem opera.

**Usar: ligar → usar → desligar e trocar**
1. Abrir chamado: quem, quando, por quê; avisar o dono.
2. **Ligar**, por quem ainda tem admin do master: `kcadm.sh update users/<id> -r master -s enabled=true`
   (`kcadm.sh get users -r master -q username=breakglass-<aaaamm> --fields id,enabled`).
   Se nenhum admin do master funciona (o motivo do break-glass): com acesso root ao host, no banco do Keycloak
   `UPDATE user_entity SET enabled = true WHERE username = 'breakglass-<aaaamm>' AND realm_id = (SELECT id FROM realm WHERE name = 'master');`
   e `docker restart omnira-keycloak` (o cache de usuários do Keycloak não vê a mudança direta no banco). **Este caminho por SQL NÃO foi
   executado** no teste (o Keycloak descartável usa banco embutido); o caminho por kcadm foi.
   **Atenção: o caminho por SQL não gera evento de admin no Keycloak** (a mudança não passa pela API). Por isso ele **exige um registro
   externo antes de rodar**: chamado (ou ata) com data e hora de início e fim, operador que executou, quem autorizou, motivo e o comando
   exato; o reinício do container fica no log do Docker e a sessão SSH no log do host, que vão anexados ao registro. Sem esse registro o
   caminho por SQL não deve ser usado. Os `LOGIN` da conta depois disso aparecem normalmente nos eventos.
3. Usar pelo túnel, só para o necessário.
4. **Desligar e trocar** no mesmo atendimento: `kcadm.sh update users/<id> -r master -s enabled=false`;
   `kcadm.sh set-password -r master --username breakglass-<aaaamm>`; apagar a credencial `otp` (`kcadm.sh get users/<id>/credentials -r
   master`, depois `delete users/<id>/credentials/<cred-id>`) e repor `CONFIGURE_TOTP` (`-s 'requiredActions=["CONFIGURE_TOTP"]'`);
   `kcadm.sh create users/<id>/logout -r master`. Nova senha no cofre. Fechar o chamado com os eventos (abaixo).
5. Revisar a cada 6 meses: ligar, login de teste pelo túnel, desligar, trocar (mesmo roteiro).

**Eventos e alerta** (Realm settings > Events, nos realms `master` **e** `omnira`)
- Ligar eventos de login e de admin, com detalhes e retenção de 90 dias:
  ```
  kcadm.sh update realms/master -s eventsEnabled=true -s eventsExpiration=7776000 -s adminEventsEnabled=true \
    -s adminEventsDetailsEnabled=true \
    -s 'enabledEventTypes=["LOGIN","LOGIN_ERROR","CODE_TO_TOKEN","LOGOUT","UPDATE_TOTP","REMOVE_TOTP","UPDATE_PASSWORD","RESET_PASSWORD"]'
  ```
  (o mesmo em `realms/omnira`). Para alerta por log, os eventos também saem no log do container com
  `KC_SPI_EVENTS_LISTENER_JBOSS_LOGGING_SUCCESS_LEVEL=info` (listener `jboss-logging`, já padrão do realm).
- O que vigiar (consulta: `kcadm.sh get events -r master -q user=<id>`, `kcadm.sh get admin-events -r master`):
  - **qualquer** `LOGIN` ou `LOGIN_ERROR` da conta `breakglass-*` (fora de um chamado aberto = incidente);
  - evento de admin `UPDATE users/<id do break-glass>` (alguém ligou a conta) e `ACTION .../reset-password`; **um `LOGIN` da conta sem
    `UPDATE` antes** significa que foi ligada por SQL: conferir o registro externo obrigatório (acima);
  - `LOGIN_ERROR` em rajada em qualquer conta do master (força bruta; `bruteForceProtected` bloqueia, o alerta avisa);
  - no realm `omnira`: `REMOVE_TOTP`, `DELETE users/<id>/credentials/*` (autenticador removido por admin), mudanças de
    `authentication/*` e de `browserFlow` (alguém desligando o 2FA).
- Sem monitor ligado a isso hoje: a recomendação é um job (cron do host ou o monitor já usado) que rode as duas consultas acima a cada 5 min
  e avise pelo canal de alertas. **NÃO EXECUTADO** em produção; provado só que os eventos são gravados (Keycloak descartável).
- O admin de dia a dia do master (o de `KEYCLOAK_ADMIN`) também deve registrar TOTP (passo 5 da implantação).

## Evidência (2026-12-08, worktree `simp/keycloak-2fa`)

- UNIT: `go test ./internal/platform/authn ./internal/tenancy/adapters ./internal/platform/config` ok (Bearer: admin sem `otp` 403
  `admin_mfa_required` nas três fronteiras, agente 200, erro de política falha fechada, `sync`/`off` nunca recusam).
- POSTGRES (`scripts/test-integration-one.sh`, banco descartável, migrations até 000227): pacote `authn` inteiro ok;
  `TestPostgresRequiresAdminMFA` (Tenant A/B, revogados, convites); app: login de admin sem `otp` 403 sem instalação e com entrada no grupo,
  com `otp` acesso e refresh ok, agente promovido recusado no uso e no refresh e de volta ao normal ao perder o papel; `httpserver` e
  `hub/provisioning` (Device/People) ok.
- HTTP/E2E (`scripts/test-keycloak-2fa.sh`, Keycloak 25 descartável + api real em `enforce`): 49 PASS, 0 FAIL. Inclui rollback para fluxo
  próprio do realm, recusa do rollback sem registro e com fluxo apagado (vistos vermelhos antes contra o script antigo:
  `CONFIGURE_SCRIPT=<versão anterior> E2E=0`, 4 FAIL), break-glass desligado → ligado → desligado e trocado com eventos de login e de admin
  gravados, Bearer de agente 200 / mesmo token após promoção 403 / admin com código 200, opt-in do agente e desligamento pelo operador.
- nginx: `scripts/test-keycloak-nginx.sh` 29/29.
- NÃO EXECUTADO: app nativo contra Keycloak real (o realm de teste não tem `omnira-mobile`; coberto com IdP falso + Postgres real);
  habilitar o break-glass por SQL; alerta ligado a monitor; Playwright (usado navegador HTTP próprio); nada em produção.

## Execução em homologação isolada, 2026-12-09, iniciada sobre o commit abef37ae (código de autenticação idêntico ao HEAD; branch `simp/rc1-safe-defaults`)

Máquina de desenvolvimento, Docker, tudo descartável (Keycloak 25.0 com `deploy/keycloak/omnira-realm.json`, Postgres e NATS próprios, api real compilada da
árvore, limpos ao fim). Nenhum Keycloak real, produção, WhatsApp ou CRM foi tocado. Resultado real, sem retoque:
- `scripts/test-keycloak-2fa.sh` (E2E=1, api em `OMNIRA_AUTH_ADMIN_MFA=enforce`): **49 PASS, 0 FAIL**. Cobre: administrador de empresa (conta com papel
  `tenant_admin`, também convite pendente) entra no grupo, registra o autenticador e depois senha + código; código errado e senha errada recusados;
  agente só com senha e fora do grupo; opt-in do agente (`action=totp`) passa a pedir código; login público intacto (agente 200, sem laço);
  perda do autenticador (remoção pelo admin + logout das sessões + novo cadastro, sem bypass); troca de senha com código; Bearer de agente 200, o
  mesmo token após promoção 403 `admin_mfa_required`, administrador com código 200; rollback para o fluxo anterior e recusas seguras do rollback;
  break-glass criado desligado, ligado, desligado e trocado, com eventos de login e de admin gravados; revogação: o operador desliga a pessoa, a sessão
  do OMNIRA cai na hora e o Keycloak recusa novo login. Lacuna conhecida reconfirmada (sessão de navegador aberta antes da promoção segue até expirar).
- `scripts/test-keycloak-nginx.sh`: **29 PASS, 0 FAIL** (login público, `.well-known`, JWKS, token, conta, recuperação de senha e recursos 200/400 como
  esperado; `/admin/`, API admin, realm `master`, registro de clientes, health e metrics 404; truques de `..`, `%2e`, `%2f`, `;` 404/400; console
  só pela porta do túnel; agente e administrador (com cadastro do TOTP) entram **através** do nginx).
- `scripts/test-keycloak-logins.sh` (convites/provisionador, não é 2FA): **não executado** nesta rodada.
- **O operador da plataforma não foi logado como usuário distinto** nesses scripts: a regra "operador exige 2FA" está provada por
  `TestPostgresRequiresAdminMFA` (operador, `tenant_admin`, `hub_admin`, convite, revogados) e pelos testes do `authn`, não por login real do operador.
- **BLOQUEADO / não executado:** app nativo contra Keycloak real (sem cliente `omnira-mobile` no realm de teste), break-glass por SQL, alerta ligado a monitor,
  Playwright (navegador HTTP próprio), qualquer passo em produção.
- **`OMNIRA_AUTH_ADMIN_MFA=enforce` NÃO é padrão** e não foi ligado em nenhum arquivo de produção: depende de autorização do dono e dos passos 3 a 8 da
  implantação acima (nesta ordem, com `configure-2fa.sh status` mostrando `browserFlow=omnira-browser-mfa flow=ok` antes do `enforce` da api).

## Riscos e limites
- Sessão **do navegador** aberta antes da promoção vale até expirar (lacuna acima); as do app e os tokens Bearer são recusados no uso
  seguinte, e streams SSE abertos com eles caem no recheck seguinte.
- Erro inesperado ao ler o dono de um refresh do app: 503 sem rotacionar (falha fechada); token inválido continua 401.
- `enforce` recusa tokens Bearer de administradores sem `otp`: um script que usa *password grant* com conta administradora para de
  funcionar (uso esperado: contas de serviço não administradoras ou tokens com código).
- A sincronização com o grupo depende do provisionador; em `sync`, uma falha só gera log e é refeita no próximo login.
- `enforce` com o realm sem o fluxo (`rollback` feito mas a api ainda em `enforce`) faz administradores voltarem à tela de login: o rollback é
  sempre nos dois lados (script e variável), na ordem: primeiro `OMNIRA_AUTH_ADMIN_MFA=sync/off`, depois `configure-2fa.sh rollback`.
- Contas criadas por convite com senha temporária, com o OMNIRA em `enforce`: o primeiro acesso de um novo administrador é senha nova, depois
  um login que cadastra o autenticador e outro que pede o primeiro código (três vezes a senha). Provado; seguro, mas cansativo. Com o OMNIRA
  em `sync` (e o fluxo ligado no Keycloak) o primeiro acesso é só senha nova e, no login seguinte, senha + cadastro do autenticador.
