# Handoff — simplificação e recuperação do produto

Atualizado 2026-12-07 (Claude Code assumiu do Codex). Decisões, domínio, matriz e plano: [product/PRODUCT-RECOVERY.md](product/PRODUCT-RECOVERY.md). Benchmark: [product/MARKET-BENCHMARK.md](product/MARKET-BENCHMARK.md). Handoffs anteriores no histórico Git.

## Onde está

- Branch integradora `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification` (não move entre discos; commits estão no `.git` principal). `origin/main` (`a6782bf3`) mesclado em `3c49dd8d`.
- Sub-branches de fatias (worktrees em `/data/cafegpt/tmp/`): `simp/ingest` (`wt-simp-ingest`, migration 000208), `simp/groupconv` (`wt-simp-groupconv`, migration 000209), `simp/group-messages` (`wt-simp-gmsg`, migration 000210: G2 entrada de mensagens de grupo em `messages`, finalizar grupo, SSE sem vazamento de grupo; ver ADR-0061 "G2"). Integrar na branch integradora só após revisão e testes em Postgres real.
- Patch da tentativa revertida de grupo×ocorrência: `/data/cafegpt/tmp/omnira-208-pg.patch` (não reaplicar: vazava por RLS de INSERT e sessão delegada).
- Nada foi implantado, enviado (push), etiquetado ou executado em produção.

## Decisão

B: refatoração incremental. Grupo vira conversa `kind='group'` (não pilha paralela). Workspace único = operação `(tenant, acting)` explícita por aba sobre a API `/tenants/{t}` + `X-Omnira-Acting-As`; pilha `/hubs/{hub}/inbox` sai após paridade.

## Feito e verificado

- `0d21fe20` `GET /me/operations` (flag `OMNIRA_WORKSPACE_OPS_ENABLED`, off). Teste em Postgres real, modo `enforce`: `scripts/test-integration-one.sh ./internal/hub/adapters TestMyOperations` PASS.
- Vitest completo: 1347/1347 PASS.
- Codex (antes): WAHA lab sem chave fixa; grupo sob limite de disco → 503; contexto delegado explícito preservado; retries WAHA configurados para sessões novas.

## Pendências e riscos conhecidos

- Chave de criptografia do Compose lab exposta no histórico: rotação exige plano de recriptografia; não rotacionar produção sem ordem.
- Meta: mensagem de grupo seria ingerida como 1:1 (parser ignora grupo).
- Perdas silenciosas: `@lid` sem `SenderAlt` e tipos não suportados → 400 (fatia G0 trata); outbox em quarentena sem alerta.
- CRM `CreateContact` HTTP dentro da transação de ingestão pode duplicar contato no CRM em reentrega.
- Jornadas E2E reais (telefone, WAHA, ERP) não executadas; IXC sem validação real.

## Próximo passo executável

1. Revisar e integrar `simp/ingest` e `simp/groupconv` (diff, testes Postgres, revisão independente).
2. W2: Workspace por operação no frontend (`?op=`, `api(op)`, chaves de cache com operação, sem reload) atrás de flag.
3. G2b: envio ao grupo pela entrega comum (G2 entrada + finalizar feitos em `simp/group-messages`; frontend do grupo no inbox é outra fatia).
