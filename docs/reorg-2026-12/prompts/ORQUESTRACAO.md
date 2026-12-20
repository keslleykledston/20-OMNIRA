# Orquestração: como a sessão principal usa os subagentes

Vale para toda fatia desta reorganização. Os subagentes estão em `.claude/agents/`.

## Quem faz o quê, e em qual modelo

| Subagente | Modelo | Para quê | Por que este modelo |
|---|---|---|---|
| `omnira-explorador` | haiku | Buscar e mapear, só leitura | Trabalho de volume, barato e rápido; não exige julgamento |
| `omnira-mecanico` | haiku | Mover, remover, corrigir caminhos, montar inventários | Mecânico; a instrução já diz o que fazer |
| `omnira-testes` | haiku | Rodar build e testes e resumir falhas | Saída longa que não deve ocupar o contexto principal |
| `omnira-backend` | sonnet | Implementar Go com testes | Melhor equilíbrio de acerto, custo e velocidade para código |
| `omnira-frontend` | sonnet | Implementar `web/` com testes | Idem |
| `omnira-docs` | sonnet | ADR, docs afetadas, handoff | Texto que precisa ser fiel ao código |
| `omnira-revisor` | opus | Revisar o diff contra a especificação | É o ponto em que errar custa mais; usado uma vez por fatia |

A sessão principal roda em **sonnet**. Ela planeja, escreve o contrato compartilhado, distribui o trabalho, integra e abre o PR.

Se um modelo não estiver disponível no plano, troque a linha `model:` do arquivo do subagente por `inherit`. Não defina `CLAUDE_CODE_SUBAGENT_MODEL` com `CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1`: isso anula a escolha por subagente.

## Regras de delegação

1. **Buscar é do explorador.** A sessão principal não varre o repositório; pede ao `omnira-explorador` e recebe caminhos e linhas.
2. **Contrato antes do paralelo.** O arquivo que os outros dependem (porta, tipos, interface) é escrito pela sessão principal antes de qualquer trabalho paralelo.
3. **Um arquivo, um dono.** Dois subagentes nunca escrevem no mesmo arquivo. Ao delegar, diga a cada um a lista exata de arquivos que são dele.
4. **Paralelo só com arquivos disjuntos.** Peça os subagentes na mesma mensagem para rodarem ao mesmo tempo. Trabalho que depende do resultado de outro é sequencial.
5. **Instrução completa.** O subagente começa sem o contexto da conversa. Toda delegação traz: o caminho da especificação, as seções que importam, os arquivos atribuídos, o que devolver.
6. **Retorno curto.** Subagente devolve resumo, não saída bruta. Se vier longo, peça de novo, mais curto.
7. **Testes antes da revisão.** O `omnira-revisor` só entra com build e testes passando.
8. **No máximo duas rodadas de revisão.** Se a segunda ainda bloquear, pare e leve o impasse ao dono.
9. **Commit, push e PR são só da sessão principal.**
10. **Dúvida de produto para.** Nenhum agente decide regra de produto que não esteja em `01-CONCEITO-DE-PRODUTO.md` ou na especificação.

## Sequência padrão de uma fatia

1. Sessão principal lê a especificação e os documentos que ela manda ler.
2. `omnira-explorador` (um ou vários em paralelo) confirma o estado atual descrito na especificação.
3. Sessão principal cria a branch, escreve o plano em até 15 linhas e o contrato compartilhado.
4. Implementadores em paralelo, cada um com seus arquivos.
5. Sessão principal integra o que depende de mais de um.
6. `omnira-testes`.
7. Correções pelo implementador dono do arquivo; `omnira-testes` de novo.
8. `omnira-revisor` e `omnira-docs` em paralelo.
9. Correções da revisão; `omnira-testes`; segunda revisão se houve bloqueio.
10. Sessão principal confere os critérios de aceite um a um, faz o commit, abre o PR e para.

## Plano de paralelismo por fatia

### F0 — Higiene e congelamento

| Etapa | Quem | Em paralelo |
|---|---|---|
| Referências aos 5 itens a remover e aos 11 a mover | 2 × `omnira-explorador` | sim |
| Onde cada uma das 14 flags é lida e qual o padrão | `omnira-explorador` | sim, junto com a anterior |
| Inventário das flags `_ENABLED` para `docs/FLAGS.md` | `omnira-mecanico` | sim |
| Remover, mover e corrigir caminhos | `omnira-mecanico` | depois das buscas |
| `docs/FROZEN.md`, nota em `docs/adr/README.md`, seção em `AGENTS.md`, handoff | `omnira-docs` | depois das buscas |
| Build e testes, antes e depois | `omnira-testes` | — |
| Revisão | `omnira-revisor` | — |

Nesta fatia não há implementador de código.

### AI.1 — Porta de conversa

| Etapa | Quem | Arquivos | Em paralelo |
|---|---|---|---|
| Confirmar o estado atual (seção 3 da especificação) | `omnira-explorador` | — | — |
| Conferir na documentação atual o formato de ferramentas do Gemini e da Anthropic | sessão principal | — | junto com a anterior |
| Porta | sessão principal | `internal/ai/ports/chat.go` | — |
| Adaptador Anthropic | `omnira-backend` A | `anthropic_chat.go` e teste | sim |
| Adaptador Gemini | `omnira-backend` B | `gemini_chat.go` e teste | sim |
| Laço e mascaramento | `omnira-backend` C | `chat_loop.go`, `redactor.go` e testes | sim |
| Rotas, configuração e montagem | sessão principal | `provider.go`, `model_router.go`, `config.go`, `server.go`, compose, `.env.example` | depois dos três |
| Build e testes | `omnira-testes` | — | — |
| Revisão | `omnira-revisor` | — | sim |
| ADR, doc de provedores, handoff | `omnira-docs` | `docs/` | sim, junto com a revisão |

## Economia de contexto e de custo

- Não cole arquivo inteiro na conversa principal; peça ao explorador o trecho.
- Saída de teste fica com o `omnira-testes`.
- Não rode o revisor a cada mudança pequena; ele é o subagente mais caro.
- Não crie subagente novo durante a fatia; se faltar um papel, registre no handoff.
