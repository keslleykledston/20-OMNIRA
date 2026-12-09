# OMNIRA RC1 — entrega para homologação

Lista única do que depende do responsável pelo produto. Decisões já respondidas **não** voltam aqui (ver `docs/AI_HANDOFF.md`, "Decisões do dono"). Nada neste documento autoriza deploy, merge na `main`, push, tag ou ação em produção.

Rótulos de evidência: **REAL** (componentes reais, nesta máquina) · **SIMULADO** (WAHA, CRM K3G ou antivírus simulados) · **FIXTURE** (servidor HTTP falso) · **MOCK** (UI com mocks) · **NÃO EXECUTADO**. Resultados de execução ficam em `/data/cafegpt/tmp/omnira-evidence/` e são sempre ligados ao commit testado (ver `docs/AI_HANDOFF.md`, "Retomada").

## 1. O que já funciona (para os agentes da K3G usarem em homologação)

| Capacidade | Estado | Prova |
|---|---|---|
| Conversa privada, grupo como conversa, Workspace único com várias operações, delegação pelo Hub | funcional | jornadas J00–J21 (REAL + WAHA/CRM/antivírus **SIMULADOS**) |
| Seleção da empresa cliente no atendimento (contato, grupo, interno, Hub, demandas) | funcional | Postgres real + jornada J23 de navegador (ver `PRODUCT-RECOVERY.md`) |
| Abrir, consultar e mudar status de chamado no K3G CRM; nota no chamado | funcional contra CRM **FIXTURE/SIMULADO** | J09/J10/J16; testes do conector |
| Instalação isolada (compose, migrations, papel `omnira_app`, seed, web, cabeçalhos) | funcional | J22 41/41 (imagem WAHA `gows-2026.11.1`) |
| Resposta de escrita só depois do commit confirmado | corrigido | teste Postgres real, vermelho no código antigo |
| Inbox legado do Hub: métrica de uso e desligamento reversível | pronto, **nada removido** | `docs/product/W5-W6-PARITY.md` |
| IA bloqueada sem orçamento e preço; nó HTTP bloqueia destinos privados | seguro por padrão | ver tabela da fatia de padrões seguros em `docs/ops/K3G-CRM-HOMOLOGATION.md` e `PRODUCT-RECOVERY.md` |

## 2. O que será validado em homologação (nós executamos, com o ambiente abaixo)

1. Roteiro de grupo no WAHA real (`docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`, `scripts/waha-homologation/`), com o guarda `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST`. Nenhuma mensagem a cliente real.
2. K3G CRM em **homologação** (`https://api-homol.k3gsolutions.com.br`): abrir, consultar, mudar status, nota, reconciliação, indisponibilidade, idempotência (`docs/ops/K3G-CRM-HOMOLOGATION.md`). O poller de status só liga depois do critério da seção "Poller em homologação".
3. 2FA administrativo (`OMNIRA_AUTH_ADMIN_MFA=enforce`) e console do Keycloak restrito, em Keycloak de homologação (`docs/ops/KEYCLOAK-2FA.md`).
4. Desligamento do inbox legado (`OMNIRA_HUB_LEGACY_INBOX_ENABLED=false`) com agentes próprios e agentes Hub, olhando a métrica `omnira_hub_legacy_inbox_requests_total`.
5. Ensaio das migrations 218/219 com cópia representativa (seção 5).

## 3. Precisa de credencial, número ou participante (bloqueia a homologação real)

| # | Item | Para quê |
|---|---|---|
| 1 | Número WhatsApp **de teste**, grupo **exclusivo** e 2 participantes autorizados | roteiro WAHA (pedido único detalhado no documento do roteiro) |
| 2 | Token de **escopo mínimo** do CRM de homologação (ler empresas, ler/criar chamados, mudar status, escrever nota) + empresa, contato e chamado de teste | homologação K3G CRM |
| 3 | Keycloak de homologação (realm descartável) e um e-mail de teste por papel (admin de plataforma, admin de organização, agente) | 2FA |
| 4 | Backup/cópia **representativa e protegida** dos dados, com autorização escrita | ensaio das migrations 218/219 |
| 5 | Imagem WAHA instalada em produção (resultado do comando da seção 4) | risco `Client outdated (405)` |

## 4. Verificação em produção — SOMENTE LEITURA, executada pelo administrador

Eu não executo nada em produção. A única autorização de produção concedida é a consulta de leitura do ponto 5 da mensagem original; estes itens são comandos para o administrador rodar e colar o resultado. Nenhum exporta nome, telefone, mensagem, documento ou credencial.

| # | Verificar | Como (somente leitura) | Decide |
|---|---|---|---|
| 1 | Imagem WAHA instalada | `docker inspect <container-waha> --format '{{.Config.Image}} {{.Image}}'` | se for `gows-2026.8.2`, trocar para `gows-2026.11.1` em homologação primeiro |
| 2 | Concessões afetadas e contratos `legacy_all` | `docker exec -i <postgres> psql -U <u> -d <db> -X -v ON_ERROR_STOP=1 < docs/ops/HUB-GRANTS-PROD-COUNT.sql` (transação READ ONLY, só agregados) | quais grants exigem confirmação administrativa |
| 3 | Tamanho da tabela `messages` e das tabelas travadas por 218/219 | `psql -X -f scripts/migration-lock-bench/prod-size-readonly.sql` (READ ONLY, estimativas do catálogo) | janela de manutenção |
| 4 | Backup e recuperação | `scripts/backup-restore-check.sh` (prova sem risco, em banco descartável) e data do último backup do banco e da mídia | pré-condição de qualquer migration |
| 5 | `COMPOSE_FILE` e preflight | no host: `scripts/production-preflight.sh` (estático e completo; recusa senha padrão, chave previsível, chave publicada no Git, falta de `COMPOSE_FILE`, rota do Keycloak, volume de mídia, perfil `edge`) | pode subir ou não |
| 6 | DNS, TLS, NPM, Keycloak | `dig +short <host>`; `curl -sSI https://<host>/internal/health/live`; confirmar que `/internal/*` **não** responde pelo domínio público; `curl -sSI https://<auth-host>/realms/<realm>/.well-known/openid-configuration` | `docs/architecture/DEPLOYMENT-NGINX.md` §5.1 |
| 7 | Chave de criptografia publicada no histórico | o preflight da linha 5 responde pelo SHA-256, sem expor a chave | plano em `DEPLOYMENT-NGINX.md` §8 (rotação só com ordem do dono) |

**Rotação de credenciais anteriormente expostas:** (a) `OMNIRA_CREDENTIALS_KEY` publicada no histórico do Git (plano offline em `DEPLOYMENT-NGINX.md` §8, ferramenta de recriptografia ainda a escrever); (b) senha de demonstração e demais itens citados em `docs/AI_HANDOFF.md`. Não executo rotação sem ordem.

## 5. Ensaio de migrations 218/219

Feito até aqui: medição em Postgres real com serviços parados (`scripts/migration-lock-bench/RUNBOOK`), que recomenda **janela de manutenção com api e worker parados** (deadlock reproduzido com os serviços de pé). Falta o ensaio com cópia **representativa**: restaurar o backup protegido num PostgreSQL isolado (`omnira-homolog`, nunca o banco de produção), rodar o migrador, medir bloqueio e tempo e registrar o resultado. Depende do item 4 da seção 3.

## 6. Decisões administrativas pendentes (só as que ainda não foram respondidas)

1. Grants sem `conversation.read` e contratos `legacy_all`/sem filas: confirmar um a um na tela de Acessos (lista objetiva vem do SQL da seção 4, linha 2). Nada é ampliado automaticamente.
2. Faixas privadas liberadas por empresa (`OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW`, `OMNIRA_CRM_PRIVATE_ALLOW`), limite por minuto do nó HTTP, teto global de IA e preços de modelos (a IA fica bloqueada até haver teto e preço).
3. Autorizar `OMNIRA_AUTH_ADMIN_MFA=enforce` e a restrição do console do Keycloak em produção (validados antes em homologação).
4. Destino de `service.request_external` e das tabelas da migration 000153 sem uso.
5. Piloto de roteamento (motor novo; o round-robin antigo foi removido).

## 7. O que bloqueia a produção (independente de homologação)

- WAHA/WhatsApp real **NÃO homologado**; CRM real **NÃO homologado**; 2FA não imposto em produção.
- Imagem WAHA de produção não verificada.
- Ensaio 218/219 com dados representativos pendente; backup e restauração de produção não provados por mim.
- Falha da J22 dentro do harness e 11 falhas intermediárias do Vitest: **ocorrências não explicadas**, sem causa comprovada.
- Remoção definitiva do inbox legado: só depois da equivalência operacional e das concessões resolvidas.
