# Runbook Inicial

## WhatsApp webhook atrasado
- verificar saúde do endpoint;
- taxa de erro;
- assinatura/verification;
- backlog de jobs;
- DLQ;
- latência do provedor.

## Falha IXC
- identificar Tenant e operação;
- verificar timeout/rate limit;
- circuit breaker;
- credencial;
- não reenviar operação não idempotente sem confirmação.

## Suspeita cross-tenant
Classificar como incidente de máxima severidade:
- preservar logs/auditoria;
- revogar grants/sessões afetadas;
- bloquear export;
- identificar recursos acessados;
- corrigir e adicionar teste regressivo obrigatório.


## Backlog NATS crescendo
- verificar consumer health e replicas;
- identificar oldest pending age;
- separar falha do worker de falha do provedor;
- reduzir retry storm;
- escalar pool se saturação interna;
- não apagar stream para "resolver" backlog.

## ToolExecution preso em RUNNING
- verificar heartbeat/worker;
- identificar se operação é idempotente;
- consultar provedor quando possível;
- reconciliar estado;
- re-enfileirar somente com segurança.

## Atualização com migrations que travam `messages` (000208–000225, ADR-0061)
Medido em Postgres 16 real descartável (`scripts/migration-lock-bench/`, 2026-12-08; números e método em ADR-0061 "Implantação: locks e janela").
Resumo: com api/worker no ar, as migrations **bloqueiam toda escrita em `messages`** (000218 índice, 000219 FK/trigger, 000210/000224 ACCESS
EXCLUSIVE, que bloqueia até leitura) e **dão deadlock** com a consulta real do worker de envio (`LockOutbound`: `messages` antes de
`conversations`; 000209 e 000221 travam `conversations` antes de `messages`). Por isso a atualização é feita em **janela com api e worker
parados**. Falha no meio é segura: cada migration é uma transação; matar a sessão, `statement_timeout` ou `lock_timeout` desfazem tudo dela e
reexecutar funciona (provado). O tempo da janela depende do tamanho real de `messages` (PENDENTE DO DONO) — por isso o ensaio do passo 2.

1. **Medir (somente leitura, dono):** `psql -X -f scripts/migration-lock-bench/prod-size-readonly.sql` como owner no banco de produção
   (`BEGIN READ ONLY`, `statement_timeout` 15 s). Anotar tamanho de `messages`/`wa_group_messages` e o pico de mensagens/hora.
2. **Ensaiar com os dados reais, fora da produção:** restaurar o último backup num Postgres 16 descartável no **mesmo host de destino**
   (mesmo disco/RAM) e rodar `tools/migrate-sql.sh up` com `time`. O tempo do ensaio é o tempo da janela. Referência medida aqui (host com
   load 40–190, não é previsão): 1 M mensagens: 7 s a 1 min no total; 5 M mensagens: 18 min no total (000219 2,5–11 min, 000218 1,2–3 min,
   000209 1,7 min, 000224 26 s).
3. **Decidir pela duração do ensaio (D):** o WAHA reenvia webhook com falha conforme `config.webhooks[].retries` da sessão; o OMNIRA cria a
   sessão com `linear`, 2 s, 15 tentativas (2+4+…+30 s ≈ 4 min de cobertura). Conferir a sessão real (`GET /api/sessions/<nome>` no WAHA).
   - D + parar/subir containers < ~3 min: janela simples, nada se perde.
   - Maior: avisar a equipe; o que o WAHA não conseguir entregar depois das tentativas não é reenviado (a doc do WAHA não descreve fila de
     reentrega) e o OMNIRA não tem importador de histórico 1:1 — recuperar à mão pelo WAHA (`GET /api/{session}/chats/{chatId}/messages`
     com `filter.timestamp.gte/lte` da janela) ou aumentar antes as tentativas da sessão (configuração do WAHA, a confirmar na doc da versão).
   - Meta Cloud API reenvia por até 7 dias ("Meta retries delivery with decreasing frequency until the request succeeds, for up to 7
     days", developers.facebook.com/docs/whatsapp/cloud-api/guides/set-up-webhooks); duplicatas são absorvidas pela deduplicação do intake.
4. **Antes da janela:** backup fresco e verificado (`scripts/backup-omnira-db.sh` como usuário `omnira`, ver deploy recipe); imagens novas
   carregadas e tagueadas; fora do minuto do backup horário (o `pg_dump` segura lock e faria a migration esperar).
5. **Janela:**
   ```bash
   docker compose stop api worker          # ingestão e envio param; webhooks recebem erro e o provedor reenvia (item 3)
   docker exec omnira-postgres psql -U omnira -d omnira_dev -tAc \
     "SELECT pid, usename, application_name, state FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid()"
   # nada de api/worker/backup na lista; se houver, esperar ou encerrar antes
   docker compose run --rm -e PGOPTIONS="-c lock_timeout=10s -c statement_timeout=30min" migrate
   docker compose run --rm --entrypoint /bin/sh migrate /tools/migrate-sql.sh status | tail -3   # último = alvo da release
   docker compose up -d --no-deps --no-build --force-recreate api worker   # esperar healthy
   ```
   `lock_timeout` faz a migration falhar em 10 s (em vez de enfileirar tudo atrás dela) se algo ainda segura a tabela; `statement_timeout`
   corta uma instrução que passe muito do ensaio (ajustar para ~2× o tempo do ensaio). Falhou: a migration em curso foi desfeita inteira, as
   anteriores ficam aplicadas (`status` mostra até onde foi); corrigir a causa e repetir o `run --rm migrate` (idempotente). A api nova só sobe
   com o ledger no alvo; a antiga não deve subir num schema parcial — ou se completa para frente, ou se desce com os downs em ordem inversa
   (`migrate-sql.sh down <versão>`, um por vez; o down da 000219 recusa se não puder devolver uma linha) ou se restaura o backup.
6. **Enquanto parado:** envios já enfileirados ficam no banco (`status='queued'` + `outbox_events`) e no stream JetStream `OMNIRA_JOBS` (arquivo,
   `MaxAge` 7 dias); saem quando o worker volta. Atendentes não conseguem enviar (api parada).
7. **Depois:** `curl` do health da api; contagem de `queued` caindo; backlog NATS drenando; log do migrate com a linha
   `000219: N capture rows promoted` (0 em produção hoje: ainda não há conversa de grupo); primeira mensagem real de cliente chegando
   (conferida pelo dono, nenhum agente manda mensagem real).

## Restore
Seguir `DISASTER-RECOVERY.md`.
Nunca declarar backup válido sem teste de restore.
