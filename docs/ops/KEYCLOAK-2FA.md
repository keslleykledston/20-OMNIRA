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
  AMR no cliente `omnira-web` (`amr: ["pwd","otp"]`).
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
- **Decisão sobre `amr`/`acr` (rotas administrativas).** O OMNIRA não lê o token a cada requisição: o token só existe no callback, que cria a
  sessão opaca. Por isso a conferência é **no callback**, uma vez por login, e não por rota. Em `enforce`, um administrador cujo token não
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
- **Lacuna conhecida.** Quem vira administrador com uma sessão do OMNIRA já aberta continua nela até ela acabar (no máximo
  `OMNIRA_SESSION_MAX_LIFETIME`, hoje 10 h) ou ser revogada; o código passa a ser pedido no login seguinte. Para cortar na hora: revogar
  sessões (abaixo).

## Peças versionadas

| Arquivo | O que é |
|---|---|
| `deploy/keycloak/configure-2fa.sh` | `status` / `prepare` / `enforce` / `rollback`, idempotente, com backup do realm antes de mudar |
| `deploy/nginx/keycloak-public-locations.conf`, `keycloak-proxy-params.conf` | o que o nginx público abre e fecha no host do Keycloak |
| `internal/platform/authn/oidc_admin_mfa.go`, `oidc.go` | modo, conferência no callback, `action=totp` |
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
3. **`configure-2fa.sh status`, depois `prepare`.** Cria papel, grupo, política TOTP, fluxo (não ligado) e o claim `amr`. Login de todos
   continua igual (o fluxo do realm ainda é `browser`). `status` deve terminar com `flow=ok browserFlow=browser`.
4. **O operador primeiro.** O dono/operador registra o próprio autenticador: OMNIRA > Alterar senha > **Configurar verificação em duas
   etapas** (ou `https://auth.../realms/omnira/account/` > Signing in). Sai e entra de novo: o Keycloak já pede o código (o fluxo padrão
   pede para quem registrou). Só siga com o login com código funcionando.
5. **Admin do Keycloak (realm master) e break-glass** (seção abaixo) antes de fechar o console no nginx.
6. **`OMNIRA_AUTH_ADMIN_MFA=sync`** no `.env` (append com `printf >>`, backup antes) e recriar a api. A cada login de administrador o log diz
   `put in the two-step group`. Conferir quem já entrou: console > Groups > `omnira-mfa-required` > Members (ou `configure-2fa.sh status`,
   campo `members`). Avisar os administradores: "no próximo login o OMNIRA vai pedir para cadastrar um autenticador no celular".
7. **`configure-2fa.sh enforce`.** Liga o fluxo. A partir daí, membros do grupo: senha + código (cadastram na hora se ainda não têm).
   Testar com uma conta administradora de teste em janela anônima.
8. **Depois de todos os administradores ativos terem entrado ao menos uma vez:** `OMNIRA_AUTH_ADMIN_MFA=enforce` e recriar a api. Agora o
   OMNIRA também recusa sessão de administrador sem código (pega quem tinha sessão SSO antiga ou foi promovido sem estar no grupo).
9. **nginx** (seção abaixo).

**Rollback** (qualquer passo, em minutos, sem perder dados), nesta ordem: (1) `OMNIRA_AUTH_ADMIN_MFA=off` (ou `sync`) e recriar a api;
(2) `configure-2fa.sh rollback` (volta o fluxo `browser`; quem registrou autenticador continua dando o código, pelo fluxo padrão; quem não
registrou entra só com senha). Na ordem inversa, uma api ainda em `enforce` mandaria administradores sem código de volta à tela de login.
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

### Acesso administrativo emergencial (break-glass) — documentado, não criado
- Uma conta no realm **master** só para emergência (`breakglass-<aaaamm>`), papel `admin`, senha longa aleatória e TOTP obrigatório
  (required action `CONFIGURE_TOTP` no primeiro login; o fluxo padrão do master pede o código a quem registrou). Também ligar
  `bruteForceProtected` no master.
- Senha e semente/QR guardados **offline** (envelope lacrado no cofre, ou cofre de senhas offline com dois responsáveis); nunca em
  repositório, chat, e-mail ou `.env`.
- Só alcançável pela rede interna: com o nginx acima, o master e o console não existem de fora; o caminho é o túnel SSH ao host
  (`ssh -L 8888:127.0.0.1:8888 omnira-remoto`), exigindo a chave SSH de quem opera.
- Uso: registrar no chamado quem, quando e por quê; ao terminar, trocar a senha e regenerar o TOTP da conta, e guardar de novo. Revisar a
  cada 6 meses (login de teste pelo túnel).
- O admin de dia a dia do master (o de `KEYCLOAK_ADMIN`) também deve registrar TOTP (passo 5 da implantação).

## Evidência (2026-12-08, worktree `simp/keycloak-2fa`)

Preenchida com os resultados reais das execuções; ver a entrega da fatia.

## Riscos e limites
- Sessão aberta antes da promoção vale até expirar (lacuna acima).
- A sincronização com o grupo depende do provisionador; em `sync`, uma falha só gera log e é refeita no próximo login.
- `enforce` com o realm sem o fluxo (`rollback` feito mas a api ainda em `enforce`) faz administradores voltarem à tela de login: o rollback é
  sempre nos dois lados (script e variável), na ordem: primeiro `OMNIRA_AUTH_ADMIN_MFA=sync/off`, depois `configure-2fa.sh rollback`.
- Contas criadas por convite com senha temporária, com o OMNIRA em `enforce`: o primeiro acesso de um novo administrador é senha nova, depois
  um login que cadastra o autenticador e outro que pede o primeiro código (três vezes a senha). Provado; seguro, mas cansativo. Com o OMNIRA
  em `sync` (e o fluxo ligado no Keycloak) o primeiro acesso é só senha nova e, no login seguinte, senha + cadastro do autenticador.
