# OMNIRA RC1 — entrega para homologação

Lista única do que depende do responsável pelo produto e do projeto K3G CRM. Decisões já respondidas **não** voltam aqui (ver `docs/AI_HANDOFF.md`). Nada neste documento autoriza deploy, merge na `main`, push, tag ou ação em produção.

Rótulos: **REAL** (componentes reais nesta máquina) · **SIMULADO** (WAHA, Meta, antivírus ou CRM simulados) · **FIXTURE** (servidor HTTP falso) · **NÃO EXECUTADO**. Evidência persistente em `/data/cafegpt/tmp/omnira-evidence/` e bundle da branch em `rc1-bundle/`; cada resultado é ligado ao commit testado.

## 0. Evidência de validação, por tipo (resultados reais nesta máquina; cada um ligado ao commit testado)

| Tipo | Resultado | Commit | Pasta (`/data/cafegpt/tmp/omnira-evidence/`) |
|---|---|---|---|
| **Código de produto** (Go: build, vet, migrations 207→233, integração Postgres/NATS) | `build/vet` PASS · migrations PASS · integração COMPLETA PASS (gate); regressão direcionada PASS em `platform/db`, `tenancy`, `hub`, `inbox`, `groups`, `tickets`, `servicectx`, `external`, `aiusage` | `58dab29e` (completo) · `c4b6f8f4` (direcionado) | `rc1-gate-58dab29e/`, `rc1-final-c4b6f8f4/` |
| **Código de produto** (web) | `tsc` PASS · Vitest completo 139 arquivos/1.514 testes PASS (gate) · Vitest direcionado 8 arquivos/173 testes PASS | `58dab29e` · `c4b6f8f4` | idem |
| **Jornadas com simuladores** (WAHA, CRM, antivírus SIMULADOS; Postgres, NATS, Keycloak, api, worker, Chromium reais) | J00–J20 e **J23: 22/22 PASS, J23 aprovada explicitamente** | `94c4ef4a` e `c4b6f8f4` (árvore limpa, `--ref`) | `rc1-final-94c4ef4a/`, `rc1-final-c4b6f8f4/` |
| **Instalação isolada por compose** (J22) | 41/41 PASS | `1fa85d77` | `rc1-gate-58dab29e/` |
| **Testes de harness** | a falha da J23 no gate completo foi do harness (cache de 60 s do diretório de grupos; corrigido em `1fa85d77`); a falha seguinte foi infraestrutura (Postgres descartável morreu, Docker sem faixas de rede, host com carga ~20 de outro projeto) | `1fa85d77` | idem |
| **FIXTURE** (CRM falso: nota, follow-up, anexos, reconciliação, poller) | PASS | `c4b6f8f4` | testes em `internal/tool`, `tickets`, `hub`, `inbox` |
| **Mocks** (Playwright com mocks) | PASS em `3d46badb`; NÃO reexecutado nesta rodada | `3d46badb` | `final-3d46badb/` |
| **Jornadas REAIS no dev** (WAHA real com número pessoal do dono; CRM REAL por credencial reaproveitada; executadas à mão pelo dono em `omnira.devops`, 2026-12-09, imagens de `b8229c95`) | PASS: login, receber texto/imagem/áudio, assumir, envio bloqueado pela allowlist com recusa clara (0 chamadas de envio ao WAHA), envio de texto e de **imagem** ao contato de teste com recibo ✓✓, **abrir chamado pelo OMNIRA** (ID externo 28677, `synced`). Falhas achadas e corrigidas em `3df8a092` (aviso de falha sob o horário, "na fila" com atendente, transcrição "para sempre", linha Meta desligada oferecida). **CRM real (produção, K3G Solutions, chamado de teste 28677, só privado):** conector exercitado com nota, nota repetida, anexo e `followupId` inválido (ver §6). **Não executado:** as mesmas ações PELA TELA do OMNIRA, MFA com pessoas, poller (4 chamados no banco do dev, 3 antigos de empresa não verificada), grupo | `b8229c95` (+ `3df8a092` depois) | `dev-devops/` |
| **Jornadas REAIS** (WAHA real em homologação, CRM de HOMOLOGAÇÃO, MFA com pessoas) | **NÃO EXECUTADAS** | — | — |

Ocorrências **não explicadas** (não classificar como resolvidas só porque não voltaram): 11 falhas intermediárias do Vitest (2026-12-08) e a falha da J22 dentro do harness com carga ~54 (`3d46badb`).
Código validado = commit final: entre `58dab29e` e `c4b6f8f4` mudaram o spec da J23, docs e as fatias integradas depois (reconciliação, erros da API externa, poller/mídia, ambiente de homologação), cada uma testada e coberta pela regressão direcionada de `c4b6f8f4`.
Varredura de segredos do histórico completo (1.414 commits, por regex): `rc1-final-94c4ef4a/history-secret-scan.txt` — só fixtures de teste; **não substitui** gitleaks/trufflehog antes de qualquer publicação.
Bundle da branch: `rc1-bundle/` (verificado: clone limpo + `git fetch` do bundle chega ao commit).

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

## 4. Verificação em produção — o que o administrador pode rodar (nada foi executado por mim em produção)

**Revisei o conteúdo dos scripts: o nome não garante somente leitura.**

| Script | O que realmente faz | Uso em produção |
|---|---|---|
| `scripts/backup-restore-check.sh` | CRIA e APAGA os bancos `omnira_bkp_src`/`omnira_bkp_restored` no cluster de `PG_CONTAINER`, roda todas as migrations, grava fixtures e valida dados **sintéticos** (não os backups reais); cria contêiner `omnira-bkp-fresh` e arquivos em `/tmp` | **NÃO rodar contra o Postgres de produção.** Só contra um Postgres descartável. Para provar o backup real: `scripts/homologation/restore-rehearsal.sh <dump>` (restaura o dump REAL num Postgres isolado `omnira-hml-restore`) |
| `scripts/backup-omnira-db.sh` | grava dump, **APAGA backups antigos pela retenção**, copia para disco externo e (opt-in) Google Drive via rclone | é rotina de backup, não verificação; não rodar "para conferir" |
| `scripts/production-preflight.sh --static` | só lê a configuração efetiva do compose; não conecta; não imprime valores | seguro |
| `scripts/production-preflight.sh` (padrão) e `--db` | `docker compose run --rm api/worker -check-config` e `api -check-db`: cria contêiner efêmero com o `.env` real; `--db` conecta ao banco com a credencial do app e recusa superusuário/BYPASSRLS | rodar só pelo administrador, quando o `.env` de produção puder ser usado; responde também se a chave publicada no Git está em uso |
| `docs/ops/HUB-GRANTS-PROD-COUNT.sql` | transação `READ ONLY`, só agregados | seguro (consulta autorizada anteriormente) |
| `scripts/migration-lock-bench/prod-size-readonly.sql` | `BEGIN READ ONLY`, estimativas do catálogo, `statement_timeout` local 15 s | seguro |

Itens a verificar (leitura): (1) imagem WAHA instalada: `docker inspect <container-waha> --format '{{.Config.Image}} {{.Image}}'` (`gows-2026.8.2` é recusada pelo WhatsApp); (2) concessões afetadas e `legacy_all`: o SQL acima; (3) tamanho de `messages` e tabelas das migrations 218/219: o SQL acima; (4) data e tamanho do último backup (banco e mídia) e restauração REAL em destino isolado pelo `restore-rehearsal.sh`; (5) `COMPOSE_FILE`: `production-preflight.sh --static`; (6) DNS/TLS/NPM/Keycloak: `dig +short <host>`, `curl -sSI https://<host>/internal/health/live` (não pode responder no domínio público), `.well-known/openid-configuration`; (7) chave de criptografia publicada no histórico: resposta do preflight completo; rotação só com ordem do dono (`DEPLOYMENT-NGINX.md` §8).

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

1. A chave de API opaca (Configurações → Tokens) autoriza `POST …/timeline` e `POST …/attachments`? Quais permissões ela precisa? **Respondido em 2026-12-09 (CRM de produção, empresa K3G Solutions, chamado de teste 28677 criado pelo OMNIRA, só escritas PRIVADAS, autorizadas pelo dono):** a chave opaca do dev autoriza `GET` do chamado e da timeline, `POST …/timeline` (HTTP **201**) e `POST …/attachments` (HTTP **201**). Evidência de formato em `dev-devops/crm-28677-*.txt`.
2. Idempotência ou referência externa para follow-up e anexo; como reconciliar um follow-up ambíguo. **Respondido (medido):** o CRM **ignora** o header `Idempotency-Key` e **não** deduplica por conteúdo (duas notas idênticas com a mesma chave viraram 2 eventos). Segue valendo o desenho do OMNIRA: registro de tentativa + reconciliação por leitura da timeline, sem reenvio automático.
3. Formato real de `GET …/timeline` — **parcialmente respondido em 2026-12-09** (leitura real do chamado 28647, oferecido pelo agente do CRM como ponte de leitura; só `GET`, formato em `dev-devops/crm-28647-shape.txt`): a chave opaca do dev autoriza `GET /api/support/tickets/{id}` e `GET …/timeline` (HTTP 200); envelope `{source, timeline:[…]}`; cada evento traz `id`, `eventId`, `type` (`ticket.created`, `ticket.status_changed`, `ITILFollowup`), `content`, `isPrivate`, `author*`, `date`, `dateMod`, `editable`, `edited`, `attachments[]`. O conector do OMNIRA já lê esse envelope. **Provado depois no 28677:** `POST …/timeline` → `{ok, event, followup:{id==eventId,…}, source}`; o follow-up privado aparece na timeline com `isPrivate=true`; `POST …/attachments` com `followupId` → `{ok, attached, failed, failures[], attachments:[{id,name,mime,size,url,file_url,eventId}]}`, `eventId` igual ao follow-up, `url` **relativa** (`/support/tickets/…`); na timeline o anexo traz `content_type, data_url, file_url, filename, id, mime, name, path, size, url` (`data_url` e `path` são o mesmo caminho relativo, não base64: resposta de 2,3 KB, sem risco para o limite de 4 MiB); `followupId` inexistente → HTTP 400 `{"error":"Evento da timeline não encontrado."}`. **Ainda sem prova:** paginação, limites de tamanho/MIME de anexo, semântica de notificação de `isPrivate=false`, resposta com `failures[]` não vazio, e o fluxo pelo app (tela) — só o conector foi exercitado contra o CRM real.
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
