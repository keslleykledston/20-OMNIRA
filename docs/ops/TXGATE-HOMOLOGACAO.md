# Commit-gate e mídia grande: o que foi medido no LAB e o que medir em homologação

Contexto: a resposta de escrita só sai depois do commit (`internal/platform/db/responsegate.go`, `session.go`). Respostas até 4 MiB (`gateLimit`) ficam retidas na memória; acima disso, e em `Flush`, passam direto. O servidor tem `WriteTimeout` de 15 s. **Não existe `statement_timeout` global e não deve existir** (quebraria migrations e operações administrativas).

## Medição no LAB (SIMULADO: servidor HTTP real + Postgres efêmero; sem WAHA/Meta; host sob carga 6–25)

Harness: `scripts/homologation/txgate-lab-checks.sh` → `internal/hub/adapters/txgate_lab_checks_integration_test.go`. Números completos: `/data/cafegpt/tmp/omnira-evidence/rc1-txgate/lab-checks.txt` (pool 8 e pool 24).

| Cenário (pool 8) | ANTES da correção | DEPOIS (`ReleaseSession`, commit `99b29b8d`) |
|---|---|---|
| 3/4/4 MiB+1/30 MiB, cliente rápido | OK, transação ~0,01 s | igual |
| 30 MiB, cliente lento (50 kB/s) | transação **15,0 s** idle-in-transaction até o `WriteTimeout`; conexão volta ao pool no fim | transação 0,00 s; nada pendurado |
| download interrompido a 20 % / cancelado aos 3 s | conexão volta em ~10 ms, mas fica idle-in-tx durante o download | conexão já devolvida; 0 idle-in-tx |
| 40 × 30 MiB parados (50 kB/s) | **8/8 conexões** idle-in-tx por 12,7 s, transação até 14,6 s, sondas de 1 KiB com pior caso **19,3 s** (1 não-200), RSS +191 MiB (pico 237 MiB) | transação ≤ 0,01 s, pior sonda 16 ms, 0 não-200, RSS +2 MiB |
| 40 × 4 MiB lentos (retidos pelo gate) | pior sonda 19 ms; RSS +69 MiB | pior sonda 108 ms; RSS +4 MiB |

Conclusão: havia EVIDÊNCIA de necessidade (um download lento segurava uma conexão do pool por até 15 s; 8 deles esgotavam o pool e travavam leituras pequenas). A correção é local e mínima: as rotas de leitura de mídia do inbox e de grupos abrem o arquivo sob a autorização do chamador, chamam `platformdb.ReleaseSession` (commit limitado a 15 s, conexão devolvida, gate em passagem) e só então transmitem. Depois dela o handler **não pode** tocar no banco pelo contexto. Teto teórico de memória do retenedor: `MaxConns × 4 MiB` (24 CPUs → 96 MiB; medido +4 MiB nos cenários lentos).

Sem mudança em: `statement_timeout` (nenhum), rotas de escrita, SSE (não usam sessão de transação), `/external/media` (já fecha a transação antes de `ServeContent`).

## O que medir em homologação (pilha real, `docs/ops/HOMOLOGATION-ENV.md` quando existir)

1. Arquivo de 4 MiB, 4 MiB+1 e ~30 MiB baixado por navegador real em rede normal e por `curl --limit-rate 50k`.
2. Download interrompido (fechar a aba a 20 %): `SELECT state, now()-xact_start FROM pg_stat_activity WHERE datname='omnira'` não pode mostrar `idle in transaction` além de ~1 s.
3. 20 downloads simultâneos lentos + uma leitura pequena da caixa: a leitura pequena responde em < 1 s.
4. Pico de memória da api (`docker stats`) abaixo de `MaxConns × 4 MiB` + base.
5. Cancelamento de uma escrita em andamento (fechar a conexão do cliente): nenhuma linha gravada sem resposta de sucesso ao cliente, conexão devolvida.
6. `omnira_tx_response_failures_total{reason=...}` no `/metrics`: `client_cancelled` e `commit_failed` devem aparecer só nos testes provocados.

Risco residual: o commit que estoura o `commitTimeout` (15 s) devolve 500 sem confirmação; a linha pode ou não ter sido persistida (resultado ambíguo por natureza), por isso o cliente deve reconsultar antes de repetir uma escrita sem `Idempotency-Key`.
