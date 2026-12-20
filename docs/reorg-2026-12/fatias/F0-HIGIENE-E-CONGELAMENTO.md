# F0 — Higiene do repositório e congelamento

**Status:** aprovada para construção
**Data:** 2026-12-20
**Base:** commit `ce9c8b0`
**Leia antes:** `AGENTS.md`, `CLAUDE.md`, `docs/reorg-2026-12/00-LEIA-PRIMEIRO.md`, `docs/delivery/DEFINITION-OF-DONE.md`

## 1. Objetivo

Limpar o que não deveria estar versionado e registrar formalmente as frentes congeladas, **sem mudar nenhum comportamento do sistema**. É uma fatia pequena, feita primeiro para validar o processo de trabalho.

## 2. Fora de escopo

- Remover código das frentes congeladas.
- Reescrever histórico do git (os binários continuam no histórico; `AGENTS.md` proíbe reescrita sem autorização).
- Ler, copiar ou alterar qualquer `.env`.
- Alterar arquivos `.go`, `.ts`, `.tsx`, migrações ou contratos.
- Renumerar ADRs.

## 3. Trabalho

### 3.1 Tirar do versionamento

| Item | Situação verificada | Ação |
|---|---|---|
| `omnira-api`, `omnira-worker` (raiz) | Binários ELF de 12,5 MB e 15,9 MB versionados. O `make build` já grava em `bin/` | `git rm --cached`; acrescentar `/omnira-api` e `/omnira-worker` ao `.gitignore` |
| `logs/web.log` | Versionado, embora `.gitignore` já tenha `logs/*.log` | `git rm --cached` |
| `Empresa`, `Ltda}` (raiz) | Dois arquivos de 21 bytes com o texto "invalid request body"; sobra de comando | `git rm` |

Antes de remover, confirmar por busca que nenhum script, Dockerfile, workflow ou Makefile referencia esses caminhos da raiz.

### 3.2 Arquivar documentos soltos da raiz

Mover com `git mv` para `docs/archive/2026-raiz/`:

`DEPLOY-NGINX.md`, `FRONTEND-COMPLETE.md`, `HANDOFF-PROMPT.txt`, `NGINX-FIX.md`, `PACKAGE-INDEX.md`, `R1.0-FINAL-STATUS.md`, `RELEASE-R1.0.md`, `START-FRONTEND.md`, `T39-DASHBOARD-STATUS.md`, `T40-ACCOUNTS-STATUS.md`, `VALIDATION-REPORT.txt`.

Ficam na raiz: `AGENTS.md`, `CHANGELOG.md`, `CLAUDE.md`, `CODEX.md`, `CONTEXT.md` e `START-HERE.md` (o `CLAUDE.md` manda lê-lo primeiro e não há `README.md`).

Para cada arquivo movido, buscar referências em todo o repositório (`.md`, `.yml`, `.sh`, `Makefile`, `Dockerfile*`) e corrigir o caminho. Já se sabe que `CLAUDE.md`, `CODEX.md`, `CHANGELOG.md` e documentos em `docs/release/` citam alguns deles.

Se um arquivo for usado por automação (CI, script de release), **não mover**: deixar na raiz e registrar no relatório do PR.

### 3.3 Referência quebrada no AGENTS.md

`AGENTS.md` manda ler `docs/AI_WORKFLOW.md`, que não existe. Não inventar o documento. Reportar ao dono no PR e perguntar se a referência deve apontar para `docs/delivery/AGENT-IMPLEMENTATION-PROTOCOL.md` ou ser removida.

### 3.4 ADRs

Sem renumerar. Em `docs/adr/README.md`, acrescentar uma nota curta:

- os números 0010 e 0059 têm dois ADRs cada (listar os quatro arquivos); a referência deve ser sempre pelo nome completo do arquivo;
- dali em diante o status usa um só vocabulário: `Proposto`, `Aceito`, `Substituído`.

### 3.5 Registro do congelamento

Criar `docs/FROZEN.md` com:

1. **Decisão:** em 2026-12-20 o dono congelou as frentes abaixo. Congelar significa não evoluir: sem funcionalidade nova, sem refatoração, só correção de quebra que impeça build ou teste. Descongelar exige ADR.
2. **Frentes e onde vivem:**

| Frente | Código | Rotas de tela |
|---|---|---|
| Comunidades operacionais | `internal/communities` | `/communities` |
| Organizador de grupos do Hub | parte de `internal/hub`, página `HubGroupOrganizerPage` | confirmar a rota |
| IA de grupos | `internal/groupai`, observador em `internal/groups` | — |
| Motor de atualização da plataforma | `internal/platformrelease`, `apps/update-agent`, `apps/updatectl`, `apps/releasectl` | `/plataforma` |
| API externa e CRM headless | `internal/external`, `apps/crm-sim` | `/settings/integrations/apps` |
| Mobile | ADR-0021, ADR-0022 | — |

Conferir cada linha no código e corrigir a tabela onde estiver imprecisa; ela foi montada por leitura estática.

3. **Flags das frentes congeladas** (tabela da seção 3.6).

Em `AGENTS.md`, acrescentar uma seção curta "Frentes congeladas" que aponta para `docs/FROZEN.md`.

### 3.6 Flags

Verificado no commit base:

| Flag | Onde é lida | Padrão no código |
|---|---|---|
| `OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED` | `config.go` | desligada |
| `OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED` | `config.go` | desligada |
| `OMNIRA_GROUP_ORGANIZER_ENABLED` | `config.go` | desligada |
| `OMNIRA_HUB_GROUP_AUTODISCOVERY_ENABLED` | `config.go` | desligada |
| `OMNIRA_PLATFORM_RELEASE_API_ENABLED` | `config.go` | desligada |
| `OMNIRA_HEADLESS_ENABLED` | `config.go` | desligada |
| `OMNIRA_HEADLESS_WRITE_ENABLED` | `config.go` | desligada |
| `OMNIRA_AUTH_MOBILE_ENABLED` | `config.go` | desligada |
| `OMNIRA_GROUP_AI_OBSERVER_ENABLED` | `apps/worker/cmd/omnira-worker/main.go`, direto do ambiente | desligada se ausente |
| `OMNIRA_GROUP_MEMORY_ENABLED` | fora de `config.go`; localizar | localizar |
| `OMNIRA_GROUP_PROPOSALS_ENABLED` | fora de `config.go`; localizar | localizar |
| `OMNIRA_GROUP_IMPORT_ENABLED` | fora de `config.go`; localizar | localizar |
| `OMNIRA_GROUP_MEDIA_ANALYSIS_ENABLED` | fora de `config.go`; localizar | localizar |
| `OMNIRA_GROUP_SLA_ALERT_ENABLED` | `internal/groups`; há também um interruptor por tela (`sla_alert_flag_http.go`) | localizar os dois |

Tarefas:

1. Completar as linhas "localizar" e registrar tudo em `docs/FROZEN.md`.
2. Confirmar que `.env.example` e os arquivos `docker-compose*.yml` não ligam nenhuma dessas flags por padrão. Se algum ligar, corrigir para desligado.
3. Para o alerta de SLA de grupo, documentar como o interruptor por tela se combina com a variável e como deixá-lo desligado.
4. Entregar ao dono, no PR, a lista de variáveis que ele deve conferir no `.env` de cada servidor de teste. O agente não abre esses arquivos.

### 3.7 Inventário de flags

Criar `docs/FLAGS.md` com as flags `OMNIRA_*_ENABLED` do repositório (52 no commit base): nome, onde é lida, padrão, frente a que pertence, e uma coluna "destino" vazia para o dono preencher (remover, tornar configuração por empresa, manter). É só inventário; nenhuma flag muda.

### 3.8 Documentos da reorganização

Garantir que `docs/reorg-2026-12/` e `.claude/agents/` entraram no commit e acrescentar em `docs/AI_HANDOFF.md` a entrada desta fatia.

## 4. Critérios de aceite

1. `git diff --stat main` não contém nenhum arquivo `.go`, `.ts`, `.tsx`, `.sql` nem contrato em `contracts/`.
2. `git ls-files` não lista `omnira-api`, `omnira-worker`, `logs/web.log`, `Empresa` nem `Ltda}`.
3. `make build` e `make test` passam como passavam na `main` (registrar o resultado antes e depois).
4. Os workflows de CI passam no PR.
5. Nenhuma referência quebrada aos arquivos movidos: a busca pelos nomes antigos só encontra `docs/archive/2026-raiz/` e o histórico do `CHANGELOG.md`.
6. `docs/FROZEN.md` existe, com as tabelas conferidas no código e sem nenhuma linha "localizar".
7. `docs/FLAGS.md` lista todas as flags `_ENABLED` encontradas por busca, com a contagem no topo.
8. `.env.example` e os arquivos compose não ligam flag de frente congelada.
9. O PR traz: lista do que foi removido, movido e não movido (com motivo), a pergunta sobre `docs/AI_WORKFLOW.md`, e a lista de variáveis para o dono conferir nos servidores.
10. `docs/AI_HANDOFF.md` atualizado.

## 5. Riscos

- **Arquivo movido usado por automação.** Mitigado pela busca de referências antes de mover e pela regra de não mover em caso de dúvida.
- **Frente congelada ligada em servidor de teste.** O agente não vê os `.env`; por isso a lista vai para o dono.
- **Tamanho do repositório não diminui.** Esperado: os binários ficam no histórico.
