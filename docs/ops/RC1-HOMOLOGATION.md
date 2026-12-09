# OMNIRA RC1 — entrega para homologação

Lista única do que depende do responsável pelo produto e do projeto K3G CRM. Decisões já respondidas **não** voltam aqui (ver `docs/AI_HANDOFF.md`). Nada neste documento autoriza deploy, merge na `main`, push, tag ou ação em produção.

Rótulos: **REAL** (componentes reais nesta máquina) · **SIMULADO** (WAHA, Meta, antivírus ou CRM simulados) · **FIXTURE** (servidor HTTP falso) · **NÃO EXECUTADO**. Evidência persistente em `/data/cafegpt/tmp/omnira-evidence/` e bundle da branch em `rc1-bundle/`; cada resultado é ligado ao commit testado.

## 0. Gate final (commit `58dab29e`, execução real nesta máquina; harness corrigido em `1fa85d77`)

`go build ./... && go vet ./...` PASS · migrations 207→232 PASS · integração Go/Postgres/NATS completa PASS · `tsc` PASS · Vitest 139 arquivos / 1.514 testes PASS · jornadas J00–J20 e **J23** 22/22 PASS (WAHA, CRM e antivírus **simulados**) · **J22** instalação limpa por compose 41/41 PASS (WAHA `gows-2026.11.1`) · provas do commit-gate (`rc1-txgate/proofs.txt`) PASS. Pasta: `rc1-gate-58dab29e/`.
Ocorrências **não explicadas** mantidas: 11 falhas intermediárias do Vitest (2026-12-08) e a falha da J22 dentro do harness com carga ~54 (`3d46badb`). Nesta rodada, 2 incidentes de **infraestrutura** (não de código): na 1ª execução completa a J23 falhou por cache de 60 s do diretório de grupos (corrigido no harness); na repetição seguinte o contêiner Postgres descartável morreu e o Docker ficou sem faixas de rede (redes de testes antigos), com carga do host ~20 por processos de outro projeto. A repetição limpa passou 22/22.

## 1. Já funcional

| Capacidade | Rótulo |
|---|---|
| Conversa privada, grupo como conversa, Workspace único, delegação pelo Hub | REAL + simuladores (J00–J20) |
| Seleção de empresa no atendimento: vinculadas primeiro, "outra empresa autorizada", grupo mantém a empresa padrão, Hub sem `group.read` falha fechado | Postgres + navegador (J23) |
| Escrita só confirmada após o commit; panic depois de responder não vira sucesso | Postgres real |
| **A. OMNIRA → CRM:** consultar empresas, abrir/consultar/mudar status de chamado, **nota** no chamado (contrato oficial `POST …/timeline`), **follow-up com anexos** (`POST …/attachments` + `followupId`), reconciliação por `GET …/timeline`; resultado incerto nunca é repetido sozinho | **FIXTURE** (CRM falso) |
| **B. CRM → OMNIRA** (`/api/v1/external`): abrir conversa por telefone, templates, nota privada, leitura de grupos (só nomes), claim/release/transfer/finalize, lease, `If-Match`, `Idempotency-Key`, eventos, webhooks; aplicação externa editável com rotação de token | SIMULADO (Postgres, sem WAHA/Meta/CRM) — ver `docs/product/K3G-CRM-BIDIRECIONAL.md` |
| Padrões seguros: IA paga bloqueada sem teto global e preço; nó HTTP fechado por padrão; 2FA administrativo e console do Keycloak restrito | REAL em Keycloak descartável |
| Inbox legado do Hub: métrica e desligamento reversível por flag; nada removido | Postgres + código |

## 2. A validar em homologação (nós executamos quando houver o ambiente)

1. K3G CRM em `https://api-homol.k3gsolutions.com.br`: roteiros N1–N9 (nota) e A1–A12 + H0–H6 (follow-up, anexos, reconciliação) em `docs/ops/K3G-CRM-HOMOLOGATION.md`; poller de status só depois da seção "Poller em homologação".
2. Roteiro de grupo no WAHA real com guarda de destinatários (`docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`).
3. 2FA com `OMNIRA_AUTH_ADMIN_MFA=enforce` no Keycloak de homologação (operador da plataforma e app nativo ainda não logados de verdade).
4. Desligamento do inbox legado (`OMNIRA_HUB_LEGACY_INBOX_ENABLED=false`) com agentes próprios e do Hub.
5. Ensaio das migrations 218/219 com cópia representativa.

## 3. Depende de credencial, número ou participante

| # | Item | Para quê |
|---|---|---|
| 1 | Credencial **exclusiva de homologação** do CRM (chave de API opaca; entregue por arquivo seguro, nunca em chat, commit ou doc), empresa, contato e chamado de teste, com permissão de consulta, criação, atualização, **timeline** e **anexos** | homologação K3G CRM |
| 2 | Número WhatsApp de teste, grupo exclusivo e 2 participantes autorizados | roteiro WAHA |
| 3 | Keycloak de homologação (realm descartável) e e-mail de teste por papel | 2FA |
| 4 | Cópia representativa e protegida dos dados, com autorização escrita | ensaio 218/219 |
| 5 | Resultado dos comandos de leitura da seção 4 | produção |

## 4. Verificação em produção — SOMENTE LEITURA, executada pelo administrador (não executei nada em produção)

| # | Verificar | Como | Decide |
|---|---|---|---|
| 1 | Imagem WAHA instalada | `docker inspect <container-waha> --format '{{.Config.Image}} {{.Image}}'` | `gows-2026.8.2` é recusada pelo WhatsApp; trocar primeiro em homologação |
| 2 | Concessões afetadas e contratos `legacy_all` | `docker exec -i <postgres> psql -U <u> -d <db> -X -v ON_ERROR_STOP=1 < docs/ops/HUB-GRANTS-PROD-COUNT.sql` | grants a confirmar um a um |
| 3 | Tamanho de `messages` e tabelas travadas por 218/219 | `psql -X -f scripts/migration-lock-bench/prod-size-readonly.sql` | janela de manutenção (api e worker parados) |
| 4 | Backup e recuperação | `scripts/backup-restore-check.sh` + data do último backup do banco e da mídia | pré-condição de migration |
| 5 | `COMPOSE_FILE` e preflight | `scripts/production-preflight.sh` | pode subir ou não |
| 6 | DNS, TLS, NPM, Keycloak | `dig +short <host>`; `curl -sSI https://<host>/internal/health/live` (não pode responder no domínio público); `.well-known/openid-configuration` do realm | `docs/architecture/DEPLOYMENT-NGINX.md` §5.1 |
| 7 | Chave de criptografia publicada no histórico do Git | o preflight responde por SHA-256 | plano em `DEPLOYMENT-NGINX.md` §8; rotação só com ordem do dono |

## 5. Decisões administrativas pendentes (só as ainda não respondidas)

1. **Contrato divergente que o CRM recebeu em outubro:** o relatório diz `POST /messages {visibility:"private"}` e template `{name, language, components}`; o real é `POST /notes {text}` e template `{id, params}`. Escolher: (a) manter o contrato nativo e o CRM corrige o adaptador (recomendado; é o que o ADR-0053 decidiu), ou (b) aceitar alias no OMNIRA (cria segunda forma de enviar nota).
2. Número do Gateway de alertas: o mesmo do atendimento (alerta não sai se uma pessoa segura a conversa: `held_by_other`) ou número específico, por canal. Ao finalizar a conversa de alerta use `notify_protocol:false`.
3. `POST /external/conversations` reaproveita conversa sem a regra de visibilidade (fila fora da allowlist, contato interno, spam): decidir o código de recusa.
4. Tela de IA: definir teto global e preços dos modelos (sem isso a IA fica bloqueada); faixas privadas (`OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW`, `OMNIRA_CRM_PRIVATE_ALLOW`), limite por minuto do nó HTTP.
5. Autorizar `OMNIRA_AUTH_ADMIN_MFA=enforce` e a restrição do console do Keycloak em produção.
6. Grants sem `conversation.read` e contratos `legacy_all`/sem filas (lista sai do SQL da seção 4, linha 2).
7. Ligar o poller de status no LAB com conexão `k3g_crm` de homologação, depois da condição documentada.
8. Aceitar que arquivo achado na timeline só pelo nome (com id próprio do CRM) seja confirmado como "provável" (alterável em uma linha).
9. Destino de `service.request_external`/tabelas da 000153 sem uso; piloto do motor de roteamento; `COMPOSE_FILE` do host.

## 6. Itens a solicitar ao agente responsável pelo K3G CRM (`docs/ops/crm-handoff/PEDIDO-CRM-TIMELINE-ANEXOS-TOKEN.md`)

1. A chave de API opaca (Configurações → Tokens) autoriza `POST …/timeline` e `POST …/attachments`? Quais permissões ela precisa?
2. Idempotência ou referência externa para follow-up e anexo; como reconciliar um follow-up ambíguo.
3. Formato real de `GET …/timeline` (envelope da lista, `attachments[]`, paginação) — passo H0.
4. Semântica de `isPrivate` (visível ao cliente final? dispara notificação?).
5. Limites de anexo (tamanho, MIME, 10 arquivos), formato de `failures[]` e código HTTP de `followupId` inválido.
6. Webhook de saída de mudança de chamado (hoje não existe; o poller do OMNIRA consulta).
7. Adaptar a fachada `/api/support/chatwoot/*` ao contrato nativo (nota em `/notes`, template `{id, params}`, abrir conversa, grupos por endpoint em vez de heurística `@g.us`). Chatwoot **não** é desligado nesta etapa.

## 7. O que bloqueia a produção

- WhatsApp real e CRM real **não homologados**; 2FA não imposto; imagem WAHA de produção não verificada.
- Ensaio 218/219 com dados representativos pendente; backup/restauração de produção não provados por mim.
- Paridade bidirecional de grupos pela API externa (escrita) **ausente**.
- Ocorrências não explicadas da seção 0.
- Remoção definitiva do inbox legado: só após equivalência operacional e grants resolvidos.
