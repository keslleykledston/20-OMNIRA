# Dev local: https://omnira.devops.k3gsolutions.com.br

O `omnira.devops` e o `auth.devops` são o ambiente de **desenvolvimento local em Docker** deste servidor (devops). A produção é independente (`omnira.k3gsolutions.com.br`, host remoto): nada aqui toca nela.

```
navegador -> nginx do host (443, LE) -> 127.0.0.1:23000 (container web) -> api / SSE / webhooks
auth.devops -> nginx do host -> 127.0.0.1:8888 (Keycloak do dev, container)
```

## Comandos

```bash
export OMNIRA_DEV_ENV=/data/home-moved/Projects/_legacy_lowercase_projects/20-OMNIRA/.env      # .env real (600, fora do git)
export OMNIRA_DEV_OVERLAY=/data/cafegpt/tmp/omnira-dev-config/dev-overrides.env                 # ajustes do dev (sem segredos)
scripts/dev-devops.sh up|status|logs [servico]|down       # projeto compose 20-omnira; `down` NUNCA remove volumes
```

Compose: `docker-compose.yml` + `deploy/compose/dev-devops.yml` (porta 23000 no web, sem porta no api, `auth.devops` resolvido pelo host via `host-gateway`). O `docker-compose.override.yml` local antigo foi removido do repositório (arquivo de host); este o substitui.

## Dados e credenciais reaproveitados (ordem do dono)

Volumes do dev anterior (`20-omnira_postgres_data`, `_keycloak_postgres_data`, `_nats_data`, `_waha_media`) e o `.env` real: chaves, URLs e tokens (Keycloak, IA Gemini, SMTP, credenciais cifradas das integrações como o CRM). Os volumes são os do dev de antes da produção ir para o host remoto: **contêm dados reais** daquela época. Backup frio feito antes da migração: `/data/cafegpt/tmp/omnira-dev-backup/20261209/` (`SHA256SUMS`). A migração aplicou 64 arquivos (até `000236`).

## O que fica DESLIGADO

- **WhatsApp oficial (Meta)**: `OMNIRA_META_ENABLED=false` (a conexão meta_cloud do banco fica inerte).
- **WAHA**: LIGADO em 2026-12-09 para o número de teste do dono, com volumes NOVOS (`waha_dev_sessions`, `waha_dev_media`); a sessão entra por QR code no OMNIRA dev (Canais > Adicionar canal > WhatsApp não oficial). O volume `20-omnira_waha_sessions` (2,7 GB, sessões reais antigas) NÃO é carregado: subi-lo pode derrubar a sessão da produção.
- Automações desligadas (o número do WAHA é pessoal do dono: nenhuma mensagem automática a contato): `OMNIRA_FLOWS_ENABLED=false`, `OMNIRA_SERVICE_PROTOCOL_NOTICE_ENABLED=false`, `OMNIRA_SERVICE_AUTO_OPEN_ON_CLAIM_ENABLED=false` e `OMNIRA_SERVICE_FINALIZE_HOOK_ENABLED=false` (estas duas escreveriam no CRM real). A allowlist fechada barra qualquer envio no `ChannelService`, a saída única de todos os caminhos.
- Poller de status de chamados (`OMNIRA_TICKET_STATUS_POLL_ENABLED=false`, padrão).
- Allowlist de destinatários FECHADA (`OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=+99999999999`): o OMNIRA dev recebe, mas não envia a ninguém, porque o banco do dev tem contatos reais. Liste os números de teste em `dev-overrides.env` e rode `scripts/dev-devops.sh up`.

## nginx do host

Backups: `/etc/nginx/conf.d/00-omnira.conf.before-local-dev-20261209120557` e `01-omnira-auth.conf.before-local-dev-20261209120557` (o estado anterior fazia proxy para o host remoto de produção, `[2804:1cc4:8000:1:20c:29ff:fe58:ce20]:60443`, e para um túnel SSH em `127.0.0.1:19888` que estava fora do ar). Fontes das configurações novas: `/data/cafegpt/tmp/omnira-dev-config/nginx/`. Reverter: copiar os backups de volta, `nginx -t`, `systemctl reload nginx`.

## Transcrição de áudio (Whisper local)

O serviço `omnira-whisper` (host, systemd; `docs/ops/WHISPER.md`) foi **iniciado** em 2026-12-09 com `systemctl start` (não foi habilitado no boot: após um reboot do host, `sudo systemctl start omnira-whisper` de novo). Roda na **CPU**: o `nvidia-smi` falha com "Driver/library version mismatch", então a GPU está indisponível até o driver ser realinhado (reboot do host). A transcrição fica **só na conversa**, para a IA usar como contexto (`context_repository`); nenhum caminho a envia ao cliente. Se o motor cair, o áudio fica "pendente" com novas tentativas por até 30 min e a tela passa a dizer que está demorando.

## Correções de frontend/backend feitas a partir da validação (commit `3df8a092`)

Aviso de falha de envio não passa mais sob o horário; o painel de roteamento não diz "na fila" quando há atendente; transcrição pendente há mais de 3 min avisa que está demorando; linha de provedor desligado no servidor (ex.: Meta no dev) continua listada, mas não é oferecida em "Outros canais".
