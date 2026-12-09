# Auditoria: CRM/ERP, automações, instalação/atualização, API headless, IA (2026-12-08)

Somente leitura em `b6d73f50`. Testes Postgres citados existem; não foram rodados nesta auditoria.

## Decisões

| Área | Estado | Decisão |
|---|---|---|
| IXC | conector escrito pela doc pública, nunca validado; **não ligado**; descritor indisponível; "testar conexão" exige listagem autenticada válida; divergências com a doc em `docs/ops/IXC-HOMOLOGATION.md` | DEFER (P2, dono 2026-12-08); o CRM P0 é o K3G CRM |
| k3gcrm (consultas) + k3g_ticketing (chamados) | mapeado contra o real em 2026-09-20; primeira integração operacional (P0) | KEEP/EXTEND (fatia `simp/k3gcrm`) |
| Chamado ERP (abertura) | idempotência forte; timeout → `outcome_unknown`, nunca repete | KEEP |
| Reconciliação de chamado | só leitura; tentativa presa bloqueia a conversa até intervenção no banco (`create_external_ticket.go:300-307,415-419`) | FIX |
| OS externa (servicectx) | gateways nunca ligados → 503 sempre (`servicectx/adapters/wiring.go:22-23`) | MERGE com chamados ou DEFER |
| Chatwoot → engine | CRM consulta `/external/events`; doc P2 desatualizado | KEEP; atualizar doc |
| Flow Builder | 30+ nós; nó HTTP `http_request` só para destinos do admin (ADR-0019 adendo 2026-12-08, flag off); `create_ticket` é local | KEEP; documentar |
| Templates ISP | 12 ISP/NOC + K3G; sem varejo (2ª via, desbloqueio) | KEEP |
| Roteamento | caminho antigo e flag `OMNIRA_ROUTING_ENGINE_*` retirados na branch `simp/routing` (paridade em Postgres real, ADR-0044 §11.12); não implantado; piloto na K3G pendente | DONE (branch) |
| Respostas rápidas | implementadas na branch `simp/quick-replies` (migration 000225, `/quick-replies`, `/` no composer, Configurações > Respostas rápidas); não implantado | DONE (branch) |
| Instalação | ~~`docker-compose.prod.yml` sobe em modo mock (é lab); override versionado~~ branch `simp/compose-prod`: um compose + `.env` por ambiente, arquivo do host via `COMPOSE_FILE`, produção recusa mock/credencial ausente/chave inválida (`docs/architecture/DEPLOYMENT-NGINX.md`); não implantado | DONE (branch) |
| Migrations, backup/restore, rollback, health | ok | KEEP |
| Update Manager | assinatura/CI/registry BLOCKED_EXTERNAL | DEFER; `deploy.sh` + backup verificado é o caminho oficial |
| Higiene | binários `omnira-api`/`omnira-worker` e arquivos `Empresa`, `Ltda}` versionados | REMOVE |
| Contratos | `validate-specs.sh` valida 2 de 9; `group-ai-v1.yaml:195` YAML inválido | FIX |
| Webhooks de saída, escrita externa idempotente, grupos fora do headless | ok | KEEP |
| IA | opcional, desligada por padrão; sem teto global para a chave da plataforma | SIMPLIFY |

## Perdas silenciosas
| Onde | Hoje |
|---|---|
| Meta `location`/`contacts`/`reaction`/tipos novos (`channels/meta/inbound.go:126`) | ~~descartado sem log nem métrica~~ CORRIGIDO (simp/unsupported-msgs): localização/contato visíveis, resto placeholder; reação só log+métrica |
| WAHA sem texto nem mídia (localização, vCard, enquete, reação) | ~~202 + métrica; nada na conversa~~ CORRIGIDO: localização/contato/enquete visíveis, desconhecido = placeholder; reação só log+métrica |
| WAHA `@lid` não resolvido | ENTRA se o LID já está ligado a um contato na mesma conexão; senão 202 + métrica + alerta + evento consultável (conteúdo não guardado) — `RUNBOOK-INBOX-WAHA.md` |
| Grupo `pending` com captura desligada | descartado por design, sem aviso |

## Prioridade
1. Destravar chamado ERP preso (ação de reconciliação auditada + métrica/alerta).
2. Placeholder na conversa para conteúdo não suportado; alerta para `@lid` não resolvido.
3. Esconder IXC até estar ligado.
4. Validar todos os contratos; corrigir `group-ai-v1.yaml`.
5. ~~Respostas rápidas.~~ Feito na branch `simp/quick-replies` (não implantado).
6. Um caminho de deploy sem armadilhas; tirar binários e arquivos espúrios do git.
