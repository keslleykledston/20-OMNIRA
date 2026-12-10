# CJ27 / HML.04 — propagação da revogação ao painel do Copiloto

Data: 2026-12-10. Escopo: investigação e correção da falha de propagação (CJ27 fechou em 14,9 s uma vez em três; ver `COPILOT-HOMOLOGATION.md` §14.16 e §15.3). Status das alegações: **UNIT/POSTGRES VERIFIED** (Go em PostgreSQL e NATS reais; vitest). **E2E de navegador NÃO reexecutado** nesta etapa (`scripts/e2e-journeys.sh` proibido); nenhum tempo de navegador é afirmado aqui.

## O que o código mostrou (e o que foi corrigido)

| # | Lacuna | Prova (teste que FALHA no código anterior) | Correção |
|---|---|---|---|
| 1 | Nenhuma reverificação após `Subscribe`: revogação entre admissão e assinatura do aviso não gerava `access` | `RevocationBetweenAdmissionAndSubscribe` | `events.go` (watchdog): uma reverificação logo após o `Subscribe`; se o alcance difere do admitido, `access` |
| 2 | O tick de 10 s só reverificava e ficava mudo; só o aviso `pg_notify` emitia `access` | `PeriodicLookTellsTheScreenWhenTheNudgeIsLost`, `TwoReplicasAreInformedIndependently` | `apply` agora devolve `changed`; o tick emite `access` só se o alcance mudou (alcance igual continua mudo) |
| 3 | Perda de acesso (vínculo removido, credencial inválida, recheck com erro: falha fechada) encerrava sem `access` | `FailedRecheckSaysAccessBeforeClosing`, `MembershipRemovedSaysAccessThenCloses` | `lose()`: o laço de eventos (único escritor) escreve `access` (best effort, tolerância `lostGrace` = 1 s) e o fluxo fecha; cliente lento não segura |
| 4 | Cliente reconectava sem chamar `onAccess` (só `changed()`) | vitest `useHubEvents` (2 testes falham antes) | `useHubEvents.ts`: `onAccess` ao voltar depois de queda/erro/corte antecipado; **não** na primeira conexão nem na rotação programada (stream vivo >= 20 min) |
| 5 | Backoff do LISTEN dobrava para sempre (1 s, 2 s, 4 s ... 30 s) mesmo depois de conexão saudável: a 3ª perda deixava telas sem aviso por 4 s | `ListenReconnectionAfterEveryLoss` (falha: 2,26 s na 2ª perda) | `accesssignal.go`: backoff inicial 250 ms e zera ao chegar em `LISTEN` |
| 6 | Estado do painel (sessão, respostas, propostas, chamado aberto, resposta em voo) vive em `useState`, **não** no cache de consultas; `dropCopilotStateOfHub` não o limpava | vitest `CopilotPanelAccessRevocation` (2 de 3 falham antes: resposta tardia e proposta tardia eram renderizadas) | `accessRevocation.ts` dispara `omnira:copilot-access-dropped`; `CopilotPanel` incrementa `accessEpoch` (entra na chave de contexto e nas dependências do efeito de carga): tudo é zerado, respostas em voo ficam inertes, e o servidor decide de novo |
| 7 | e2e `cp09-experience`: contextos só fechavam no `afterAll`; cada contexto mantém um stream (limite 4 por pessoa, 5º = 429 + backoff) | n/a (guarda) | `afterEach` fecha os contextos abertos pelo teste |

Teste de guarda sem mudança de código (passa antes e depois): `HealthyChannel...` e `LimitFreesTheSlotOnDisconnect` (o limite libera o slot em ~105 ms depois da desconexão; o 429 do e2e vinha de contextos abertos, não de vazamento no servidor).

## Backend recusa a próxima operação (sem cache)

Confirmado por leitura: `Handler.prep` (copilot/adapters/http.go) re-checa permissão e conversa a cada requisição; passos longos usam `tenancyadapters.ShortSession` -> `EnterServing` -> `lock_served_tenant` (hub, contrato, grant, instância, ao vivo). Não há cache/TTL de decisão em `tenancy/adapters/serving*.go` nem em `short_session.go`. Resposta em voo é barrada em `SaveExchange` (`ErrServeDenied` -> 404).

## Latência medida (servidor, PostgreSQL + NATS reais, `VERBOSE=1`)

- Canal saudável, 10 revogações (commit -> frame `event: access`): min 256 ms, mediana 257 ms, máx 435 ms (o piso é o `settle` de 250 ms que agrupa rajadas).
- LISTEN derrubado 4 vezes (`pg_terminate_backend`), mudança commitada durante a queda: 509-511 ms em todas (250 ms de backoff + 250 ms de settle). Antes: 2,26 s na 2ª.
- Aviso perdido (sem listener), só o tick: ~200 ms com `Recheck` de 400 ms de teste; em produção até ~10 s (`Recheck` 15 s - 5 s), mais o polling de 15 s do cliente como contingência.
- Duas réplicas, uma mudança: réplica 1 e 3 (aviso) ~270 ms; réplica 2 (listener morto, tick de teste) ~280 ms.
- Revogação entre admissão e Subscribe: `access` 3 ms depois do Subscribe.
- Recheck com falha -> `access` + fechamento: ~100 ms. Vínculo removido -> `access` + fechamento: ~260 ms.
- A meta "<= 1 s com canal saudável" vale para o **servidor** até o frame. O fechamento visível no navegador soma o refetch da admissão (`hub-copilot-admission`, uma ida e volta) e não foi medido nesta etapa.

## Chamadas externas em voo (avaliação, NÃO implementado)

- Cancelar a pergunta do Copiloto quando o aviso confirma revogação é tecnicamente possível: o `Ask` usa `r.Context()`; cancelar o contexto aborta a chamada HTTP do nosso lado (o ramo `context.Canceled` já existe). Exigiria (a) o handler assinar o aviso do Hub (hoje só o stream usa `AccessSignals`) ou (b) o cliente abortar o `axios.post` (falta parâmetro `signal` em `lib/copilot.ts`). Ambos ficam fora dos arquivos autorizados desta tarefa.
- **Não afirmamos cancelamento no fornecedor**: abortar a conexão não prova que o Gemini deixou de processar nem de cobrar; o dado já enviado ao provedor não volta (§15.3 (i)).
- **Escritas no CRM (confirmar proposta) NÃO devem ser canceladas por revogação**: a operação externa pode já ter sido executada; cancelar o contexto deixaria execução sem registro. Reconciliação ("Conferir no CRM") e auditoria permanecem como estão.
- Defesa que já existe e continua: nada gravado nem devolvido (404) e, no cliente agora, resposta tardia descartada.

## Riscos residuais

- Causa do 14,9 s original **não provada** (stack já inexistente). Provadas e corrigidas as quatro rotas de silêncio acima; se voltar, usar `omnira_hub_access_signals_total`, `omnira_hub_events_streams_total` e o log `hub access signal: listener stopped`.
- Janela entre a leitura de admissão do **cliente** (flags) e a abertura do stream: não coberta (o stream abre já com o alcance revogado); polling de 15 s cobre.
- Reconexão por rotação (30 min): ~1 s sem stream, sem `onAccess` por desenho (evita limpar o painel a cada 30 min); polling cobre.
- A reconexão do LISTEN reenvia `access` a todos os streams do processo (conservador; raro).
- `onAccess` limpa e recarrega o painel também em mudanças benignas das linhas de acesso (o texto digitado é mantido).
- Teste de integração não rodou com `-race` (o script não repassa a flag); `go test -race` do pacote (testes sem banco) passou.
- Proxy que corta o stream repetidamente passa a disparar `onAccess` a cada reconexão (backoff até 30 s limita a frequência).

## Reproduzir

```
scripts/test-integration-one.sh ./internal/hub/adapters 'TestHubEvents'      # ~40 s
cd web && npx vitest run useHubEvents accessRevocation CopilotPanel HubInbox
```
