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
| Mídia (arquivos) | 180 dias **exibido**; **efetivo: 60 dias** salvo prazo explícito | 7–3650 | relatório **e** as três varreduras de arquivo existentes (entrada, captura de grupos, saída enviada). O prazo da política só vale com `OMNIRA_RETENTION_MEDIA_FROM_POLICY=true` **e** prazo de mídia salvo **explicitamente** pela organização (`media_days_explicit`, migration 242); nos demais casos vale o padrão de 60 dias, exatamente como antes. Retenção legal protege **sempre** (CP.02) |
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
- **Varredura de mídia (60 dias) × política (180 dias) — decisão do dono, ver "Retenção de mídia" abaixo.** Cada arquivo é reconferido sob o lock consultivo do tenant imediatamente antes de remover, então uma retenção legal criada durante a varredura protege o arquivo (achado HIGH do Codex, com teste). A varredura **não** propaga exclusão ao CRM e só remove o **arquivo** (`file_purged_at`), nunca a mensagem.
- O cache de IA não tem armazenamento próprio hoje (24 h é configuração para quando existir).
- Resumos/análises derivados de mensagens não são apagados por aqui; a erradicação segura de dados derivados além do Copiloto depende de decisão sobre o histórico de origem.
- Estas funções SQL são `SECURITY DEFINER` e dependem de a migration ser aplicada pelo dono superusuário (mesmo padrão das demais funções de RLS do projeto).

## Retenção de mídia (arquivos) — decisão do dono

**Decisão (2026-12-09):** (a) as instalações existentes **preservam os 60 dias**; (b) o prazo é **por organização**; (c) para a K3G (K3G_Solutions) **180 dias** é a referência inicial, **só por configuração explícita**; (d) **não** aplicar 180 dias a todos os tenants; (e) **retenção legal prevalece sempre**.

**Como está implementado (migration 242, `media_days_explicit`):**

| Situação do tenant | Chave do servidor `OMNIRA_RETENTION_MEDIA_FROM_POLICY` | Prazo efetivo | `media_sweep.source` / `why` |
|---|---|---|---|
| qualquer | desligada (padrão) | 60 dias | `legacy_60d` / `server_switch_off` |
| sem linha de política, ou linha criada ao salvar **outro** campo (o 180 salvo junto é só o valor exibido) | ligada | **60 dias** | `legacy_60d` / `no_explicit_media_days` |
| administrador salvou `media_days` (ou `media_days_explicit=true`) | ligada | o valor salvo (ex.: 180 na K3G) | `policy` / `explicit_policy` |

- A migration 240 usava `COALESCE(media_days, 180)` e a 239 grava o padrão 180 no primeiro PUT de **qualquer** campo: um tenant que nunca escolheu prazo de mídia passaria de 60 para 180 com a chave ligada. Agora `retention_media_cutoff` só lê a política quando `media_days_explicit` é verdadeiro; as linhas já existentes ficam `false` (conservador).
- `PUT /retention`: enviar `media_days` marca como explícito; `{"media_days_explicit": false}` volta a herdar o padrão (o número salvo é mantido); `{"media_days_explicit": true}` sem número assume o valor atual como próprio; número com `explicit=false` é 422.
- `GET /retention` → `media_sweep`: `source` (`legacy_60d` | `policy`), `effective_days`, `why`, `legacy_days`, `from_policy_enabled`, `policy_explicit`, `policy_media_days`. **Uma só regra** (`domain.EffectiveMedia`): a tela, a simulação (a linha "Mídias originais" conta o que a varredura apagaria, e o relatório gravado registra `media_sweep`) e a varredura (função SQL, igualada à regra Go em teste Postgres, em todos os estados) usam o mesmo prazo.
- **Áudio (2026-12-22, migration 250):** sem prazo próprio, 120 dias, ou 180 enquanto não houver transcrição concluída. Com prazo próprio aplicado, vale o prazo da organização, mais 60 dias sem transcrição. Vale para entrada, grupos e saída enviada (grupos e saída não têm transcrição: 180). `media_sweep.audio_days` e `audio_untranscribed_days` mostram o resultado. **Backup:** antes de ligar a poda da cópia de mídia (desligada por padrão), usar `MEDIA_BACKUP_RETENTION_DAYS` ≥ 210; o padrão de 90 é menor que o prazo do áudio.
- Para dar 180 dias à K3G: com a chave ligada no servidor, o administrador da K3G salva "Mídias originais = 180" (ou marca "Usar prazo próprio" com 180) no cartão. Nada disso é feito por esta entrega; a chave continua desligada e nada foi aplicado em produção.
- **Backup de mídia (decisão pendente):** `scripts/backup-omnira-media.sh` poda as cópias após `MEDIA_BACKUP_RETENTION_DAYS` (padrão 90 = 60 + 30 de margem). Para uma organização com 180 dias, o backup cobre só os 90 primeiros dias do arquivo vivo; se o prazo de qualquer organização passar de ~60, alinhar `MEDIA_BACKUP_RETENTION_DAYS` ≥ maior prazo + margem (K3G 180 ⇒ ≥ 210), ou aceitar a lacuna.

### Falha parcial banco × armazenamento nas varreduras

Ordem por arquivo (nas três varreduras: entrada, captura de grupos, saída enviada): trava consultiva do tenant → relê a linha `FOR UPDATE` com a mesma elegibilidade → **remove o arquivo** → marca `file_purged_at` → commit. Remover antes de marcar é idempotente; o inverso (marcar e depois remover) perderia o rastro de um arquivo que continua no disco além do prazo.

| Falha | Resultado | Prova |
|---|---|---|
| (i) arquivo removido, o UPDATE/commit falha | transação desfeita, linha **não** marcada; a próxima varredura tolera "arquivo já ausente" (`Remove` trata ausência como sucesso), marca e a linha deixa de ser candidata: sem erro permanente, sem repetição | `TestInboundPurgeRecoversWhenTheFileIsGoneButTheMarkFailed`, `TestOutboundPurgeRecoversWhenTheFileIsGoneButTheMarkFailed`, `TestGroupMediaPurgeRecoversWhenTheFileIsGoneButTheMarkFailed` (já passavam: o comportamento estava correto) |
| (ii) a remoção falha (permissão/E/S) | nada marcado, erro devolvido e registrado, nova tentativa na varredura seguinte. **Defeito achado e corrigido:** `PurgeExpired` e `OutboundSweeper.Once` paravam no **primeiro** erro, então o arquivo mais antigo que não podia ser removido impedia todos os de trás; agora cada arquivo é uma transação independente, a varredura segue e devolve o erro com a contagem | `TestInboundPurgeKeepsGoingPastAFileItCannotRemoveAndRetriesItLater`, `TestOutboundPurgeKeepsGoingPastAFileItCannotRemoveAndRetriesItLater`, `TestGroupMediaPurgeKeepsGoingPastAFileItCannotRemoveAndRetriesItLater` (**falham sem a correção**) |
| (iii) retenção legal criada entre a lista e a remoção | arquivo preservado: a elegibilidade é relida sob o lock dentro de `PurgeFile`. Uma retenção pedida **durante** a remoção espera o lock até o commit (e encontra o arquivo já apagado: apagar antes da retenção é a ordem correta) | `TestInboundPurgeSeesAHoldCreatedAfterTheCandidateList`, `TestGroupMediaPurgeSeesAHoldCreatedAfterTheCandidateList` (hold depois da lista, antes da remoção: `remove` não é chamado), `…WaitsForTheRetentionLock…` (entrada e saída) e `TestAHoldRequestedDuringTheRemovalWaitsForTheEraseToFinish` (no instante da remoção) |

Limite residual: cada varredura lista 200 candidatos, mais antigos primeiro; 200 arquivos **permanentemente** presos encheriam a janela (o erro é registrado a cada varredura: é o sinal para corrigir a causa).

### Inventário de derivados de uma mídia vencida

| Item | Apagado hoje pela varredura? | Observações / decisão do dono |
|---|---|---|
| **Arquivo original** (`clean/` ou `quarantine/` da entrada; arquivo de captura de grupo; arquivo de saída enviado) | **Sim**, depois do prazo efetivo (60 dias; ou o prazo próprio da organização), salvo retenção legal. A linha (`message_media`, `wa_group_message_media`, `message_outbound_media`) fica com `file_purged_at`, hash, tamanho e MIME | arquivos `infected`/`rejected` já tiveram os bytes removidos na triagem |
| **Mensagem** que referencia a mídia (`messages`, `wa_group_messages`, `media_ref`) | **Não** | histórico operacional: só relatório (365 dias). `media_ref` é o endereço do provedor (a cópia do WAHA expira em minutos) |
| **Transcrição de áudio / descrição de imagem / texto de PDF** (`message_media_analysis`; grupos: `wa_group_message_analysis`) | **Não**: o texto permanece e continua pesquisável e usado pelo Copiloto (`get_media_analysis`) e pelos resumos | **Decisão do dono:** prazo e mecanismo de apagamento das análises (hoje só o relatório com `media_analysis_days`). O relatório conta apenas `message_media_analysis` (não a análise de grupos) |
| **Miniaturas / extrações em arquivo** | não existem: o sistema não gera miniaturas nem arquivos derivados em disco (o texto extraído é a única derivação, acima) | — |
| **Resumos operacionais** (`topic_summaries`) e **memória do Copiloto** (`copilot_*`) que citam a mídia | resumos: **não** (só relatório); memória privada do Copiloto: apagável por política (90 dias), com as três travas | **Decisão do dono** sobre apagar resumos |
| **Bytes enviados a provedor de IA** (`inspect_media`, análise multimodal) | não armazenados localmente; a retenção no provedor é do contrato com ele | revisar o contrato do provedor |
| **Anexos já enviados ao CRM** (arquivos de acompanhamento/chamado) | **Não**: nenhuma exclusão propaga ao CRM; a política do CRM vale lá. `ticket_external_followup_files` mantém só metadados (nome, MIME, tamanho, hash) | depois do prazo o arquivo **não pode mais ser anexado** a um novo acompanhamento (recusa "indisponível") |
| **Backups** de mídia (`backup-omnira-media.sh`) e do banco | **Não** são editados quando um arquivo é apagado nem protegidos por retenção legal: as cópias expiram sozinhas (mídia: `MEDIA_BACKUP_RETENTION_DAYS`, padrão 90; banco: política dos dumps) | **Decisão do dono:** alinhar `MEDIA_BACKUP_RETENTION_DAYS` ao maior prazo de mídia (ver acima) e se um pedido de apagamento exige purgar backups |
| **Contagem do relatório** | a linha "Mídias originais" cobre só a mídia de entrada 1:1 (`message_media`) e inclui linhas `infected`/`rejected` sem arquivo; não cobre captura de grupos nem saída enviada | limite conhecido do relatório (a varredura cobre as três) |

Nenhum apagamento novo de transcrições/análises foi implementado: não existia mecanismo e a decisão é do dono.

## Ativar / desativar

Ativar (somente após aprovação): migration 239 → o administrador revisa os valores no cartão → simula → (opcional) liga `enforcement_enabled` no tenant e a chave do servidor → executa com a palavra de confirmação.
Desativar: desligar `enforcement_enabled` e/ou `OMNIRA_RETENTION_EXECUTE_ENABLED` (efeito imediato; nada mais apaga). Reverter a migration: `000239_retention_policy.down.sql` (roundtrip provado).
