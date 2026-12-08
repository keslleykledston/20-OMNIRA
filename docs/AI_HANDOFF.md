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

## Continuidade — complemento comercial e validação real

- Missão ampliada explicitamente: SaaS competitivo; K3G é validação H1, não limite funcional. H2 competitividade ISP; H3 expansão. Benchmark obrigatório em andamento, antes de finalizar arquitetura-alvo. Não eliminar capacidades maduras por simplificação.
- Estado confirmado: branch e commit 768cbc43 preservados; trabalho contínuo no mesmo worktree.
- PostgreSQL real descartável: 10 testes `TestHubRLS_` passaram, incluindo direto/delegado, revogação e escopo de fila. Resultado temporário `/tmp/omnira-rls-result.md`; não prova banco implantado ou revogação realtime.
- Investigação de ingestão distingue opt-in de classificação: associação empresarial não condiciona armazenamento de grupo habilitado. Manter exclusão deliberada; ingestão automática de grupos desconhecidos violaria escopo autorizado da conexão de uso misto.
- Correção em andamento: limite de armazenamento de grupos confirmava evento sem persistência. Agora verifica grupo habilitado primeiro e retorna erro ao webhook para 503/retry, sem marcar dedup. Testes com banco em andamento. Retry do provedor é limitado; indisponibilidade prolongada ainda requer recuperação operacional.
- Workspace: reload não pode ser removido isoladamente. Mutações/callbacks relêem tenant do localStorage, compartilhado entre abas; cancelamento React Query não cobre axios/mutations. Fixar contexto por operação e coordenar abas antes de eliminar reload. Sem patch parcial inseguro.

## Entrega intermediária preservada — execução e ambiente

- Direção B, refatoração estrutural incremental, registrada em `docs/product/PRODUCT-RECOVERY.md`; benchmark de nove plataformas com matriz e fontes em `docs/product/MARKET-BENCHMARK.md`. Não é paridade comercial validada.
- Commits após baseline: 768cbc43 (credenciais Compose), 0e6df3cc (capacidade grupos), a952b69a (callbacks tenant), a5097cd2 (teste fuso), c644bb3a (benchmark/direção/rotação), 4f580777 (retry WAHA explícito), 3ce52b24 (dedup antes do limite).
- PostgreSQL descartável antes da degradação: 10 testes Hub/RLS, 7 servicectx e 2 testes de intake passaram. Último ajuste dedup-sob-cap ainda requer execução real; container ficou bloqueado ao iniciar e tentativa local foi encerrada sem tocar outros projetos.
- WAHA: novas sessões têm retry linear/2s/15, teste de contrato passou. Sessões existentes não foram atualizadas; retry limitado não garante recuperação de indisponibilidade prolongada.
- Frontend: 7 testes dos componentes alterados e TypeScript passaram. Falha de horário reproduzida em fuso local e ausente em UTC; corrigida expectativa, arquivo com 33 testes passou em America/Manaus.
- Reexecução completa posterior: 1315 passaram, 31 falharam em 14 arquivos (1346 total). Log `/tmp/omnira-vitest-final.log`; há timeouts e elementos não encontrados, causa ainda não isolada. Host reportou load >150 simultaneamente; isso não prova que todas falhas sejam ambientais. Não declarar suíte verde.
- Segurança: plano preparatório de rotação em HOST-MIGRATION-RUNBOOK, sem ferramenta de recriptografia validada nem operação remota. Corrigido comentário que subestimava dependência dos imports da chave mestra.
- Em andamento: migration 208 e extensão manual grupo->ocorrência pelo mesmo servicectx, sem IA e sem frontend. Permissão group.read + service.create, FK tenant, origem imutável; Hub de grupos ainda não suportado. Revisão exigiu rejeitar grupo+sessão e vínculo posterior para não expor grupo via sessão delegada. Não considerar migration validada sem testes reais e drill rollback.
- Próxima retomada: verificar estado Git e arquivo de teste `group_case_integration_test.go`; executar PostgreSQL isolado migration208, testes RLS/HTTP/concorrência/replay legado e negativos; completar contrato OpenAPI; integrar superfície manual no grupo; resolver autorização delegada por grupo antes de expor ao Hub. Depois enfrentar transição reativa do workspace e jornadas reais.
- Não houve merge, push, PR, implantação ou mudança em dados reais. Worktree original preservado.
- Fatia WIP final: testes Go com `GOMAXPROCS=2 go test -p 1 ./internal/groups/adapters ./internal/channels/adapters/waha ./internal/servicectx/...` passaram; testes condicionais de banco não executaram. Antes de aceitar 208, adicionar SQL adversarial (cross-tenant, INSERT Hub, vínculo posterior por SQL), HTTP/OpenAPI e up/down/up. Scripts bloqueados foram encerrados somente pelos identificadores exclusivos desta missão; não houve limpeza de recursos de outros projetos.
