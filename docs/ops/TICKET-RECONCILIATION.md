# Chamado ERP preso: métrica, alerta e como resolver

Estado: `LAB` (código e testes Postgres; não implantado). Decisão: ADR-0013, adendo 2026-12-08.

## 1. Sinais

| Métrica | Onde | Significado |
|---|---|---|
| `omnira_ticket_create_attempts_outcome_unknown` | worker | Tentativas de abrir chamado no ERP com resultado incerto. Cada uma trava a abertura de chamado daquele atendimento |
| `omnira_ticket_create_attempts_in_flight_stale` | worker | Tentativas ainda `in_flight` 10 min depois (o processo morreu entre a chamada ao ERP e o registro) |
| `omnira_ticket_create_attempts_stuck_oldest_seconds` | worker | Idade da tentativa presa mais antiga (0 se nenhuma) |
| `omnira_ticket_create_reconciliations_total{resolution="external_exists\|not_created"}` | api | Reconciliações feitas por pessoas |

Os medidores vêm de `ticket_create_attempts_stuck()` (000226): só contagens, todos os tenants, nenhum id. Atualizados a cada 60 s.

## 2. Regras (Prometheus/Alertmanager, mesmo formato de `HUB-ALERTS.md`)

```yaml
groups:
- name: omnira-tickets
  rules:
  - alert: TicketCreateAttemptStuck      # um atendimento não consegue abrir chamado no ERP até alguém reconciliar
    expr: omnira_ticket_create_attempts_outcome_unknown + omnira_ticket_create_attempts_in_flight_stale > 0
    for: 15m
    labels: {severity: warning}
  - alert: TicketCreateAttemptStuckLong  # ninguém tratou em 4 h
    expr: omnira_ticket_create_attempts_stuck_oldest_seconds > 4 * 3600
    labels: {severity: critical}
```

Sem Prometheus (cron + ntfy hoje): `curl -s localhost:9090/metrics | grep omnira_ticket_create_attempts` no worker.

## 3. Como resolver (sem mexer no banco)

1. Quem tem `ticket.reconcile` (administrador ou supervisor da empresa) abre **Reconciliação → Criação**. Linhas presas mostram
   "Chamado existe no ERP" e "Não foi criado".
2. Procure no ERP um chamado do cliente com o assunto/horário da tentativa.
3. Achou: "Chamado existe no ERP", informe o número e, em "Como você conferiu no ERP", como confirmou que é deste atendimento
   (ex.: CNPJ do cliente e horário). O OMNIRA sempre lê o chamado no ERP antes de gravar e recusa um número que o ERP não conheça.
   O chamado local fica ligado a ele.
4. Não achou: "Não foi criado", descrevendo a busca feita no ERP. A conversa volta a poder abrir chamado (o atendente abre de novo
   pela conversa).
5. Tudo fica em auditoria (`ticket.create_attempt_reconciled`, com `has_note`; o texto da nota fica só na tentativa). Nada é reenviado
   ao ERP automaticamente.

**Risco residual:** o ERP (K3G) devolve só ID e status do chamado, sem cliente/contato. O OMNIRA prova que o número existe, não que é
do mesmo cliente; um número de outro cliente digitado por engano seria ligado. Mitigação: nota obrigatória, auditoria com quem fez,
permissão só de administrador/supervisor. Dupla aprovação é uma evolução possível, não implementada.

`in_flight` com menos de 10 min é recusado (a chamada ainda pode estar em curso): espere.
