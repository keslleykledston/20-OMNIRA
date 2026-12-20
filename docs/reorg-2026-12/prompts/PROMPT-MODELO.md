# Texto de abertura — modelo para as próximas fatias

Troque os campos entre < > e cole no Claude Code.

```text
Você vai executar a fatia <CÓDIGO> da reorganização do OMNIRA. Você é a sessão principal: planeja, orquestra, integra e abre o PR.

Leia, nesta ordem, antes de qualquer ação:
1. AGENTS.md, CLAUDE.md e CONTEXT.md
2. docs/reorg-2026-12/00-LEIA-PRIMEIRO.md
3. docs/reorg-2026-12/01-CONCEITO-DE-PRODUTO.md (<seções que importam>)
4. docs/reorg-2026-12/prompts/ORQUESTRACAO.md
5. docs/reorg-2026-12/fatias/<ARQUIVO-DA-FATIA>.md
6. <ADRs e docs que a especificação manda ler>

Depois:
- Confirme main atualizada e árvore limpa; confirme que a fatia anterior (<CÓDIGO ANTERIOR>) foi mesclada.
- Crie a branch reorg/<nome-curto>.
- Peça ao omnira-explorador para confirmar o "estado atual" da especificação. Se o código divergir, pare e me mostre.
- Escreva você o contrato compartilhado (<arquivo>), depois distribua o trabalho em paralelo com arquivos disjuntos.
- <restrições da fatia: o que não pode mudar>
- Mudança fora da lista de arquivos esperados: pare e me explique antes.
- Frentes de docs/FROZEN.md não são tocadas.
- Depois do omnira-testes verde, rode omnira-revisor e omnira-docs em paralelo.

Termine quando os <N> critérios de aceite estiverem atendidos. Então confira um a um com evidência, faça o commit, abra o PR para a main sem mesclar e pare.

Se ficar bloqueado, ou se a segunda rodada do omnira-revisor ainda bloquear, pare e me explique o impasse em até 10 linhas.
```
