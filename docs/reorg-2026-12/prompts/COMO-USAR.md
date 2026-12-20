# Como usar este pacote

## 1. Colocar no repositório

Na raiz do repositório, com a `main` atualizada:

```bash
git switch -c reorg/docs-e-agentes
unzip /caminho/omnira-pacote.zip -d .
git add docs/reorg-2026-12 .claude/agents
git commit -m "docs(reorg): conceito, relatório de lacunas, fatias F0 e AI.1, subagentes"
```

Abra o PR e mescle. É só documentação e definição de subagentes; nenhum código muda.

O pacote cria duas pastas e não sobrescreve nada existente:

- `docs/reorg-2026-12/`
- `.claude/agents/` (o repositório já tem `.agents/subagents/`, que são as cartas de papel; os arquivos novos são os subagentes no formato do Claude Code e apontam para essas cartas)

## 2. Conferir os subagentes

No Claude Code, dentro do repositório, rode `/agents`. Devem aparecer sete com o prefixo `omnira-`. Subagente de projeto tem prioridade sobre subagente de usuário com o mesmo nome; o prefixo evita colisão com o kit global.

Se algum modelo não existir no seu plano, troque a linha `model:` daquele arquivo por `inherit`.

## 3. Executar as fatias

1. Sessão principal em sonnet.
2. Cole o bloco de `PROMPT-F0.md`. Revise o PR. Mescle.
3. Cole o bloco de `PROMPT-AI1.md`. Revise o PR. Mescle.
4. Para as próximas, a especificação entra em `fatias/` e o texto sai de `PROMPT-MODELO.md`.

## 4. O que conferir em cada PR

- A tabela de critérios de aceite com evidência.
- Nenhum arquivo fora da lista esperada.
- Veredito do `omnira-revisor`.
- `docs/AI_HANDOFF.md` atualizado.
