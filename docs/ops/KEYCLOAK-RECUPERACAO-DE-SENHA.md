# Recuperação de senha pelo Keycloak (realm `omnira`)

Estado: **ligada em produção em 2026-10-18** (pedido do dono: a tela de login não tinha "Esqueceu a senha?").

## O que o usuário vê
Na tela de login (`auth.devops.k3gsolutions.com.br`, em português) há o link **Esqueceu sua senha?**. Ele pede o e-mail ou usuário, o Keycloak manda um **link que vale 15 minutos** para o e-mail cadastrado e a pessoa define uma senha nova (política do realm: 8 caracteres, maiúscula, minúscula e número). A resposta da tela é a mesma exista ou não a conta (não revela quem tem cadastro).

## O que foi alterado no realm (e por quê)
| Opção | Antes | Agora |
|---|---|---|
| `resetPasswordAllowed` | `false` | `true` (o link aparece) |
| `smtpServer` | vazio | o mesmo SMTP da K3G que o OMNIRA já usa para convites (`mail.k3gsolutions.com.br`, 587, STARTTLS, remetente "OMNIRA <autenticacao@...>"); sem e-mail não há recuperação |
| `actionTokenGeneratedByUserLifespan` | 300 s | 900 s (o link de redefinição vale 15 min) |
| `internationalizationEnabled` / `supportedLocales` | desligado | ligado, `pt-BR` e `en`; `defaultLocale` `pt-BR`. A tela de login e os e-mails saem em português |

Não mudou nenhum código do OMNIRA. Backup do realm **antes** da mudança: `~/.config/omnira/keycloak-realm-omnira-before-recovery-20261018T042635Z.json` (0600, fora do repositório).

`deploy/keycloak/omnira-realm.json` recebeu as opções acima (para um ambiente novo). O **SMTP não vai nesse arquivo** (tem senha): em ambiente novo configure em Realm settings > Email, ou com `kcadm` (receita abaixo).

## Prova feita
- A página de login devolve o link `reset-credentials` e o texto "Esqueceu sua senha?".
- Um e-mail de redefinição foi enviado pelo admin ao próprio dono (`execute-actions-email`, ação `UPDATE_PASSWORD`, validade 900 s) e o Keycloak aceitou o envio sem erro de SMTP.

## Como configurar o SMTP em outro ambiente (sem expor a senha)
A senha do admin do Keycloak e a do SMTP nunca vão em argumento de linha de comando. Monte o JSON em arquivo `0600` e use `kcadm.sh update realms/omnira -f arquivo.json` (o `--config` vai no fim do comando no kcadm 25). Receita completa de login do `kcadm` em `ops-facts` da memória do projeto.

## Como desfazer
`kcadm.sh update realms/omnira -s resetPasswordAllowed=false` (o link some). Para voltar tudo, reaplique o backup do realm (o SMTP e o idioma ficam como antes).

## Redefinir a senha de alguém (administrador)
No Keycloak (realm `omnira` > Users > a pessoa > Credentials > Reset password), ou pelo `kcadm` com a ação `UPDATE_PASSWORD` por e-mail (`users/<id>/execute-actions-email`, `lifespan=900`). Evite escolher a senha pela pessoa; mande o link.

## Proteção contra tentativa em massa (brute force): LIGADA em 2026-10-18
Realm `omnira`: `bruteForceProtected=true`, bloqueio **temporário** (nunca permanente). **5 falhas** seguidas bloqueiam o usuário por **60 s**; cada falha nova soma 60 s, até **15 minutos**; o contador zera depois de 12 h sem falha. Falhas em menos de 1 s do login anterior (robô) bloqueiam por 60 s. Backup anterior: `~/.config/omnira/keycloak-realm-omnira-before-bruteforce-*.json`. Está também no `deploy/keycloak/omnira-realm.json`.

Efeito prático: quem erra a senha 5 vezes espera um minuto; um atacante deixa de poder tentar milhares de senhas. Contrapartida conhecida: alguém pode **bloquear temporariamente** uma conta conhecida errando de propósito (negação de serviço de baixo custo); o bloqueio expira sozinho, e o administrador pode liberar em Users > a pessoa > Credentials. Para desfazer: `kcadm.sh update realms/omnira -s bruteForceProtected=false`.

## Ainda em aberto (recomendações, não feitas)
- **Eventos de login** do realm: estão em log, mas não há painel; considere guardar `LOGIN_ERROR`, `RESET_PASSWORD` e os bloqueios.
- **Admin do Keycloak** (`/admin/` e `/realms/master/` no nginx público): continua alcançável de fora (item do dono; o realm `master` também está sem brute force).
  Snippet versionado e procedimento (2026-12-08, não aplicado): `KEYCLOAK-2FA.md`, seção "Console e realm `master` fora do nginx público".

## Senha só no Keycloak (2026-12-08)
- Removidas as rotas locais `POST /api/v1/auth/password-reset-request`, `/password-reset` e `/password-change` (respondem 404). Só
  existiam no modo sem OIDC, gravavam `users.password_hash`, que o login nunca lê, e o reset não tinha remetente. Chamadores
  conferidos: `web/src/lib/api.ts` (removidos), `PasswordChangePage` (trocada), `Login.tsx` (desvio por `password_expires_at` removido),
  `web/tests/e2e/agent-onboarding.spec.ts` (fora de qualquer config do Playwright; cenários marcados `skip`), docs de deploy antigos.
  Nenhum script, app nativo ou serviço chama essas rotas.
- **Trocar senha** (`/settings/password`) leva a `GET /api/v1/auth/oidc/start?action=password`: o mesmo login OIDC com
  `kc_action=UPDATE_PASSWORD` (ação iniciada pela aplicação, ligada por padrão no Keycloak 25). A pessoa confirma quem é, define a senha
  no Keycloak e volta logada. Sem OIDC (dev) a tela diz que não há senha para trocar.
- O aceite de convite com senha não grava mais `password_expires_at`, e a sessão não o devolve mais (a troca obrigatória é o
  `UPDATE_PASSWORD` da conta criada pelo convite). Colunas e dados antigos ficaram como estão.

## Desligar pessoa da plataforma (2026-12-08)
Console `/admin/plataforma` > aba **Pessoas** (operador de plataforma), ou `omnira-hubctl --operator NOME person deactivate --email E`.
Encerra todas as sessões e apps da pessoa na hora, marca `users.status=inactive` e desliga a conta no Keycloak (atributo
`omnira_deactivated`). O hubctl só desliga no Keycloak se `OMNIRA_KEYCLOAK_PROVISIONER_SECRET` e `OMNIRA_AUTH_ISSUER` estiverem no
ambiente; senão avisa para fazer no console do Keycloak. Reativar (`person reactivate`) religa só a conta que o OMNIRA desligou.
