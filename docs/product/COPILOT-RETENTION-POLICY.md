# Política de retenção por tenant (Copilot — homologação controlada, decisão 3)

Estado: IMPLEMENTED, POSTGRES + HTTP VERIFIED (`TestRetention…` em `internal/hub/adapters/retention_integration_test.go`), UNIT/E2E-MOCK no frontend. **Não mesclado, não implantado.**
**Isto não declara conformidade com a LGPD.** Os valores abaixo são padrões de produto, sujeitos à aprovação da política de privacidade e dos contratos aplicáveis.

## O que é (e o que não é)

Um único mecanismo, por tenant (`tenant_retention_policies`, migration 239), que (1) **descreve** por quanto tempo cada tipo de dado deve ser mantido, (2) **relata** o que já passou do prazo
(simulação que não apaga nada), (3) respeita **retenção legal** (legal hold) e (4) pode **apagar apenas a memória privada do Copiloto** (`copilot_*`), e só com três travas ao mesmo tempo.
Não é uma segunda varredura: a varredura de arquivos de mídia, o arquivo de grupos e a poda do journal de eventos continuam como estavam.

| Categoria | Padrão | Faixa | O que o sistema faz hoje |
|---|---|---|---|
| Mensagens (histórico operacional) | 365 dias | 30–3650 | só relatório |
| Mídia (arquivos) | 180 dias | 7–3650 | relatório **e**, só com `OMNIRA_RETENTION_MEDIA_FROM_POLICY=true` (desligado), as três varreduras de arquivo existentes (inbound, captura de grupos, saída enviada) usam este prazo por tenant; desligado, mantêm os 60 dias de antes. Retenção legal protege **sempre** (CP.02) |
| Memória privada do Copiloto (sessão, mensagens, propostas) | 90 dias | 7–3650 | **apagável** (guardada) |
| Resumos operacionais | 365 dias | 30–3650 | só relatório |
| Análises/transcrições de mídia | 180 dias | 7–3650 | só relatório |
| Cache de IA | 24 horas | 1–720 h | configuração apenas: não existe armazenamento de cache de IA para apagar |
| Auditoria | 365 dias | 90–3650 | só relatório; a trilha é append-only e **nunca** é apagada por aqui |
| Registros externos no CRM | política do próprio CRM | — | fora do alcance; **nenhuma exclusão é propagada ao CRM** |

Histórico operacional, mídia, resumos, análises e auditoria são **somente relatório** por decisão: apagar dado operacional/probatório exige decisão e aprovação do dono, não é feito por esta fatia.

## Travas do apagamento (todas)

1. `enforcement_enabled` do tenant (padrão `false`; só administrador do tenant liga).
2. Chave do servidor `OMNIRA_RETENTION_EXECUTE_ENABLED` (padrão `false`; **não ligar em produção** sem decisão do dono).
3. Confirmação digitada `ERASE_COPILOT_PRIVATE_MEMORY` na chamada `POST /retention/execute`.

Recusas (qualquer trava ausente) são registradas na auditoria (`retention.execution_refused`) e em `retention_runs` (`status=refused`). Sem agendador: nada roda sozinho; cada execução é uma chamada humana, em lotes limitados.

## Elegibilidade do apagamento do Copiloto

Elegível: sessão parada além do prazo, **ou** cujo autor perdeu o acesso (membership não ativa — revogação de acesso). Não elegível:
- conversa/tenant sob **retenção legal** ativa;
- sessão com proposta ainda sendo decidida (`confirmed`, `executing`, `uncertain`): o registro é necessário para encerrá-la (dependência);
- dados de outro tenant (a função exige `tenant.manage` **no próprio tenant** e RLS; outro administrador não executa).
O apagamento remove a sessão e, em cascata, mensagens e propostas dela. Auditoria guarda contagens e ids, nunca texto; o motivo de uma retenção legal também não é copiado para a auditoria.

## Retenção legal (legal hold)

Escopo `tenant` (bloqueia todo apagamento) ou `conversation`. Registrada, liberada, **nunca excluída** (o papel da aplicação não tem DELETE). Um por escopo ativo (índice único). **Concorrência (achado do Codex, corrigido):** criar uma retenção e executar o apagamento se serializam por um lock consultivo por tenant (gatilho `retention_legal_holds_serialize` + `pg_advisory_xact_lock` em `retention_copilot_purge`); o apagamento pega o lock primeiro, depois lê a chave `enforcement_enabled` e as retenções; criar retenção **e** alterar a política (gatilho `tenant_retention_policies_serialize`) esperam um lote em andamento, e um lote que começa depois delas espera que terminem. Sob o lock a função relê o prazo vigente e usa o **mais antigo** entre o corte recebido e o da política atual (um prazo mais longo definido no meio do caminho vence; um mais curto nunca apaga mais do que o chamador pediu). Uma proposta que passa a `confirmed/executing/uncertain` toma um share lock na sessão (gatilho `copilot_proposals_guard_session`) e o apagamento seleciona as sessões com `FOR UPDATE SKIP LOCKED` e reconfere as propostas num novo comando depois de travar: uma sessão cuja proposta começou a executar nunca é apagada. O apagamento também **nunca espera** por uma linha de proposta enquanto segura a sessão (tenta travar as propostas com `SKIP LOCKED` e deixa de lado a sessão se alguma estiver em uso por outra transação), o que evita deadlock com uma confirmação em andamento (`TestRetentionErasureDoesNotDeadlockWithAConfirmation`). Assim desligar o apagamento ou alongar o prazo vale antes do próximo lote. Testes: `TestRetentionErasureWaitsForAHoldBeingCreated` e `TestRetentionErasureWaitsForTheEnforcementSwitchBeingTurnedOff` `TestRetentionErasureUsesThePolicyCurrentUnderTheLock` e `TestRetentionErasureSkipsASessionWhoseProposalIsStartingToExecute` (todos falham sem a correção e passam com ela).

## API (tenant.manage)

`GET/PUT /retention` · `POST /retention/simulate` · `POST /retention/execute` · `GET /retention/runs` · `GET/POST /retention/holds` · `POST /retention/holds/{id}/release`. Frontend: cartão "Retenção de dados" em Configurações (visível a quem tem `tenant.manage`; oculto se o servidor não tiver as rotas).

## Divergências e limites conhecidos

- **A simulação é um retrato, não é serializada:** `retention_report` não pega o lock; uma retenção legal criada logo depois de uma simulação a deixa desatualizada (como qualquer relatório). Só o **apagamento** é serializado e relê holds/política/chave sob o lock (o Codex apontou o relatório na rodada 3; decisão: aceito e documentado).
- **Varredura de mídia (60 dias) × política (180 dias) — resolvido por chave (CP.02):** há uma só fonte de prazo (a política do tenant) quando `OMNIRA_RETENTION_MEDIA_FROM_POLICY=true`; com a chave desligada (padrão) o comportamento é exatamente o legado de 60 dias. **Não ativado em produção**: ligar é decisão do dono (passa de 60 para 180 dias por padrão = mantém arquivos por mais tempo). Cada arquivo é reconferido sob o lock consultivo do tenant imediatamente antes de remover, então uma retenção legal criada durante a varredura protege o arquivo (achado HIGH do Codex, com teste). A varredura **não** propaga exclusão ao CRM e só remove o **arquivo** (`file_purged_at`), nunca a mensagem.
- O cache de IA não tem armazenamento próprio hoje (24 h é configuração para quando existir).
- Resumos/análises derivados de mensagens não são apagados por aqui; a erradicação segura de dados derivados além do Copiloto depende de decisão sobre o histórico de origem.
- Estas funções SQL são `SECURITY DEFINER` e dependem de a migration ser aplicada pelo dono superusuário (mesmo padrão das demais funções de RLS do projeto).

## Ativar / desativar

Ativar (somente após aprovação): migration 239 → o administrador revisa os valores no cartão → simula → (opcional) liga `enforcement_enabled` no tenant e a chave do servidor → executa com a palavra de confirmação.
Desativar: desligar `enforcement_enabled` e/ou `OMNIRA_RETENTION_EXECUTE_ENABLED` (efeito imediato; nada mais apaga). Reverter a migration: `000239_retention_policy.down.sql` (roundtrip provado).
