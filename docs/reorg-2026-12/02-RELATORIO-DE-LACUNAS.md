# Relatório de lacunas: conceito × repositório

**Data:** 2026-12-20
**Base:** commit `ce9c8b0` (2026-12-07)
**Conceito de referência:** `01-CONCEITO-DE-PRODUTO.md`

## Como ler este relatório

Leitura estática de um clone raso. O sistema não foi executado, os testes não foram rodados e nenhum ambiente foi visto. Foram lidos por inteiro PRD, MVP, roadmap, métricas, ADR-0004, ADR-0036, a doc de provedores de IA, a auditoria de UX de 17/10, `AGENTS.md` e `CLAUDE.md`; no código, os arquivos centrais de IA, ferramentas e controle de conversa; o restante foi medido. "Não encontrei" significa que a busca não achou, não que seja impossível existir. A seção 9 lista o que ficou fora.

## 1. Resumo

1. **A fundação é boa e deve ficar.** Isolamento por empresa, controle de conversa versionado, gateway de ferramentas com aprovação humana e o copiloto de resposta já seguem as regras do conceito.
2. **O desvio é de escopo, não de qualidade.** O MVP declarava IA generativa, mobile, grupos e relatórios fora; o código hoje tem tudo isso e mais, enquanto um item obrigatório do MVP (faturas e 2ª via no IXC) não aparece no conector.
3. **O conceito novo contradiz o PRD.** "IA generativa autônoma atendendo" é não objetivo declarado e a IA está no fim do roadmap (R3.x). Adotar a recepção por IA exige reescrever essa parte do PRD, não só acrescentar.
4. **Faltam quatro peças para a IA de recepção existir:** uma porta de IA com conversa e ferramentas, provedor por papel, a IA como detentora da conversa e habilidades com alçadas.
5. **O frontend precisa de reagrupamento, não de reescrita.** A ADR-0036 proíbe reescrever e está certa; o caminho é trocar a navegação e reagrupar as telas existentes em cinco destinos.

## 2. Tamanho atual

| Medida | Valor |
|---|---|
| Go (com testes) | 262 mil linhas, 40 pacotes em `internal/`, 7 binários em `apps/` |
| Banco | migrações numeradas até 210; cerca de 171 tabelas (contagem por busca, aproximada) |
| API | 343 caminhos em 7 contratos OpenAPI |
| Configuração | 180 variáveis `OMNIRA_*`, das quais 52 são flags `_ENABLED` |
| Operação | 15 serviços no `docker-compose.yml` |
| Frontend | 36 páginas, cerca de 40 rotas, 281 arquivos `.tsx`, 60 mil linhas (21 mil de testes) |
| Documentação | 399 arquivos em `docs/`, 52 ADRs |

Maiores módulos de backend, em linhas de produção: `intelligence` 12,2 mil; `flows` 10,7 mil; `servicectx` 9,5 mil; `hub` 8,7 mil; `platformrelease` 6,9 mil; `external` 6,6 mil; `channels` 6,4 mil; `groupai` 5,2 mil.

### O que o MVP dizia e o que existe

| MVP (`docs/product/MVP.md`) | Repositório |
|---|---|
| Fora: IA generativa autônoma | `intelligence`, `groupai`, nós de IA nos fluxos, copiloto, memória de contato |
| Fora: mobile nativo | ADR-0021, ADR-0022, flag `OMNIRA_AUTH_MOBILE_ENABLED` |
| Fora: relatórios avançados, campanhas, marketplace | página de relatórios; API externa e aplicações de terceiros (`external`, ADR-0048 a 0053) |
| Não previsto | grupos e comunidades de WhatsApp, organizador de grupos do Hub, motor de atualização da plataforma (`platformrelease`, página de 1.051 linhas) |
| P0: IXC com faturas e 2ª via | conector `internal/tool/connectors/ixc.go` só tem localizar cliente e operações de chamado; não encontrei faturas nem 2ª via |

## 3. Conceito × repositório

| # | Decisão do conceito | O que existe | Veredito |
|---|---|---|---|
| 1 | IA recepciona por padrão; admin ou supervisor desliga | Recepção por fluxos de menu (`start`, `menu`, `handoff`); nós de IA só classificam, extraem e resumem. Não há agente conversacional | **Construir** |
| 2 | Passagem para humano com resumo | Resumo de conversa e de assunto (`summary_service.go`, `/ai/summary`). Falta gerar no momento da passagem, no formato quer / já foi feito / onde travou | **Adaptar** |
| 3 | Copiloto propõe texto ajustável | `copilot.go`: só rascunha, sem ferramentas, resposta validada, avisos calculados pelo sistema (promessa, valor, ação "já feita") | **Manter** |
| 4 | Ação só com confirmação humana | `tool_gateway.go`: lista fechada em código, leitura executa, escrita pedida pela IA fica `pending_approval`, roda com a permissão de quem pediu | **Manter e estender** |
| 5 | Copiloto técnico proativo | Não encontrei. Alertas de SLA (ADR-0057) e o observador de grupo (ADR-0055, 0056) são base aproveitável | **Construir** |
| 6 | Gemini para o cliente, Claude para a parte técnica | Porta `TextGenerator` única (instruções + entrada → texto), provedor global por variável de ambiente, adaptadores OpenAI e Gemini. Sem Anthropic, sem chamada de ferramenta na porta. Já existe `ModelRouter` com rota por tarefa | **Adaptar** |
| 7 | IA segura a conversa até resolver ou passar | `conversationcontrol` tem `tenant_user`, `hub_user` e `crm_application`. Versão, histórico e tomada pelo supervisor já funcionam; falta um tipo para a IA | **Adaptar** |
| 8 | Habilidades e alçadas por empresa | Não encontrei conceito equivalente | **Construir** |
| 9 | Degraus Ensaio → Sombra → Assistido → Autônomo | Não existe. Há simulador de fluxos (`flows/application/simulator.go`) e fixtures de avaliação do resumidor | **Construir**, reaproveitando |
| 10 | Ações de ERP na conversa | Dois sistemas de ferramentas: `internal/tool` (por empresa, tipos `http`, `webhook`, `script`, `sql`) e o gateway fechado do copiloto, que hoje só tem ferramentas internas | **Unificar** |
| 11 | Hub sem mistura de empresas | Forte no servidor: RLS, contexto efetivo, ADR-0036, 0037, 0040, 0042. A conferência do texto antes do envio não encontrei | **Manter**; construir a conferência |
| 12 | Alertas com reconhecer | Alertas de SLA em tempo real existem. O ciclo aberto → reconhecido não foi verificado | **Verificar** |
| 13 | WhatsApp oficial + WAHA | Os dois adaptadores existem | **Manter**; atualizar a ADR-0004, ainda "Proposed" |

### Dois pontos de atenção no código

- **`internal/tool` aceita ferramentas dos tipos `script` e `sql` cadastradas por empresa.** Hoje as duas execuções retornam "not yet implemented", então não há risco ativo, mas o modelo de dados convida a implementar. O gateway do copiloto faz o oposto (lista fechada, não roda script nem SQL). Recomendação: remover os dois tipos e manter um único caminho.
- **O "handoff" de `intelligence` é o convite privado de assunto de grupo, não a passagem IA → humano.** O nome vai confundir quando a passagem da recepção entrar; vale renomear um dos dois.

## 4. O que simplificar

O dono aprovou o congelamento em 2026-12-20. Nada está em produção. Congelar significa parar de evoluir, não remover.

| Frente | Decisão | Por quê |
|---|---|---|
| Comunidades, organizador de grupos, IA de grupos | Congelar | Não fazem parte do atendimento ao cliente final, que é o núcleo |
| Motor de atualização da plataforma | Congelar | 6,9 mil linhas e a maior página do frontend para um problema de operação |
| API externa e CRM headless | Congelar na versão atual | Cada mudança no núcleo paga o custo de manter o contrato |
| Mobile | Adiar | O MVP já dizia isso |
| 52 flags | Inventariar; dar destino a cada uma | Flag sem prazo vira ramificação eterna do código |
| 15 serviços no compose | Revisar um a um o que é indispensável | Para um time pequeno, cada serviço é um plantão a mais |

As 14 flags das frentes congeladas e o padrão de cada uma estão em `fatias/F0-HIGIENE-E-CONGELAMENTO.md`. As que são lidas em `config.go` já nascem desligadas; cinco são lidas fora dele e precisam ser localizadas na fatia 0.

### Higiene do repositório

- Dois binários versionados na raiz: `omnira-api` (12,5 MB) e `omnira-worker` (15,9 MB), além de `logs/web.log`.
- Arquivos `Empresa` e `Ltda}` na raiz, sobra de um comando.
- Onze arquivos de status ou instrução pontual soltos na raiz, que pertencem a `docs/` ou ao histórico.
- ADRs com número repetido (dois 0010, dois 0059) e status em dois idiomas.
- `AGENTS.md` manda ler `docs/AI_WORKFLOW.md`, que não existe.

## 5. Frontend

A auditoria de 17/10 (`docs/ux/UX-AUDIT-2026-10-17.md`) já aponta os sintomas: barra lateral com 14 itens em lista única, vocabulário solto ("Atendimento" é a tela de setores), painel de detalhes "corredor" com ícones sem rótulo, mensagens do bot rotuladas como "Equipe" e 93 usos de texto de 10 ou 11 px. Somam-se rotas em dois idiomas (`/groups` e `/grupos`, `/acessos`, `/instancias`, `/plataforma`) e cinco arquivos para a mesma tarefa de conversar (`InboxPage`, `InboxWorkspace`, `ConversationsEntry`, `ConversationPage`, `HubInboxPage`).

A ADR-0036 manda preservar, estender e só então refatorar. O plano respeita isso: muda a casca e o agrupamento, tela a tela, atrás de flag.

| Destino novo | Telas atuais que entram |
|---|---|
| **Atender** | `ConversationsEntry`, `InboxWorkspace`, `InboxPage`, `ConversationPage`, `HubInboxPage`, `Tickets` (como visão da fila) |
| **Clientes** | `ContactsPage`, `ContactDetailPage`, `Accounts`, `GroupsPage`, `CommunitiesPage` |
| **Atendentes IA** | novo (recepção, copiloto, Ensaio); `FlowsPage` e `FlowEditorPage` em segundo plano |
| **Operação** | `SupervisorDashboard`, `Dashboard`, `Reports`, `TicketReconciliationPage`, alertas |
| **Ajustes** | `ChannelsPage`, `WahaWizardPage`, `ExternalAppsPage`, `PeoplePage`, `RolesPermissionsPage`, as quatro de `Attendance*`, `SettingsPage`, `HubAccessPage`, `HubManagedPage`, `HubGroupOrganizerPage`, `PlatformReleasesPage` |

Dentro de **Atender**, as três correções de maior efeito são: fila do que precisa de uma pessoa no lugar da lista única, resumo da passagem no topo da conversa e ficha em coluna única ordenada pelo motivo, no lugar do painel de ícones. A linguagem visual está em `03-LINGUAGEM-VISUAL.md`.

## 6. ADRs a escrever ou revisar

| ADR | Decide |
|---|---|
| Novo: IA de recepção como padrão | Substitui o não objetivo do PRD; define quem desliga e o que acontece com conversas em andamento |
| Novo: dois agentes, um registro de caso | Papéis da recepção e do copiloto, o que cada um lê e escreve |
| Novo: porta de IA com conversa e ferramentas | Ao lado da `TextGenerator`; provedor e modelo por papel (fatia AI.1) |
| Novo: IA como detentora da conversa | Tipo novo em `conversationcontrol`, regras de tomada e devolução |
| Novo: habilidades, alçadas e degraus de autonomia | Dados por empresa sobre a lista fechada de ferramentas |
| Novo: Ensaio | Cenários, ERP simulado, critério para subir de degrau |
| Novo: gatilhos proativos do copiloto | Quais, onde aparecem, quando viram alerta de operação |
| Novo: envio de dados a provedores de IA | Mascaramento, consentimento por empresa, queda de provedor |
| Novo: caminho único de ferramentas | Aposenta `script` e `sql`; ERP entra no gateway fechado |
| Revisar: ADR-0004 | Refletir que oficial e WAHA convivem, e em que casos cada um |
| Revisar: ADR-0019 | Fluxos passam a ser recurso de segundo plano |

## 7. Mudanças no PRD e no MVP

- **Visão:** acrescentar a segunda tese, "a IA atende primeiro e o humano decide as exceções", ao lado da tese do Hub.
- **Não objetivos:** trocar "IA generativa autônoma atendendo sem guardrails" por "IA executando ação sem alçada definida ou sem confirmação humana quando exigida".
- **Personas:** incluir a IA de recepção e o copiloto técnico como membros da equipe, com limites.
- **Escopo 7.6:** de "fluxo simples baseado em nós" para "recepção por IA com habilidades; fluxos para casos rígidos".
- **Roadmap:** a inteligência sai de R3.x e passa a ser a próxima entrega.
- **Métricas:** acrescentar resolução sem humano, passagens com resumo aproveitado, correções do atendente no texto proposto, aprovações negadas.
- **MVP:** registrar como pendente o item de faturas e 2ª via no IXC.

## 8. Ordem recomendada

1. **Higiene e congelamento** (fatia F0).
2. **Porta de IA com ferramentas, provedor por papel e adaptador Anthropic** (fatia AI.1).
3. **Faturas e 2ª via do IXC dentro do gateway fechado.** Fecha a pendência do MVP e dá à recepção sua primeira habilidade.
4. **IA como detentora da conversa + recepção em Sombra** no Webchat e em um número de teste.
5. **Passagem com resumo e painel do copiloto técnico** na conversa.
6. **Ensaio e degraus de autonomia.**
7. **Navegação nova em cinco destinos**, tela a tela.

## 9. O que não foi verificado

- Comportamento em execução, testes e ambientes.
- Conteúdo de 50 dos 52 ADRs (títulos e status lidos; texto só da 0004 e da 0036).
- Os módulos `hub`, `servicectx`, `external`, `routing`, `inbox` e `platformrelease` além do tamanho e dos nomes.
- O frontend renderizado; os achados de tela vêm da auditoria de 17/10 e da estrutura de arquivos.
- Se o ciclo de alerta (aberto, reconhecido, resolvido) já existe.
