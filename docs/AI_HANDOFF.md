# Handoff — auditoria de simplificação do produto

Atualizado em 2026-12-07. Branch `refactor/omnira-product-simplification`, baseline `950514ce`; `origin/main` contém `a6782bf3` adicional. Trabalho isolado em worktree; não integrar sem reconciliar mudanças paralelas. Handoff anterior preservado no histórico Git.

## Objetivo e diagnóstico inicial

Produto: atendimento privado e em grupos, incluindo operação própria e delegada com isolamento de organizações. Avaliação ainda parcial: backend Go já é monólito modular, não há justificativa demonstrada para reconstrução integral. Preferir refatoração incremental após validar dados e fluxos reais.

- `migrations/000057*` criou grupos e mensagens de grupo separados de conversas por premissa de que grupos não tinham fila ou ticket; essa premissa conflita com novas jornadas. Preservar histórico e autores em qualquer consolidação.
- `internal/hub/adapters/http.go` possui caminhos separados para caixa e mensagens delegadas; `internal/hub/application/authorization.go` valida associação, contrato, grant e escopo. Unificação deve preservar verificação e RLS.
- `web/src/pages/ConversationsEntry.tsx` recarrega aplicação ao alternar contexto; caixas Hub e tenant têm implementações separadas. Investigar isolamento de estado antes de mudar.
- `internal/channels/adapters/waha/webhook.go` descarta mensagens de grupos não habilitados. Avaliar impacto operacional antes de alterar ingestão.
- Conector IXC declara falta de validação real. Testes unitários não demonstram operação externa, RLS nem E2E.
- `docs/architecture/HUB-VERIFICATION-STATUS.md` contém registros de datas distintas; confirmar ambiente antes de inferir estado atual. `docs/AI_WORKFLOW.md` não existe no baseline.

## Alteração e segurança

`docker-compose.prod.yml` descreve stack de laboratório com autenticação mock, apesar do nome. Chaves WAHA fixas substituídas por `OMNIRA_WAHA_API_KEY` e `WAHA_API_KEY` obrigatórias; segunda variável é o hash conforme `.env.example`. Compose validado com valores fictícios, sem iniciar containers. Credenciais anteriormente versionadas devem ser consideradas expostas e rotacionadas no ambiente apropriado. A chave de criptografia fixa no mesmo arquivo também está exposta; não trocar sem plano de recriptografia e recuperação, pois dados existentes podem depender dela. Não houve alteração de produção.

## Validações e próximos passos

- Auditoria paralela: testes unitários de Hub, tenancy, canais, grupos e conectores passaram; 71 testes selecionados de frontend passaram. Não provam integração real.
- `go test ./...` passou no worktree. Build frontend passou no checkout original. Vitest completo: 1343 passaram, 1 falhou em `PlatformReleasesPage.test.tsx:885` (expectativa de data/hora); causa não investigada. Não confundir testes com validação E2E.
- Prioridade: concluir diagnóstico com inventário e matriz de capacidades; testar banco isolado e jornadas reais; investigar ingestão de grupos, concorrência, revogação realtime e fluxo Hub; desenhar migração aditiva antes de consolidar modelos.
- Não foram realizadas migrations, implantação, push, PR ou operações no banco de produção. Não há evidência suficiente para declarar cenários P0 aprovados.
