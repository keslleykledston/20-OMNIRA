# DECISIONS
- D1 Orquestrador efetivo: Opus 5.6 até o preflight; Sonnet 5.5 após `/model sonnet` (2026-12-24). Exploração Haiku; implementação Sonnet; Opus/Codex só em escalada/revisão.
- D2 Reuso: grupo continua conversa (ADR-0062); sem tabela paralela. Política de lifecycle em domínio (`conversationcontrol`/`attendance`), consumida por tenant, Hub e API externa.
- D3 Assunto: reusar `topic_threads` (intelligence) e vincular a `service_cases` por referência estável; decisão final em F5 (consultar Opus se houver conflito).
- D4 Flags novas por tenant via `entitlements`, default off; ausência de linha = habilitado só para chaves antigas, novas chaves exigem opt-in explícito (verificar em F1).
- D5 Nota privada nunca reposiciona conversa: alinhar projector do Hub ao tenant em F2.
- D6 Sem push/deploy; PR só quando o usuário autorizar.
