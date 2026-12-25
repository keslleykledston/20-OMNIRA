# DECISIONS
- D1 Orquestrador efetivo: Opus 5.6 até o preflight; Sonnet 5.5 após `/model sonnet` (2026-12-24). Exploração Haiku; implementação Sonnet; Opus/Codex só em escalada/revisão.
- D2 Reuso: grupo continua conversa (ADR-0062); sem tabela paralela. Política de lifecycle em domínio (`conversationcontrol`/`attendance`), consumida por tenant, Hub e API externa.
- D3 Assunto: reusar `topic_threads` (intelligence) e vincular a `service_cases` por referência estável; decisão final em F5 (consultar Opus se houver conflito).
- D4 Flags novas por tenant via `entitlements`, default off; ausência de linha = habilitado só para chaves antigas, novas chaves exigem opt-in explícito (verificar em F1).
- D5 Nota privada nunca reposiciona conversa: alinhar projector do Hub ao tenant em F2.
- D6 Sem push/deploy; PR só quando o usuário autorizar.
- D7 (F9, após Codex): "ação operacional pendente" de um grupo = assunto do grupo em `open`/`investigating` sem classificação, com `group_case_subjects` ligada. `waiting`, resolvido e classificado não contam; chamado do ERP aberto continua não sendo motivo. Ambiguidade de P02/P04; aprovada pelo usuário em 2026-12-25.
- D8 (F9): não lidas sem cursor contam a partir do instante em que a empresa ligou `inbox_group_views` (fixo), não de `agora - janela`. Religar a flag move a referência. Aprovada pelo usuário em 2026-12-25.
- D9 (F9): saída `queued` conta como mensagem válida para ordenação (aceite pelo próprio OMNIRA); `failed` não conta, só em empresa com `inbox_group_views` ligada. Com a flag ligada a regra vale também para conversa individual. A REVER COM O DONO DO PRODUTO.
- D10 (F9): limite de ciclos atingido (2 correções + tentativa final). Itens que o Codex manteve como condição de piloto ficam como risco aceito/pendente, não como PASS: ver READINESS.md.

## Helpers DEFINER respondem pela visibilidade da conversa (2026-12-25)
A 000259 consulta `conversations` por uma função pertencente a `omnira_app`, para a RLS valer sem copiar políticas. D9 mantido e projeção adiada por delegação do dono.
