**Status: FAIL para liberação do delta como está.** A revisão foi estática e limitada ao delta solicitado; não comprova os gates de piloto.

- **HIGH `analyzed_floor` — RESOLVIDO para o defeito identificado.** [CopilotStore.Commit](internal/groupai/adapters/copilot_store.go:514) preserva o limite anterior quando há até 500 candidatos, impedindo que o descarte anterior volte a ser elegível. A perda de mensagens abaixo desse limite continua sendo uma limitação distinta.
- **MEDIUM atendimento individual — RESOLVIDO quanto à alteração incondicional.** [Inbox](internal/inbox/adapters/http.go:404) e [projector](internal/worker/hubprojector/projector.go:94) aplicam o filtro com `inbox_group_views` ligada. **Com a flag ligada, porém, ele também altera conversas individuais**; isso precisa ser aceito e validado no piloto. O teste do projector no delta cobre flag ligada, não a transição desligada.

Sobre as posições do implementador:

- **(a) Copiloto:** a aceitação é possível para piloto controlado, mas a limitação não é apenas atraso superior a dez minutos: após o teto de 500, mensagens ainda dentro da janela também podem ficar abaixo de `analyzed_floor` e ser ignoradas. A equipe precisa aceitar a possível perda silenciosa; não usar o Copiloto como mecanismo completo de captura.
- **(b) `queued`:** aceitável como decisão de produto, desde que a interface não apresente o reposicionamento como prova de entrega e que a reversão após falha seja validada.
- **(c) `SECURITY DEFINER`: bloqueia o piloto até correção ou aceitação explícita do risco pelo responsável de segurança.** Não se limita a booleano/timestamp: [erp_write_equivalent_guard](migrations/000258_group_ops_review_fixes.up.sql:37) também retorna estado e possível UUID de tentativa, sem conferir visibilidade da conversa. Flags desligadas não removem, por si só, a capacidade de chamada direta da função pelo papel de aplicação.
- **(d) Backfill:** concordo que o achado não se aplica a uma instalação que execute 000256 e 000258 antes de qualquer escrita na tabela. Isso depende da premissa operacional de que a 000256 nunca foi implantada separadamente; confirme-a antes da migration.

Não identifiquei regressão nova demonstrável no delta além do alcance da flag sobre conversas individuais já mencionado. A ausência de teste novo para o cenário de overflow seguido de novo commit deixa a correção do `analyzed_floor` sem regressão automatizada no delta.

**Condições para piloto:**

1. Resolver ou obter aceite explícito de segurança para os helpers e seu alcance; validar isolamento com testes negativos de acesso à conversa e fila.
2. Confirmar o histórico de implantação da 000256 e executar os gates pertinentes de migration, isolamento e regressão no commit candidato.
3. Aceitar e registrar as limitações de perda do Copiloto e o comportamento de `queued`; validar falha posterior e impacto em conversas individuais antes de ligar as flags.
4. Manter flags desligadas por padrão e ativá-las somente para Tenants e participantes do piloto, com monitoramento e procedimento de desativação.

Não alterei arquivos, documentação, ADR ou changelog; não executei testes, usei rede ou li `.env`. O arquivo `docs/AI_WORKFLOW.md` indicado nas instruções não foi encontrado.