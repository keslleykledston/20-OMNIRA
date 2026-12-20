# AI.1 — Porta de conversa com ferramentas, provedor por papel e adaptador Anthropic

**Status:** aprovada para construção (decisões do dono fechadas em 2026-12-20, seção 9)
**Data:** 2026-12-20
**Base:** commit `ce9c8b0`
**Depende de:** F0 mesclada
**Leia antes:** `AGENTS.md`, `CLAUDE.md`, `CONTEXT.md`, `docs/reorg-2026-12/00-LEIA-PRIMEIRO.md`, `docs/reorg-2026-12/01-CONCEITO-DE-PRODUTO.md`, `docs/delivery/DEFINITION-OF-DONE.md`, `docs/ai/PLATFORM-AI-PROVIDERS.md` e os arquivos citados abaixo. Ao terminar, atualize `docs/AI_HANDOFF.md`.

## 1. Objetivo

Dar à plataforma a capacidade técnica que a IA de recepção (Lia) e o copiloto técnico (Téo) exigem: conversar em vários turnos, pedir ferramentas e usar provedores diferentes por papel (Gemini para a recepção, Claude para o copiloto técnico).

Esta fatia entrega só a fundação. Nenhum cliente fala com IA ao final dela.

## 2. Fora de escopo

- Comportamento da Lia e do Téo (instruções, habilidades, alçadas, gatilhos).
- IA como detentora da conversa em `conversationcontrol`.
- Ferramentas de ERP e qualquer ferramenta real; aqui entra só a interface e um executor falso para teste.
- Telas.
- Chave de provedor por empresa: fica para fatia própria, junto do consentimento de envio de dados.

## 3. Estado atual

| Arquivo | O que faz hoje |
|---|---|
| `internal/ai/ports/generator.go` | Porta `TextGenerator`: instruções + entrada → texto. Sem turnos, sem ferramentas |
| `internal/ai/adapters/provider.go` | `NewTextGenerator` aceita `openai` e `gemini` |
| `internal/ai/adapters/gemini.go`, `openai.go` | Adaptadores de texto. O OpenAI envia lista de ferramentas vazia de propósito |
| `internal/intelligence/application/model_router.go` | `ModelRouter`: rota por tarefa, com provedor, modelo, limite de saída e tempo |
| `internal/platform/config/config.go` | `AIProvider`, `AIModel`, `AIAPIKey` únicos para a plataforma |
| `internal/aiusage` | Livro de uso por empresa, provedor, modelo e tarefa |

Usam `TextGenerator` hoje: resumo de conversa, resumidor de assunto, roteador de modelos, nós de IA dos fluxos e observador de grupos. **Nenhum desses chamadores muda nesta fatia.**

## 4. Decisões

1. **Porta nova ao lado da atual.** `TextGenerator` fica intacta. Nasce `ChatGenerator` no mesmo pacote de portas.
2. **O adaptador faz uma chamada; o laço de ferramentas fica na aplicação.** Assim limite de rodadas, orçamento e política de ferramentas são do OMNIRA, não do provedor.
3. **Provedor por papel, via `ModelRouter`.** Duas tarefas novas, cada uma com sua rota.
4. **Queda de provedor é erro tipado.** Quem chama decide o que fazer; nas próximas fatias, a Lia transfere para uma pessoa.
5. **Texto do cliente é dado.** Entra como mensagem de usuário, nunca nas instruções.

## 5. Desenho

### 5.1 Porta

Em `internal/ai/ports/chat.go`:

```go
type ChatRole string // "user", "assistant", "tool"

type ToolDef struct {
    Name        string
    Description string
    InputSchema json.RawMessage // JSON Schema do argumento
}

type ToolCall struct {
    ID   string          // opaco; só serve para casar chamada e resultado
    Name string
    Args json.RawMessage
}

type ChatMessage struct {
    Role       ChatRole
    Text       string
    ToolCalls  []ToolCall // quando Role == "assistant"
    ToolCallID string     // quando Role == "tool"
    IsError    bool       // quando Role == "tool"
}

type ChatRequest struct {
    Instructions    string        // fixo, do servidor
    Messages        []ChatMessage
    Tools           []ToolDef
    MaxOutputTokens int
}

type ChatResponse struct {
    Text         string
    ToolCalls    []ToolCall
    Truncated    bool // parou por limite de saída
    InputTokens  int
    OutputTokens int
}

type ChatGenerator interface {
    Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}
```

Nenhum tipo do provedor atravessa a porta, como já é regra em `generator.go`.

### 5.2 Adaptadores

| Adaptador | Arquivo | Observações |
|---|---|---|
| Anthropic | `internal/ai/adapters/anthropic_chat.go` | Novo provedor `anthropic`. Chave só em cabeçalho |
| Gemini | `internal/ai/adapters/gemini_chat.go` | Reaproveita validação de modelo, cabeçalho de chave e limite de resposta de `gemini.go` |

Os dois seguem as regras que `gemini.go` já aplica: chave nunca na URL, redirecionamento não seguido, sem repetição automática, resposta limitada em tamanho, nome de modelo validado, sem estado no provedor.

Confirme o formato de requisição e de chamada de ferramenta na documentação atual de cada provedor antes de codificar; não confie em memória para nomes de campo nem de modelo.

Os erros reutilizam os nomes neutros de `provider.go` (`ErrProviderUnavailable`, `ErrProviderTimeout`, `ErrProviderRateLimited`, `ErrProviderUnauthorized`, `ErrProviderMalformedResponse`). Bloqueio de segurança do provedor vira erro próprio, como `ErrGeminiBlocked` hoje.

`NewChatGenerator(provider, apiKey, model, timeout)` em `provider.go` é o único lugar que cria um gerador de conversa.

### 5.3 Laço de ferramentas

Em `internal/ai/application/chat_loop.go`:

```go
type ToolExecutor interface {
    // Executa uma ferramenta já validada. Empresa e usuário vêm do contexto, nunca dos argumentos.
    Execute(ctx context.Context, call ports.ToolCall) (result string, isError bool)
}

type LoopLimits struct {
    MaxRounds       int // padrão 4
    MaxOutputTokens int // por chamada
    MaxTotalTokens  int // soma de entrada e saída no laço
}

func RunChat(ctx context.Context, gen ports.ChatGenerator, req ports.ChatRequest,
    exec ToolExecutor, lim LoopLimits) (ChatResult, error)
```

Regras do laço:

1. Ferramenta pedida que não está em `req.Tools` não é executada; o modelo recebe resultado de erro.
2. Argumento que não é um objeto JSON válido, ou maior que 1 KiB (mesmo limite de `tool_gateway.go`), vira resultado de erro sem execução.
3. Ao atingir `MaxRounds` ou `MaxTotalTokens`, o laço para e devolve `ErrLoopBudget`; nunca devolve texto parcial como se fosse resposta.
4. `ChatResult` traz o texto final, a lista de chamadas feitas com o desfecho de cada uma e os totais de tokens.
5. O laço não grava nada e não envia nada. Persistência e envio são de quem chama.

Nesta fatia só existe um executor falso, em pacote de teste. A ligação com `intelligence/domain/tool_gateway.go` é da fatia seguinte.

### 5.4 Rotas por papel

Em `model_router.go`, duas tarefas novas e um tipo de rota para conversa:

```go
TaskReceptionAgent Task = "reception_agent" // Lia
TaskTechCopilot    Task = "tech_copilot"    // Téo
```

`ChatRoute` espelha `ModelRoute`, com `ChatGenerator` no lugar de `TextGenerator` e um `Fallback *ChatRoute` opcional. `ModelRouter` ganha `SetChat` e `ChatRoute`, sem alterar `Set` e `Route`.

Com `Fallback` configurado, o chamador tenta a rota reserva uma única vez quando a principal devolve `ErrProviderUnavailable`, `ErrProviderTimeout` ou `ErrProviderRateLimited`. Qualquer outro erro sobe direto.

### 5.5 Configuração

| Variável | Efeito |
|---|---|
| `OMNIRA_AI_CHAT_ENABLED` | Interruptor desta fatia. Padrão desligado |
| `OMNIRA_AI_RECEPTION_PROVIDER`, `_MODEL`, `_API_KEY` | Rota da recepção |
| `OMNIRA_AI_RECEPTION_FALLBACK_PROVIDER`, `_FALLBACK_MODEL`, `_FALLBACK_API_KEY` | Rota reserva da recepção, opcional |
| `OMNIRA_AI_TECH_COPILOT_PROVIDER`, `_MODEL`, `_API_KEY` | Rota do copiloto técnico (sem rota reserva) |

Uma rota só existe com provedor aceito, modelo e chave, na mesma lógica de `Config.AIReady`: qualquer falta deixa a rota ausente, nunca meio configurada. As variáveis atuais (`OMNIRA_AI_PROVIDER` e demais) não mudam de significado.

### 5.6 Privacidade e contabilidade

- **Mascaramento antes do envio.** Interface `Redactor` aplicada às mensagens de saída; implementação inicial mascara CPF e CNPJ. O resultado de ferramenta também passa por ela. A interface deve permitir acrescentar padrões depois sem mudar quem a chama.
- **Uso.** Cada chamada grava uma linha em `ai_usage` com provedor, modelo, tarefa e tokens, como as chamadas atuais.
- **Registro em log.** Nunca o conteúdo das mensagens, nunca a chave; só tarefa, provedor, modelo, duração, tokens e desfecho.

## 6. Critérios de aceite

1. `go build ./...` e a suíte existente passam sem alterar nenhum chamador de `TextGenerator`.
2. Cada adaptador tem teste com servidor HTTP falso cobrindo: resposta só de texto; resposta com uma e com duas chamadas de ferramenta; envio de resultado de ferramenta na rodada seguinte; mapeamento de 401, 429, 5xx e tempo esgotado para os erros neutros; resposta malformada; resposta acima do limite de tamanho.
3. Teste prova que a chave não aparece na URL, em log nem em mensagem de erro.
4. Teste prova que redirecionamento não é seguido.
5. O laço tem teste para: ferramenta desconhecida; argumento inválido; argumento acima de 1 KiB; estouro de rodadas; estouro de tokens; erro do executor devolvido ao modelo como resultado de erro.
6. Teste da rota reserva: usada uma vez nos três erros previstos; não usada em 401 nem em resposta malformada.
7. Com `OMNIRA_AI_CHAT_ENABLED=false`, nenhuma rota de conversa é criada e nenhuma chamada sai.
8. Teste do mascaramento: CPF e CNPJ presentes em mensagem e em resultado de ferramenta não chegam ao servidor falso.
9. Teste ao vivo opcional por provedor, ignorado sem variável de ambiente, no molde de `TestGeminiLiveSmoke`.
10. `docs/ai/PLATFORM-AI-PROVIDERS.md` atualizado com o provedor novo, as variáveis e o comportamento de queda.
11. ADR novo, "Porta de IA com conversa e ferramentas; provedor por papel", no formato de `docs/adr/README.md`.
12. Nenhuma migração de banco nesta fatia.

## 7. Arquivos esperados

| Novo | Alterado |
|---|---|
| `internal/ai/ports/chat.go` | `internal/ai/adapters/provider.go` |
| `internal/ai/adapters/anthropic_chat.go` e teste | `internal/intelligence/application/model_router.go` |
| `internal/ai/adapters/gemini_chat.go` e teste | `internal/platform/config/config.go` e teste |
| `internal/ai/application/chat_loop.go` e teste | `internal/platform/httpserver/server.go` (montagem das rotas) |
| `internal/ai/application/redactor.go` e teste | `docker-compose.yml`, `.env.example` |
| `docs/adr/00NN-…md` | `docs/ai/PLATFORM-AI-PROVIDERS.md` |

Se a implementação pedir mudança fora desta lista, pare e registre o motivo antes de seguir.

## 8. Riscos

- **Diferença entre provedores na chamada de ferramenta.** A porta cobre o que os dois têm em comum; recurso exclusivo de um provedor fica fora.
- **Modelo que raciocina muito esgota o limite de saída.** A doc atual já registra isso no Gemini; o adaptador de conversa precisa da mesma folga.
- **Custo.** O laço multiplica chamadas. `MaxRounds` e `MaxTotalTokens` são obrigatórios, sem valor "ilimitado".

## 9. Decisões do dono (2026-12-20)

1. **Chave por empresa:** não agora. Esta fatia usa só a chave da plataforma.
2. **Rota reserva:** a recepção cai para o provedor do copiloto técnico. O copiloto técnico não tem reserva; se o provedor dele cair, o atendente segue sem copiloto.
3. **Mascaramento:** somente CPF e CNPJ por enquanto.
