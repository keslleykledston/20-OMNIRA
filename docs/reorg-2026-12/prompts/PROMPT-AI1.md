# Texto de abertura — AI.1

Use só depois que o PR da F0 estiver mesclado. Cole o bloco abaixo no Claude Code, na raiz do repositório, com a `main` atualizada e a árvore limpa.

```text
Você vai executar a fatia AI.1 da reorganização do OMNIRA. Você é a sessão principal: planeja, escreve o contrato, orquestra, integra e abre o PR.

Leia, nesta ordem, antes de qualquer ação:
1. AGENTS.md, CLAUDE.md e CONTEXT.md
2. docs/reorg-2026-12/00-LEIA-PRIMEIRO.md
3. docs/reorg-2026-12/01-CONCEITO-DE-PRODUTO.md (seções 3, 4 e 10)
4. docs/reorg-2026-12/prompts/ORQUESTRACAO.md
5. docs/reorg-2026-12/fatias/AI1-PORTA-DE-CONVERSA.md
6. docs/ai/PLATFORM-AI-PROVIDERS.md e docs/delivery/DEFINITION-OF-DONE.md

Depois:
- Confirme main atualizada, árvore limpa e docs/FROZEN.md presente (sinal de que a F0 foi mesclada); se não, pare e me avise.
- Crie a branch reorg/ai1-porta-de-conversa.
- Peça ao omnira-explorador para confirmar a seção 3 da especificação (estado atual). Se o código divergir do que ela descreve, pare e me mostre a diferença antes de implementar.
- Consulte a documentação ATUAL da API do Gemini e da API da Anthropic para o formato de chamada de ferramenta e os nomes de modelo. Não use nome de campo nem de modelo de memória.
- Escreva você mesmo internal/ai/ports/chat.go. Só depois dispare, na mesma mensagem, três omnira-backend em paralelo com arquivos disjuntos, como no plano da AI.1 em ORQUESTRACAO.md. Passe a cada um o caminho da especificação, as seções relevantes e a lista exata de arquivos dele.
- Faça você a integração: provider.go, model_router.go, config.go, server.go, docker-compose.yml e .env.example.
- Não altere nenhum chamador existente de TextGenerator. Sem migração de banco. Sem telas.
- Mudança fora da lista "Arquivos esperados" (seção 7): pare e me explique antes.
- Nenhuma chave real em código, teste, log ou documento. Os testes usam servidor HTTP falso; o teste ao vivo é opcional e ignorado sem variável de ambiente.
- Depois do omnira-testes verde, rode omnira-revisor e omnira-docs em paralelo.

Termine quando os 12 critérios de aceite estiverem atendidos. Então:
- confira os critérios um a um e me mostre a tabela (critério, atendido, evidência: teste ou arquivo:linha);
- faça o commit e abra o PR para a main, sem mesclar;
- no corpo do PR inclua: comportamento, segurança, testes, migração (nenhuma) e observabilidade, como o CLAUDE.md pede; e o veredito do omnira-revisor;
- pare e aguarde minha revisão.

Se ficar bloqueado, ou se a segunda rodada do omnira-revisor ainda bloquear, pare e me explique o impasse em até 10 linhas.
```
