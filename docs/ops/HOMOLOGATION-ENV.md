# Ambiente isolado de homologação (projeto compose `omnira-hml`)

OMNIRA (api, worker, web, migrate, seed) + PostgreSQL + NATS + Valkey + Keycloak (fluxo de 2 passos) + WAHA (`gows-2026.11.1`) **sem sessão e sem número**, atrás de um edge TLS com CA de homologação. `OMNIRA_ENV=staging`, `OMNIRA_AUTH_ADMIN_MFA=enforce` (autorizado SÓ aqui), IA desligada, poller desligado, inbox legado ligado (padrão atual). Nenhuma chamada ao CRM e nenhum WhatsApp real. Reusa `docker-compose.yml`, `scripts/production-preflight.sh` e `scripts/waha-homologation/lib.sh`. Nada de outros projetos é tocado: tudo é escopado por `-p omnira-hml` (nomes `omnira-hml-*`).

## Comandos

| Comando | O que faz |
|---|---|
| `scripts/homologation/up.sh` | 1ª vez: gera segredos aleatórios; depois constrói, sobe, configura o Keycloak, migra, semeia e roda `status.sh` |
| `scripts/homologation/status.sh` | ~50 verificações: migrations, flags da api, realm/MFA, NATS, WAHA, `/internal` fechado, cabeçalhos, TLS |
| `scripts/homologation/preflight.sh [--static] [--for-legacy-off] [--for-poller-on] [--real-send]` | recusa arquivo de segredo fora de 600/fora do repositório, endereço de CRM de produção, allowlist vazia, config de produção |
| `scripts/homologation/up.sh legacy-inbox off\|on` | `OMNIRA_HUB_LEGACY_INBOX_ENABLED` (reversível; `off` roda antes a checagem de paridade) |
| `scripts/homologation/up.sh poller on\|off` | `OMNIRA_TICKET_STATUS_POLL_ENABLED` só no worker; `on` exige conexão `k3g_crm` ativa de HOMOLOGAÇÃO |
| `scripts/homologation/up.sh apply` | recria api+worker depois de editar o `stack.env` (ex.: allowlist) |
| `scripts/homologation/grants-inventory.sh` | inventário SOMENTE LEITURA das concessões afetadas (ids apenas) contra o banco de homologação |
| `scripts/homologation/restore-rehearsal.sh [--roles r.sql] <dump>` | restaura um dump REAL num Postgres isolado `omnira-hml-restore` (sem rede, sem porta), mede o tempo, confere ledger e RLS; nunca toca na origem |
| `scripts/homologation/txgate-lab-checks.sh` | medições do commit-gate em servidor real (`docs/ops/TXGATE-HOMOLOGACAO.md`) |
| `scripts/homologation/down.sh [--rmi] [--purge-secrets]` | remove só o projeto `omnira-hml*` e prova que nada sobrou; os segredos ficam |

## Segredos (nunca em prompt, chat, commit ou log)

Diretório `HML_CONFIG_DIR` (padrão `/etc/omnira-hml` se gravável, senão `~/.config/omnira-hml`; **tem de ficar fora de qualquer repositório git**, modo 700): `stack.env` (600), `keycloak-admin.pw`, `tls/` (CA e chave do edge), `crm-homol.token` (o dono grava aqui o token do CRM de homologação; arquivo 600). O preflight recusa modo diferente de 600, dono diferente e caminho dentro de um repositório. Exemplo: `HML_CONFIG_DIR=/data/cafegpt/tmp/omnira-hml-config scripts/homologation/up.sh`.

## O que é autônomo e o que depende de você

| Autônomo (feito e provado em 2026-12-09, `/data/cafegpt/tmp/omnira-evidence/rc1-homologation-env/`) | Depende de credencial, número ou participante |
|---|---|
| subida limpa, migrations 000232, `status.sh` PASS (52 OK), MFA `enforce` ativo, WAHA sem sessão, edge sem `/internal`, preflight com 3 recusas provadas (arquivo 644, CRM de produção, allowlist ausente), toggle do inbox legado off→on, inventário de concessões em cópia semeada, ensaio de restauração PASS | token e URL do CRM de **homologação** (`crm-homol.token`, depois "Integrações > CRM K3G" com `https://api-homol.k3gsolutions.com.br`); número de teste e grupo exclusivo (vincular a sessão WAHA e preencher `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST`); usuários de teste por papel no realm (admin da plataforma, admin da organização, agente) para provar o login com 2º fator de ponta a ponta |

## MFA administrativo

Em homologação a api roda com `OMNIRA_AUTH_ADMIN_MFA=enforce` (métrica `omnira_auth_admin_mfa_enforced=1`) e o realm tem o fluxo `omnira-browser-mfa` com TOTP 6 dígitos/30 s e `configure_totp`. A recuperação de acesso (autenticador perdido, quebra-vidro, revogação de sessão) foi **validada em Keycloak descartável** por `scripts/test-keycloak-2fa.sh` (49/49) e está descrita em `docs/ops/KEYCLOAK-2FA.md`; o ciclo completo com pessoas reais depende dos usuários de teste acima. Produção **não** foi alterada.

## Scripts de produção: o que realmente fazem

Ver `docs/ops/RC1-HOMOLOGATION.md` §4 (o nome do script não garante somente leitura: `backup-restore-check.sh` cria e apaga bancos, `backup-omnira-db.sh` apaga backups antigos e copia para fora).
