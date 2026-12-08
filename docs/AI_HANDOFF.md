# Handoff — simplificação e recuperação do produto

Atualizado 2026-12-07 (Claude Code assumiu do Codex). Decisões, domínio, matriz e plano: [product/PRODUCT-RECOVERY.md](product/PRODUCT-RECOVERY.md). Benchmark: [product/MARKET-BENCHMARK.md](product/MARKET-BENCHMARK.md). Handoffs anteriores no histórico Git.

## Onde está

- Branch integradora `refactor/omnira-product-simplification`, worktree `/tmp/omnira-product-simplification` (não move entre discos; commits estão no `.git` principal). `origin/main` (`a6782bf3`) mesclado em `3c49dd8d`.
- Sub-branches de fatias (worktrees em `/data/cafegpt/tmp/`): `simp/ingest`, `simp/groupconv` e `simp/group-messages` (G2, migration 000210) integradas. Integrar só após revisão e testes em Postgres real.
- Patch da tentativa revertida de grupo×ocorrência: `/data/cafegpt/tmp/omnira-208-pg.patch` (não reaplicar: vazava por RLS de INSERT e sessão delegada).
- Nada foi implantado, enviado (push), etiquetado ou executado em produção.

## Decisão

B: refatoração incremental. Grupo vira conversa `kind='group'` (não pilha paralela). Workspace único = operação `(tenant, acting)` explícita por aba sobre a API `/tenants/{t}` + `X-Omnira-Acting-As`; pilha `/hubs/{hub}/inbox` sai após paridade.

## Feito e verificado (commits locais, sem push)

- W1 `0d21fe20` `GET /me/operations`; W2 `4e84a9d9`+`6b32be88` operação por aba e troca sem reload (flag `OMNIRA_WORKSPACE_OPS_ENABLED`). Postgres real (`TestMyOperations`), Vitest, Playwright `e2e/workspace-switch.mock.spec.ts` 3/3, revisão independente Claude sem CRITICAL/HIGH.
- G0 (merge `c93b2a46`, migration 000208): `reading_state`, captura de pendentes por empresa (`group_pending_capture`, off), WAHA privado 202 para `@lid` sem número e tipo não suportado.
- G1 (merge `738a5e73`, migration 000209, ADR-0061): conversa `kind='group'`, RLS RESTRICTIVE `group.read`, Hub bloqueado, guardas de automação/envio, `POST .../groups/{id}/attendance` (flag `OMNIRA_GROUP_CONVERSATIONS_ENABLED`, off); `72e2c698`/`493ac32f` DTO e botão "Abrir/Ver atendimento".
- `6afb5813` teste instável do webhook externo corrigido. Vitest completo 1358/1358.
- Meta: mensagem de grupo (`messages[].group_id`, Groups API) agora é reconhecida e descartada com métrica `omnira_meta_group_messages_skipped_total`, em vez de virar conversa 1:1 com o participante.
- Outbox em quarentena: métrica `omnira_outbox_quarantined_total`, log com id/motivo e alerta `OutboxQuarantined` (docs/ops/HUB-ALERTS.md).
- Integração em Postgres real na árvore `5a8f93d0` (antes da G2): groups, intelligence, inbox, waha, routing/engine, worker/delivery, servicectx, flows, external, outbox, platform/httpserver ok; hub/adapters ok isolado (256 s, carga ~15; estoura o timeout de 10 min no conjunto sob carga ~40 — `TIMEOUT=40m scripts/test-integration-one.sh`).
- G2 (merge, migration 000210): mensagens de grupos `enabled` copiadas para `messages` com autor (flag de grupo), backfill de 200, finalizar grupo sem contato, RLS em `messages`/`message_media*`/`conversation_closures`, SSE e sinal do Hub sem eventos de grupo para quem não tem `group.read`. Com a flag ligada, a aba Grupos e a visão de IA de grupo perdem a mídia das mensagens copiadas até G3.
- Mock Playwright: 10 specs falham iguais antes e depois desta branch (pré-existente, não investigado).

## Pendências e riscos conhecidos

- Chave de criptografia do Compose lab exposta no histórico: rotação exige plano de recriptografia; não rotacionar produção sem ordem.
- Perdas silenciosas restantes: Meta ignora location/contacts/reactions com 200; lote Meta com vários números atribuído ao primeiro.
- CRM `CreateContact` (internal/inbox/application/inbound.go ~236) roda dentro da transação de ingestão. Reentrega simples não duplica (busca por telefone antes de criar). Duplica só em: duas mensagens simultâneas do mesmo contato novo, ou timeout depois de o CRM criar. Também segura a transação durante HTTP. Correção: sincronizar fora da transação (job via outbox, com chave de idempotência se o CRM aceitar). Não feito: muda contrato com sistema externo.
- Jornadas E2E reais (telefone, WAHA, ERP) não executadas; IXC sem validação real.

## Próximo passo executável

1. Revisão Codex da G2 e retroativa (W2, G0, G1, Meta, outbox).
2. G2b: tela da conversa de grupo na inbox (autor por mensagem, composer bloqueado até o envio) e envio ao grupo.
3. Gate de integração completo na árvore final (não rodar enquanto a árvore muda: o banco-modelo é migrado no início).
4. Decisão do dono: `tenant_agent` recebe `group.read`? (hoje só supervisor/admin atendem grupos).
5. Benchmark de custo das políticas RLS de grupo nas tabelas `service_*` antes de produção.
