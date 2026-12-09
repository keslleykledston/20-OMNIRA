# Poller de status de chamados: provas de LAB e condições de homologação

Estado: **LAB, Postgres real + CRM FIXTURE (`fakeK3G`)**. Nada foi lido do CRM real. `OMNIRA_TICKET_STATUS_POLL_ENABLED` continua `false` no código e no
`docker-compose.yml`; o dono autorizou ligar **só em LAB e homologação, com integração autorizada**. Complementa a seção "Poller em homologação" de
`K3G-CRM-HOMOLOGATION.md` (isolamento, autorização, carga, backoff, falha do CRM já descritos lá).

Rodar: `scripts/test-integration-one.sh ./internal/hub/adapters 'K3G'` (os novos: `TestK3GPollerTwoInstances…`, `…ClaimExpires…`, `TestK3GStatusChangeSeenTwice…`,
`…NoEventForOmniraOwnTicket…`, `…Load200TicketsFiveTenantsBatch50`; arquivo `internal/hub/adapters/k3g_poller_lab_checks_integration_test.go`).

## Lacuna encontrada e corrigida: concorrência

Antes: nenhuma trava. Duas instâncias do poller (dois workers, reinício que sobrepõe) listavam os **mesmos** chamados vencidos, liam cada um **duas vezes** no CRM
e gravavam o **mesmo** evento duas vezes (teste vermelho: 60 leituras para 30 chamados; eventos duplicados). Correção mínima e convencional:

- `DueLinkedTickets` agora **reivindica** o lote: `SELECT … FOR UPDATE SKIP LOCKED` + `UPDATE external_poll_next_at = now() + 10 min` na mesma instrução (lease).
  Leitura boa limpa o lease (`TouchSynced`), falha o troca pelo backoff (`MarkPollFailed`/`BackOffTickets`); instância que morre depois de reivindicar
  devolve os chamados ao fim dos 10 min (`…ClaimExpiresSoADeadInstanceDoesNotStrandTickets`). Sem migration, sem coluna nova.
- `RecordExternalStatusChange` não grava se o evento mais novo do chamado já diz o mesmo `to_status`: a mesma mudança vista por dois leitores (poller e
  "atualizar" do agente) é **um** evento; reabrir e resolver de novo grava (`TestK3GStatusChangeSeenTwiceIsOneEvent`).

## Resultado por ponto (LAB)

| Ponto | Prova | Resultado |
|---|---|---|
| (a) Concorrência | duas instâncias, 30 chamados, CRM com 15 ms de latência | cada chamado lido **1x** e **1** evento (antes: 2x e 2 eventos) |
| (b) Carga | 200 chamados, 5 tenants (1 CRM por tenant), lote 50, idade mínima 1 h | 4 ciclos úteis (50+50+50+50), depois 0; **50 chamadas ao CRM por ciclo** (= lote), ~0,3 s por ciclo, ~1,3 s no total (CRM local, sem latência de rede: o custo real é ~1 GET por chamado vencido, em série por tenant) |
| (b) Backoff | 1 dos 5 CRMs fora | os 40 chamados dele: 1 tentativa cada, `external_poll_failures=1`, próxima tentativa no futuro; os outros 160 mudaram e geraram 1 evento cada |
| (c) Indisponibilidade | já existia: `…CRMDownBacksOffOnTheDocumentedScheduleAndRecovers` | confirmado: 5, 10, 20, 40, 80, 160, 320, 360, 360 min; recupera e zera |
| (d) Isolamento | já existia: `…ReadsEachOrganizationWithItsOwnCredentialOnly` + carga (cada CRM recebe só o `Bearer` do seu tenant, 5 tenants) | confirmado |
| (e) Contexto | `…NoEventForOmniraOwnTicketAndNoLoopWithTheCRM` | chamado aberto pelo OMNIRA nasce com o status devolvido pelo CRM: 1º poll = 0 mudança, 0 evento; o CRM move para 5: **1** evento `ticket_status_changed` na timeline do protocolo (rota real); 3 polls seguintes sem mudança = nada novo; o poller só faz GET (a única escrita no CRM é a criação do OMNIRA, antes do poll): sem laço CRM↔OMNIRA |
| (f) Segredo em log | carga com o CRM devolvendo no corpo de erro o `Authorization` recebido | log do poller sem token e sem `Bearer` (só código do erro, tenant e id local) |

## Homologação: o que medir e o que não está provado

1. Ligar `OMNIRA_TICKET_STATUS_POLL_ENABLED=true` só no worker do ambiente de homologação, tenant de teste, `OMNIRA_CREDENTIALS_KEY` presente.
2. Acompanhar `ticket status poll: checked/changed/failed` (log do worker); conferir no banco `external_poll_failures` e `external_poll_next_at`.
3. **Não provado (CRM real):** latência e limite de taxa do CRM, formato real da resposta, tempo de um ciclo de 50 chamados (a 200 ms por chamada, em série: ~10 s por tenant
   com 50 chamados vencidos, bem abaixo dos 5 min do intervalo; se o CRM passar de ~5 s por chamada o ciclo estoura o intervalo e o lease de 10 min passa a ser o limite).
4. Dois workers ao mesmo tempo continuam sem duplicar (lease); o ciclo é por instância, então mais workers só dividem o lote.
5. Produção segue dependendo de decisão do dono; isto não declara pronto para produção.
