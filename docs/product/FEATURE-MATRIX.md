# Matriz de funcionalidades e revisão final

Revisão da árvore `refactor/omnira-product-simplification`, HEAD inicial `5c750d3a`; evidência local e gates desta sessão. Fonte é código/docs/testes citados. **IMPLEMENTED** significa código presente; não implica implantação nem validação ponta a ponta. Resultados de testes usam os estados `UNIT`, `POSTGRES`, `HTTP` e `E2E VERIFIED` apenas para o nível executado. Simuladores estão identificados como simulados. Pesquisa pública consultada em 2026-12-08; páginas de fornecedor não substituem teste ou contrato.

## Funcionalidades e estado

| Área | Estado comprovável nesta árvore | Evidência e limite | Prioridade |
|---|---|---|---|
| Conversas privadas | IMPLEMENTED; UNIT; POSTGRES; HTTP. E2E VERIFIED apenas com provedores simulados. | `internal/inbox/adapters/`; `internal/channels/adapters/waha/`; jornadas J01–J02 em `docs/product/PRODUCT-RECOVERY.md` §8 usam WAHA falso. Canal real não executado nesta retomada. | P0 |
| Conversas de grupo | IMPLEMENTED; POSTGRES; HTTP; E2E VERIFIED com WAHA simulado. | Migrations 211–222 (e 224); `docs/adr/0062-groups-in-the-attendance-core.md`; J03–J05/J13–J14. J22 bloqueada: imagem WAHA fixada recusada pelo WhatsApp (`Client outdated (405)`), conforme handoff; homologação real pendente. | P0 |
| WhatsApp Oficial (Meta) / WAHA | IMPLEMENTED; UNIT. HTTP externo simulado. Real: NÃO EXECUTADO. | Adaptadores `internal/channels/meta/` e `internal/channels/adapters/waha/`; testes desses pacotes existem. `docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md` não foi executado. Não alegar equivalência de recursos entre Meta e WAHA. | P0 |
| Workspace único e operações próprias/delegadas | IMPLEMENTED atrás de flags; UNIT; POSTGRES; HTTP; E2E VERIFIED por Playwright mock. | `web/src/pages/ConversationsEntry.tsx`, `web/src/lib/workspaceAggregate.ts`; `internal/hub/adapters/workspace_aggregate_integration_test.go`, `legacy_transition_integration_test.go`; `web/e2e/workspace-ops.mock.spec.ts`. `docs/product/W5-W6-PARITY.md`: Hub legado ainda atende concessões sem `conversation.read`; contagem em produção NÃO EXECUTADA. | P0 |
| Empresas, contatos e contexto multiempresa | IMPLEMENTED; POSTGRES; UNIT; E2E parcial. | `internal/accounts/`, `internal/contacts/`; `web/src/pages/Accounts.tsx`, `ContactsPage.tsx`; J06 liga contato a duas empresas, mas seleção da empresa no atendimento ainda falta (classe 3 em `PRODUCT-RECOVERY.md` §8). | P0 |
| Chamados e demandas | IMPLEMENTED; POSTGRES; HTTP; E2E VERIFIED contra CRM K3G simulado. | `internal/tool/connectors/k3g_ticketing.go`, `internal/servicectx/`; `internal/hub/adapters/k3g_crm_integration_test.go`; J10–J14. O caminho de pedir OS ao ERP foi aposentado em `270d53f5`; abertura de chamado CRM fica no fluxo Tickets. A leitura/vínculo de registro externo existente continua opcional: sem gateway configurado, responde `503 not_configured` (`internal/servicectx/adapters/wiring.go:19-21`). Chamado real K3G não homologado. | P0 |
| K3G CRM | IMPLEMENTED; HTTP VERIFIED com servidor falso; integração real NÃO EXECUTADA. | `internal/tool/connectors/k3gcrm.go`, `k3g_ticketing.go`, `docs/architecture/K3G-CRM-INTEGRATION.md`, `docs/ops/K3G-CRM-HOMOLOGATION.md`. Correspondência de contrato anotada em 2026-09-20; credencial/empresa/chamado de teste e homologação ainda dependem do dono. | P0 |
| Flow Builder e nó HTTP | IMPLEMENTED; UNIT; HTTP local. Não exercitado contra destino privado/ERP real. | `internal/flows/application/http_node_test.go`, `internal/flows/adapters/http_node_integration_test.go`, `http_destinations.go`; migration 229. Nó permanece atrás de flag e usa destinos cadastrados/admin; allowlist privada e limite do nó aguardam decisão do dono. | P1 |
| Inteligência/IA e teto de custo | IMPLEMENTED; UNIT; configuração de teto; uso real NÃO EXECUTADO. | `internal/intelligence/application/ai_budget.go` e testes; migration 228; `docs/product/AUDIT-CRM-AUTOMATION-INSTALL-API.md`. IA ficou desligada nas jornadas; teto global/preços de modelo ainda aguardam dono. | P1 |
| Auth, 2FA e onboarding | IMPLEMENTED; UNIT; POSTGRES em testes isolados; 2FA de produção NÃO EXECUTADO. | `internal/platform/authn/oidc_admin_mfa.go`, `internal/tenancy/adapters/keycloak_mfa.go`, migration 227; `internal/dashboard/adapters/readiness.go`; `web/e2e/onboarding-audit.mock.spec.ts`. `OMNIRA_AUTH_ADMIN_MFA=enforce` e restrição pública do console Keycloak aguardam autorização. | P0 |
| Instalação/atualização | IMPLEMENTED; clean-room registrado como executado anteriormente; gate nesta retomada BLOCKED. | `docker-compose.yml`, `scripts/production-preflight.sh`, `docs/architecture/DEPLOYMENT-NGINX.md`; handoff registra clean-room de produção isolada como PASS anterior, sem execução nesta sessão. Update Manager/assinatura/registry segue BLOCKED_EXTERNAL; deploy não autorizado nem executado. | P0 |
| Observabilidade | IMPLEMENTED; testes existentes; gate global NÃO EXECUTADO nesta sessão. | `internal/platform/observability/`, `/healthz`, `/metrics` registrados em `internal/platform/httpserver/server.go`; erros/reconciliação documentados em `docs/ops/TICKET-RECONCILIATION.md`. Sem validação de ambiente real nesta retomada. | P0 |

### Resultado real dos gates (árvore `3d46badb`, executados pelo orquestrador; logs em `/data/cafegpt/tmp/omnira-evidence/final-3d46badb/`)

| Verificação | Resultado | Natureza |
|---|---|---|
| Go build + vet de todo o código | PASS | execução real |
| Integração Go/Postgres/NATS (49 pacotes) | PASS | Postgres/NATS reais descartáveis |
| Migrations 207→233 na linhagem do Copilot, antes da integração; na árvore integrada 207→241 (ver CP.01 em `docs/AI_HANDOFF.md`) | PASS (207→233 antes; 210→239 integrada) | Postgres real |
| `tsc` | PASS | execução real |
| Vitest (137 arquivos, 1.478 testes) | PASS | fixtures/mocks de UI |
| Playwright mock (61 testes) | PASS | **mocks de UI**, não é integração |
| Jornadas J00–J21 (22) | PASS | stack real (API, worker, Keycloak, Postgres, NATS, navegador) com **WAHA, CRM K3G e antivírus simulados** |
| J22, instalação isolada (compose) | **PASS sozinha, 41/41**; 1 falha dentro do harness sob load ~54, log perdido, causa **não provada** | stack compose real, WAHA real (sem sessão WhatsApp real emparelhada) |

- **Homologado externamente:** nada. WAHA/WhatsApp real, K3G CRM real, 2FA em Keycloak de produção, DNS/TLS/NPM: **NÃO EXECUTADO**.
- **Instabilidades:** `TestEnsure_MaxBytesDiscardNew_RejectsThenRecoversAfterExpiry` (jobsstream) falhou uma vez sob carga e passa sozinho (passou no gate final); 11 falhas intermediárias do Vitest (2026-12-08) não reproduzidas, causa não isolada.
- **Análise estática (Codex, sem executar nada):** seções "Revisão estática final" abaixo; não são resultado de teste.
- Playwright "real" (`e2e-real`, `e2e-oidc`) e `scripts/e2e-inbox.sh`: não executados (o último usa NATS ao vivo e é proibido).

## Benchmark público documentado

Consulta em 2026-12-08. Comparação limitada ao que as próprias documentações públicas dizem. “Não verificado” significa que a documentação consultada não sustentou a afirmação; não prova ausência do recurso.

| Produto | O que a fonte oficial sustenta | Grupos WhatsApp / BPO multiempresa |
|---|---|---|
| Chatwoot | Inbox por canal, vários inboxes, atribuição, respostas e modelos de WhatsApp Cloud API: [inboxes e canais](https://www.chatwoot.com/hc/user-guide/articles/1677492191-adding-inboxes) e [WhatsApp](https://www.chatwoot.com/hc/user-guide/articles/1677832735-how-to-setup-a-whats_app-channel), consulta em 2026-12-08. | Não verificado nas páginas consultadas. |
| Zendesk | Canal WhatsApp no Agent Workspace: [configuração](https://support.zendesk.com/hc/en-us/articles/4408842821786-Adding-WhatsApp-channels-to-the-Agent-Workspace), atualizado em 2026-09-29. A própria página afirma que mensagens de grupos WhatsApp não são suportadas pelo canal Zendesk. | Grupo: não suportado segundo a fonte. BPO multiempresa: não verificado. |
| Freshdesk Omni | Inbox unificada com Email, Web Chat, WhatsApp, Facebook e Instagram, tickets, regras e SLA: [guia oficial](https://support.freshdesk.com/support/solutions/articles/50000011785-getting-started-with-freshdesk-omni), atualizado em 2026-07-29. | Não verificado nas páginas consultadas. |
| Intercom | WhatsApp de entrada/saída na Inbox, modelos e canais sociais: [WhatsApp](https://www.intercom.com/help/en/articles/9881312-using-whatsapp-as-a-channel) e [canais](https://www.intercom.com/help/en/articles/9955432-channels-explained), consultados em 2026-12-08. | Não verificado nas páginas consultadas. |
| Respond.io | Inbox reúne conversas por canal e lista Standard/Team/Custom inbox: [guia da Inbox](https://respond.io/help/inbox/getting-started-with-inbox) e [conectar canais](https://respond.io/help/quick-start/connecting-channels), consultados em 2026-12-08. | Não verificado nas páginas consultadas. |
| Blip | Documentação descreve aplicações conversacionais distribuídas em canais como WhatsApp, SMS, Email e Blip Chat: [documentação](https://docs.blip.ai/), consultada em 2026-12-08. | Não verificado nas páginas consultadas. |

**Leitura para a K3G:** não há base pública suficiente para declarar vantagem geral do OMNIRA em omnichannel. Há base específica para registrar que Zendesk documenta ausência de mensagens em grupo na integração WhatsApp. Para os outros produtos, cobertura de grupo, operação BPO num Workspace, contato multiempresa, segurança, preço e qualidade não foram comparados por documentação que sustente a conclusão. A Groups API oficial da Meta existe, mas elegibilidade e limites não demonstram equivalência operacional aos grupos ISP da K3G; conferir [overview oficial da plataforma](https://developers.facebook.com/documentation/business-messaging/whatsapp/overview).

## Revisão estática final — item 16

Escopo executado: leitura estática de `internal/**` Go excluindo testes, `internal/platform/httpserver/server.go`, seis contratos OpenAPI, consumidores web, permissões, migrations 000150/000153/000229/000230–000233, `go.mod`, `web/package.json`, rotas/menu e os documentos pedidos. Nenhum teste, Docker, rede ou instalação foi executado nesta rodada. Os números abaixo contam padrões literais encontrados, não cobrem rotas montadas dinamicamente.

### 1. Rotas, contratos e consumidores

- Inventário por padrão literal: **229 chamadas `Handle`/`HandleFunc`**, **224 padrões distintos**; **391** menções brutas aparecem incluindo testes, que foram excluídos. O padrão de montagem de módulos dinâmicos aparece, por exemplo, em `internal/platform/httpserver/server.go:518` (`rt.pattern`); há também bases concatenadas no registro de topics/canais. Portanto, o número de padrões literais não é o total definitivo de rotas em runtime.
- Famílias registradas: `/healthz`, `/metrics`, `/internal/health/*`; `/api/v1/auth/*`, `/me/*`, `/tenants/{tenant_id}/*`, `/hubs/{hub_id}/*`, `/platform/*`, `/external/*`; `/webhooks/v1/*`. Principais grupos do Hub no servidor: inbox `server.go:577-591`, acesso/pools `602-622`, grupos `628-641`, empresas `651-654`; plataforma/Update Manager `669-683`; Headless externo `700-710`; Workspace inbox `859-867`; chamadas/tickets `930-975`.
- Os seis contratos contêm **408 operações** ao extrair path + método e aplicar `servers: /api/v1`. Uma comparação sintática simples deixa rotas sem par exato e operações sem literal correspondente, mas não é prova de drift: paths compostos e registradores de família causam falsos positivos. O teste existente `internal/platform/httpserver/contract_test.go:109-162` faz direção contrato→rota e examina explicitamente inbox/canais; `external_contract_test.go:112-134` cobre rotas ExternalApps/Headless em ambas as direções. Não executei esses testes.
- **Candidatas a conferir/contratar:** `GET /api/v1/tenants/{tenant_id}/dashboard/readiness` (`server.go:942`), `/agents/presence*` (`1084-1088`), `GET /ticket-reconciliation/create|status` (`933-934`) e `/api/v1/auth/health` (`274`). A ação de resolução `POST .../create/{attempt_id}/resolve` tem operação no contrato (`omnira-v1.yaml:684`), então não a marco como lacuna. Health interno `/internal/health/*` (`server.go:210-233`) é operacional; callbacks WAHA/Meta são server-to-server (`server.go:1481,1490-1491`). Não classificar lacunas como defeito até validar o contrato completo. `/external/*` é Headless documentada; `/api/v1/auth/mobile/*` e dispositivos destinam-se ao app móvel; `/platform/*` serve painel/Update Manager. São exclusões de “órfã web”, não endpoints a remover.
- Consumo web: **286 ocorrências textuais** de `fetch`, `apiFetch` e métodos de cliente em `web/src/lib`; a chamada muitas vezes usa construtores de URL e parâmetros, então não equivale a 286 operações distintas nem prova cobertura integral. Não há diretório `web/src/api` nesta árvore. As APIs externas, webhooks, mobile e internas são chamadas por consumidores não web ou infraestrutura.
- **Órfãs candidatas:** nenhuma rota de negócio foi confirmada como sem chamador web e sem consumidor externo documentado nesta varredura. As candidatas de contrato acima precisam de reconciliação; estado: **NÃO VERIFICADO** quanto à ausência de consumidor/contrato, sem recomendação de remoção.

### 2. UI, dados simulados e navegação

- Busca literal em `web/src` fora de testes não encontrou `TODO` acionável, “em breve”, `disabled={true}` permanente ou `onClick={() => {}}`; a única ocorrência `TODO` retornada está em comentário de `PlatformReleasesPage.tsx:946`. Isso não prova que todo fluxo visual funciona. Auditoria de cada botão/handler: **NÃO VERIFICADO**.
- Página com fixture explicitamente identificada: Relatórios (`web/src/lib/navItems.ts:14-31`). A rota permanece em `App.tsx:57`, mas a navegação a esconde fora de desenvolvimento e `web/src/__tests__/mockSurfaceContainment.test.tsx:9-35` exige tela indisponível sem os dados falsos. `TechnicianSelectModal.tsx:52` documenta fallback mock restrito a desenvolvimento. Não encontrei outra superfície comprovadamente expondo dado fixo fora de teste; inventário completo de mocks: **NÃO VERIFICADO**.
- Páginas de operação do `App.tsx:47-93` têm rota; menu é deliberadamente parcial conforme comentário de `web/src/lib/navItems.ts:3-10`. Não classificar rotas de login/convite/redirecionamento ou console admin como páginas sem menu. Cruzamento completo rota↔menu e condições de autorização: **NÃO VERIFICADO**.

### 3. APIs duplicadas ou sobrepostas

| Par/família | Canônico hoje | Legado/sobreposição e decisão |
|---|---|---|
| Hub inbox `/api/v1/hubs/{hub_id}/inbox*` (`server.go:580-591`) e Workspace `/api/v1/tenants/{tenant_id}/inbox/conversations*` (`859-867`, escrita `952-998`) | Workspace por operação, usando contexto do tenant | A UI ainda renderiza `HubInboxPage` sem `full_context` (`ConversationsEntry.tsx:26-29, 197-199, 243-252`); `GET /hubs/{h}/inbox` também fornece contagens. `docs/product/W5-W6-PARITY.md:95-120` registra caminhos removíveis e o que fica. Candidato à retirada: detalhe/escrita/stream do Hub depois da paridade e da contagem read-only de grants; não retirar nesta revisão. |
| Listagens: `/tenants/{t}/inbox/conversations`, `/hubs/{h}/inbox` e `/external/conversations` | Primeira é lista do Workspace; segunda é fallback legado; terceira é contrato headless do CRM | Há sobreposição de dados, mas audiência, capacidades e contexto diferentes. Não remover `/external/conversations` como duplicata web; está documentada para apps externos (`omnira-external-v1.yaml`, descrição inicial e paths). |
| `POST .../assign`, `POST .../route-queue`, transferência e motor automático | `internal/routing/engine` + `routing/application/assign.go:90-105,215-219` para distribuição; `assign` toma responsável e `route-queue` muda fila (`server.go:952-965`) | Operações distintas, apesar do vocabulário “roteamento”. `OMNIRA_ROUTING_ENGINE_*` foi removida segundo `docs/AI_HANDOFF.md:56`; não achei segundo serviço ativo equivalente. Nenhuma duplicata adicional confirmada; varredura de chamadas por fluxo: **NÃO VERIFICADO**. |

### 4. Divergências de permissões

- `web/src/lib/permissions.ts:19` rotula `conversation.claim` como “Assumir e responder conversas”, mas o backend separa assumir (`conversation.claim`) de enviar texto/anexos (`conversation.reply`): rotas `server.go:952, 973, 992-993` usam chaves distintas, middleware `internal/tenancy/adapters/serving.go:42-53,116-120` exige a chave declarada por rota e `internal/hub/adapters/delegated_writes.go:33-34` exige ambas condições para escrita delegada. O rótulo da matriz de permissões é semanticamente amplo demais; próximo passo: ajustar rótulo para “Assumir conversas” e representar `reply` se a tela o administra.
- `conversation.transfer` não está listado em `permissions.ts` (cai em “Outras” via `unlistedPermissions`, linhas 88-89); transferência tem chave própria em `server.go:964-965`. Isso é visível como chave crua, não bypass. `HubAccessPage.tsx:24, 265-267` descreve o modo combinado “Ler e responder” incluindo transferir, consistente com `PanelModeKeys` em `internal/hub/provisioning/service.go:475-485`, preset/handler `apps/hubctl/cmd/omnira-hubctl/main.go:44,73-83,358` e ADR-0062 `:400-403`.
- Migration 000229 distingue legado de modo do painel: `hub_legacy_serving_keys` usa read ou claim/read/reply/transfer (`migrations/000229_hub_grant_serving_backfill.up.sql:27-45`); `hub_panel_mode_keys` inclui também `contact.read` e `media.read` (`:47-55`). O backend de grant ainda exige dependências claim→read e reply→claim (`provisioning/service.go:787-810`). Não encontrei divergência entre esse backfill e os presets. Risco restante é a UI geral não nomear `reply`/`transfer` individualmente; semântica dos papéis customizados além dos testes existentes: **NÃO VERIFICADO**.
- `service.request_external` continua no catálogo/roles da migration 000150 e em policies de 000153, embora nenhum handler ativo o verifique (`service.go:26-27`; `migrations/000150_service_sessions.up.sql:21,29-31`; `000153_external_records.up.sql:166-168,197-201`). Ver achado de legado abaixo.

### 5. Legado, flags, tabelas e mocks

- Commit `270d53f5` removeu `OMNIRA_SERVICE_EXTERNAL_ORDERS_ENABLED`, rotas e use cases de criação de OS (`git show 270d53f5`; `internal/servicectx/adapters/wiring.go:19-29`). `service.request_external` não é permissão de runtime para essa ação desde então; criação de ticket CRM segue `ticket.create` no fluxo de Tickets, enquanto `service.link_external` é leitura/vínculo de registro existente.
- Migration 000153 preserva `external_records` e `service_external_links`, que seguem em uso no fluxo de link/refresh (`internal/servicectx/application/external.go:128-145,311-320`; `internal/servicectx/adapters/external_http.go:27-31`; `external_postgres.go:55-65,320-340`). `external_record_requests`/policies são resíduo do fluxo aposentado: a tabela conserva operação única `create_service_order` (`migrations/000153_external_records.up.sql:60-70`) e policies exigem a permissão antiga (`:166-168,197-201`), mas os use cases/rotas foram removidos em `270d53f5`. Não apagar tabela nem permissão sem migration revisada; próximo passo do Claude: confirmar zero dados e zero consumidores com leitura estática + consulta read-only autorizada; dono decide migration forward/retention e política de grants.
- Restaram também nomes de eventos de request aposentados em `ActionExternalRequested`/`EvExternalRequested` e `AllEventTypes()` (`internal/servicectx/application/external.go:13-22`, `domain/external.go:145-152`, `domain/envelope.go:70-77`), e no catálogo de eventos de webhook (`internal/external/adapters/webhook_admin_http.go:45`). São candidatos a legado; não provaram emissão ativa e podem ser necessários para histórico/assinaturas existentes. Próximo passo: Claude verifica produtores/consumidores e o dono decide compatibilidade antes de removê-los.
- Migrations da rodada conferidas no handoff: 226 permissões/acessos, 227 2FA de dispositivo, 228 custo de IA, 229 nó HTTP, 230 K3G CRM; 231–233 não usadas (`docs/AI_HANDOFF.md:62`). Nenhuma migration destrutiva proposta. A 000223 é reservada, não aplicada (`AI_HANDOFF.md:12-13`).
- Mocks de teste identificados e contidos incluem os provedores das jornadas em `PRODUCT-RECOVERY.md` §8 e a superfície Relatórios. Varredura estática não quantificou todos os fixtures nem provou ausência de outro fallback; restante: **NÃO VERIFICADO**.

### 6. Dependências

- `go.mod:5-20`: 14 dependências diretas; todas têm import em Go no escopo fonte/teste pesquisado. As entradas `// indirect` (`go.mod:22-52`) não foram marcadas como inúteis porque representam dependências transitivas de pgx, NATS, OTel, SQLite e outras. Nenhuma remoção recomendada; grafo completo de módulos: **NÃO VERIFICADO** sem `go mod why`/build, que não foi executado.
- `web/package.json:15-47`: 28 dependências diretas/de desenvolvimento. Busca de imports não encontrou suspeita de pacote de runtime sem uso. Os aparentes “sem import” (`@types/*`, `typescript`, ESLint e ferramentas CSS/DOM) são usados por tipos, scripts ou configs; a busca textual não fecha dependências carregadas por nome/configuração. Pacote comprovadamente inútil: **nenhum**; validação do grafo completo: **NÃO VERIFICADO**. Não removi dependências.

### 7. Inconsistências documentais

- **Gates:** `docs/AI_HANDOFF.md:12-13` registra 49/49 numa árvore anterior (`ab40a4cf`); `:57` relata 207→230 PASS após merges; já `:69-70` descreve a tentativa final bloqueada pelo Docker e gates web. São execuções/árvores diferentes, não devem ser colapsadas num único estado. A seção de gates acima separa a evidência fornecida para `ae2f9209` da tentativa bloqueada na árvore atual.
- **Contagem de migrations:** `PRODUCT-RECOVERY.md:182,184` registra execução histórica J22 com 212 migrations em árvore `4219b6e8`; não equivale ao gate sequencial 207→230 com 217 migrations da árvore `ae2f9209` (`AI_HANDOFF.md:57,62`). Para esta matriz, prevalece cada resultado com árvore e fonte explicitadas; instalação limpa atual nesta revisão permanece **NÃO EXECUTADA**.
- **OS externa:** a frase antiga desta matriz e qualquer descrição em ADR-0049/contrato que apresente criação de OS pelo Service Context como futura capacidade conflita com a aposentadoria em `270d53f5`. `contracts/openapi/service-context-v1.yaml:11-12` ainda lista `service.request_external` na descrição global, embora `:724-725` já diga que as rotas foram removidas. Corrigir contrato e descrições de permissão; manter explícito que leitura/vínculo de existente pode retornar 503 sem adapter.
- **ADR-0038/0040/0044/0061:** os estados históricos de implementação/gates referem fases e árvores diferentes; são evidência por fase, não estado de implantação geral (`ADR-0038:3`, `ADR-0040:3`, `ADR-0044:5`, `ADR-0062:4,24-30`). ADR-0040 ressalva `LIMITED_INTERNAL_PRODUCTION`/LAB no cabeçalho (`:3`). ADR-0062 atualiza o painel de Acessos para 000229 e os modos em `:400-403`. Nenhuma contradição nova de regra foi confirmada além das datas/escopos históricos e do rótulo de permissão acima; revisão linha a linha de todos os ADRs: **NÃO VERIFICADO**.
- `docs/AI_HANDOFF.md:72` foi atualizado para registrar que o item 16 está concluído em escopo estático e aponta os limites que permanecem **NÃO VERIFICADOS**; a matriz guarda os detalhes/evidências.

### Achados priorizados e próximo passo

#### P0 — operação diária/piloto K3G

1. **Seleção da Empresa cliente ainda falta no atendimento multiempresa.** J06 está classe 3 e falta a UI (`PRODUCT-RECOVERY.md:94,166`). Próximo passo: Claude fecha spec/UX com o dono e implementa seletor explícito antes de executar ações CRM, com revisão pelo dono.
2. **Canal real não homologado.** J22 foi recusada pelo WhatsApp com `Client outdated (405)` (`PRODUCT-RECOVERY.md:182-184,193`); jornadas usam WAHA simulado (`PRODUCT-RECOVERY.md:152,159-166`). Próximo passo: dono fornece janela e linha de teste; Claude executa roteiro de `docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md` e registra o resultado, sem usar produção.
3. **CRM K3G real não homologado.** Evidência J09–J10 usa servidor falso (`PRODUCT-RECOVERY.md:169-170,184`); a homologação depende de credencial/empresa/chamado de teste (`AI_HANDOFF.md:74`). Próximo passo: dono entrega credencial mínima e registro descartável; Claude roda homologação e reconcilia contrato.
4. **Inbox legado ainda cobre grants sem `conversation.read`/`full_context`.** `ConversationsEntry.tsx:26-29,197-199` mantém fallback; `W5-W6-PARITY.md:95-120` condiciona remoção a substituto e contagem somente leitura. Próximo passo: dono decide grants/tetos e autoriza contagem (`AI_HANDOFF.md:74`); Claude prepara equivalência e proposta de retirada, sem apagar rotas agora.
5. **Gate integrado atual incompleto nesta sandbox.** Integração/Postgres/migration/Go bloqueados por Docker na tentativa da retomada (`AI_HANDOFF.md:69-70`), apesar do resultado fornecido para `ae2f9209`. Próximo passo: Claude executa os gates da árvore final num host com Docker, sem confundir com o PASS histórico.

#### P1 — segurança operacional, contratos e integrações

1. **Contrato de Service Context mantém permissão aposentada** (`service-context-v1.yaml:11-12,724-725`; ver §5 acima). Próximo passo: Claude ajusta descrição OpenAPI e inventário de permission keys após revisão de escopo; migration para permission/tabela exige dono.
2. **Contrato de rotas do servidor parcial quanto a famílias dinâmicas e rotas novas** (`server.go:518,942,1083-1088`; extração atual em `contract_test.go:133-158`). Próximo passo: Claude amplia teste de drift para todos os registradores (inclusive composição por `rt.pattern`/base) e compara OpenAPI com consumidores web/headless; manter as candidatas acima como **NÃO VERIFICADAS** até o gate.
3. **Rótulo de `conversation.claim` mistura assumir com responder** (`permissions.ts:19`, `server.go:952,973,992-993`, `serving.go:42-53,116-120`). Próximo passo: Claude corrige o rótulo e exibe chaves `reply`/`transfer` de modo coerente sem alterar autorização.
4. **2FA administrativo, teto/preço IA e allowlist/limite do nó HTTP aguardam decisões do dono**, como documentado em `AI_HANDOFF.md:74`. Próximo passo: dono decide valores/flags; Claude valida configuração isoladamente antes de propor ativação.

#### P2 — expansão e limpeza controlada

1. **Resíduo de `external_record_requests` e `service.request_external`** após `270d53f5` (`000153_external_records.up.sql:60-70,166-168,197-201`; §5 acima). Próximo passo: Claude levanta dados/consumidores; dono aprova retenção ou migration forward. Não remover agora.
2. **Dependências e potenciais APIs auxiliares sem consumidor plenamente auditadas** (`go.mod:5-52`, `web/package.json:15-47`, §6 acima). Não há pacote comprovado sem uso nem rota comprovada órfã nesta leitura. Próximo passo: Claude roda análise de grafo/consumidores em ambiente de build e atualiza inventário.
3. **ERPs fora de K3G e Update Manager/publicação** ficam fora do piloto; próximo passo do dono é priorizar demanda/homologação própria (`AI_HANDOFF.md:56,62,74`). Nenhuma publicação ou mudança em produção nesta revisão.

### Itens não verificados

Sem prova estática conclusiva nesta revisão: lista completa de rotas runtime montadas dinamicamente; se alguma rota de negócio não tem consumidor externo; auditoria individual de todos os botões, acessos condicionais e páginas; ausência global de fixtures/mock fora de testes; grafo completo de dependências; grants e uso do Hub legado em produção; aplicação das decisões operacionais do dono; todos os detalhes/estados históricos dos ADRs. Não foram removidas rotas, permissões, tabelas, flags ou dependências.

## Copilot — consolidação (CP.01–CP.07)

Matriz completa de funcionalidades, autorização Tenant × Hub, medições de capacidade, procedimentos e GO/NO-GO: [COPILOT-HOMOLOGATION.md](COPILOT-HOMOLOGATION.md).
Resumo: 21 jornadas de navegador real contra backend real (WhatsApp/CRM/Gemini simulados) PASS no commit final; Gemini real e CRM real só por testes de integração de 2026-12-09; WhatsApp real **NÃO EXECUTADO**. Tudo desligado por padrão; nada implantado.

## Copilot — CP.09 (experiência de produto), 2026-12-10
| Item | Estado |
|---|---|
| Sidebar do Copiloto não modal (recolher/expandir/redimensionar; flutuante em linha estreita; gaveta no celular) | E2E VERIFIED (CJ19, CJ21, capturas 1280/1440/1920/390) — flags OFF em produção |
| Abas Contexto/Chamados/Copiloto, blocos estruturados do servidor, estados de falha em português | UNIT/POSTGRES/E2E VERIFIED (CJ06, CJ08–CJ13, CJ21) |
| Assumir pela lista unificada do Hub (claim) e escrita no CRM depois de assumir | POSTGRES + E2E VERIFIED (CJ24, CJ25) |
| Revogação por sinal do servidor (migration 243), 2 réplicas, operação externa em voo | E2E VERIFIED — 289/307 ms (1 réplica), 263/268 ms (réplica B); polling mantido como contingência |
| "Analisar com o Copiloto" (`focus_message_ids`) | E2E VERIFIED (CJ26); mídia real/áudio/vídeo em navegador NOT EXECUTED |
| Backup de mídia respeita legal hold (lista relida antes da poda) | UNIT (59/59) + POSTGRES VERIFIED; janela residual de ms documentada |
| Gemini real, CRM real, WhatsApp real | NOT EXECUTED (dependem do dono) |
Detalhe: [COPILOT-HOMOLOGATION.md](COPILOT-HOMOLOGATION.md) seção 14; provedor de IA: [COPILOT-GEMINI-PROVIDER.md](COPILOT-GEMINI-PROVIDER.md).
