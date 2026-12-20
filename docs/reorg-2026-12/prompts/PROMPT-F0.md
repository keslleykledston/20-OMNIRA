# Texto de abertura — F0

Cole o bloco abaixo no Claude Code, na raiz do repositório, com a `main` atualizada e a árvore limpa.

```text
Você vai executar a fatia F0 da reorganização do OMNIRA. Você é a sessão principal: orquestra, integra e abre o PR.

Leia, nesta ordem, antes de qualquer ação:
1. AGENTS.md e CLAUDE.md
2. docs/reorg-2026-12/00-LEIA-PRIMEIRO.md
3. docs/reorg-2026-12/prompts/ORQUESTRACAO.md
4. docs/reorg-2026-12/fatias/F0-HIGIENE-E-CONGELAMENTO.md

Depois:
- Confirme que está na main atualizada e com a árvore limpa; se não estiver, pare e me avise.
- Crie a branch reorg/f0-higiene-congelamento.
- Peça ao omnira-testes o resultado de `make build` e `make test` ANTES de qualquer mudança e guarde como linha de base.
- Siga o plano de paralelismo da F0 em ORQUESTRACAO.md, usando os subagentes omnira-explorador, omnira-mecanico, omnira-docs, omnira-testes e omnira-revisor.
- Esta fatia não altera nenhum arquivo .go, .ts, .tsx, .sql nem contrato. Se algo parecer exigir isso, pare e me pergunte.
- Não leia nem altere nenhum .env. Não reescreva histórico do git.
- Não mova arquivo que seja usado por CI, script ou Dockerfile: deixe onde está e registre.

Termine quando os 10 critérios de aceite da especificação estiverem atendidos. Então:
- confira os critérios um a um e me mostre a tabela (critério, atendido, evidência);
- faça o commit e abra o PR para a main, sem mesclar;
- no corpo do PR inclua: o que foi removido, movido e não movido (com motivo); a pergunta sobre docs/AI_WORKFLOW.md; a lista de variáveis que eu devo conferir no .env de cada servidor de teste;
- pare e aguarde minha revisão.

Se ficar bloqueado, ou se a segunda rodada do omnira-revisor ainda bloquear, pare e me explique o impasse em até 10 linhas.
```
