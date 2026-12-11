# OMNIRA Copiloto — release candidate e procedimento de homologação real (CP.09)

**Estado: PREPARADO, NÃO PUBLICADO.** Nada foi enviado, mesclado na main, etiquetado, implantado ou alterado em produção. Complementa (não substitui) `docs/product/COPILOT-HOMOLOGATION.md` (matrizes, medições, GO/NO-GO, seção 14), `COPILOT-GEMINI-PROVIDER.md` §6, `docs/ops/K3G-CRM-HOMOLOGATION.md`, `docs/ops/COPILOT-WHATSAPP-HOMOLOGATION.md` e `docs/ops/HOMOLOGATION-ENV.md`. **Não existe mecanismo novo de deploy:** usa-se o módulo de atualização existente (`docs/release/runbooks/`, `updatectl`) e a receita de deploy do host (build de worktree limpo, `docker save/load`).

## 1. Candidato
| Item | Valor |
|---|---|
| Branch integradora | `integ/omnira-copilot-ops-readiness` (fast-forward local da branch CP.09; a branch original `feat/omnira-copilot-product-experience` é preservada) |
| Commit candidato | o tip de `integ/omnira-copilot-ops-readiness` após o fast-forward (`git rev-parse integ/omnira-copilot-ops-readiness`; o hash vai no relatório de entrega — um documento não pode conter o hash do próprio commit) |
| Último commit com gate completo | `b93ef6b2` (código de produto idêntico ao candidato, exceto o que 14.11 do documento mestre lista) |
| Base | `fdcc712e` (CP.08); `950514ce` = main atual |
| Estabilização operacional (2026-12-11) | branch `fix/omnira-operational-readiness` sobre `c3c4d79a`: R9 sistêmico (§16.2 do documento mestre), CJ27 (`evidence-cj27.md`), portão de legal hold, `idle_in_transaction_session_timeout` só em homologação. Código testado em `d9bbd4d7` (o commit final só acrescenta documentação). **Mesclar na integradora é local e a pedido; nada foi enviado/etiquetado/implantado** |
| Estado | Implementado + Testado + Homologado em laboratório. **Não** homologado com fornecedor real; **não** aprovado visualmente; **não** liberado em piloto/produção |

## 2. Migrations (relativas à main `950514ce`: 000208–000244; as do Copiloto são 237–244)
Todas têm `down`. Aplicar na ordem, **antes** de subir o binário novo. Observação: 243 é só `pg_notify` e 244 uma coluna nova; a compatibilidade do binário **antigo** com o esquema novo (necessária para um rollback só do binário) **não foi testada** — testar no ensaio antes de depender dela. Conferir o ponto de partida do destino em `schema_migrations` (não consultado aqui: produção não foi tocada).
| # | Nome |
|---|---|
| 000208 | operational_communities |
| 000209 | community_classification |
| 000210 | community_user_preferences |
| 000211 | wa_group_reading_state |
| 000212 | group_conversations |
| 000213 | group_conversation_messages |
| 000214 | tenant_agent_group_read |
| 000215 | group_conversation_send |
| 000216 | service_sessions_group_flag |
| 000217 | hub_group_scope |
| 000218 | service_receipts_acting_scope |
| 000219 | hub_contract_queue_scope_modes |
| 000220 | hub_delegate_completes_tasks |
| 000221 | group_author_for_delegate |
| 000222 | group_messages_single_store |
| 000224 | group_guard_once_per_statement |
| 000225 | membership_invitations_insert_system |
| 000226 | ticket_create_attempt_reconciliation |
| 000227 | message_special_content_types |
| 000228 | quick_replies |
| 000229 | hub_grant_serving_backfill |
| 000230 | device_session_second_factor |
| 000231 | ai_budget |
| 000232 | flow_http_destinations |
| 000233 | case_tickets_and_status_events |
| 000234 | ticket_external_note_attempts |
| 000235 | ticket_followup_files |
| 000236 | ticket_followup_reads |
| 000237 | copilot_workspace |
| 000238 | copilot_use_permission |
| 000239 | retention_policy |
| 000240 | retention_media_sweeps |
| 000241 | copilot_delegated_access |
| 000242 | retention_media_explicit |
| 000243 | hub_access_change_signal |
| 000244 | copilot_message_blocks |

## 3. Configuração e feature flags (TODAS desligadas por padrão no código)
| Variável | Padrão | Efeito |
|---|---|---|
| `OMNIRA_COPILOT_ENABLED` | vazio/false | Copiloto base (pré-existente) |
| `OMNIRA_COPILOT_WORKSPACE_ENABLED` | **false** | painel do Copiloto no Workspace do Tenant |
| `OMNIRA_COPILOT_DELEGATED_ENABLED` | **false** | uso por agente do Hub (precisa da chave `copilot.use` e, para assumir, `conversation.claim`) |
| `OMNIRA_COPILOT_MEDIA_ENABLED` | **false** | análise multimodal (imagem/PDF/áudio/vídeo curto), com limites `OMNIRA_COPILOT_MEDIA_*` |
| `OMNIRA_COPILOT_CRM_CONCURRENCY`, `…_ASK_TIMEOUT_SECONDS`, `…_TIMEOUT_SECONDS` | ver `config.go` | limites por processo |
| `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST` | — | **obrigatória** em homologação com WhatsApp real |
| `OMNIRA_RETENTION_MEDIA_FROM_POLICY` + política por tenant | — | só se o dono ativar retenção (180 dias na K3G); **nada ativado** |
| `MEDIA_BACKUP_PRUNE` | **off** | a poda do backup só roda com o valor exato `on` (**não ligar**; ver 14.7) |
| `MEDIA_BACKUP_RETENTION_DAYS`, `MEDIA_BACKUP_RETENTION_DAYS_BY_TENANT` | 90 / vazio | só têm efeito com a poda ligada |
| Navegador | — | `omnira.copilot.panel=1` e `omnira.copilot.delegated=1` (localStorage) só na homologação |
Ligar **uma chave por vez**, com `GET …/copilot/status` = `ok`; desligar uma chave remove a função **sem** migration down (14.4/seção 10 do documento mestre).

## 4. Instalação, atualização, rollback, backup
- **Primeira instalação / atualização:** módulo de atualização existente — `docs/release/runbooks/01-primeira-instalacao-agente.md`, `02-release-e-promocao.md` (manifesto, canais `dev → candidate → stable`) e `06-aprovacao-producao.md`. Receita do host de destino: memória `deploy-recipe-destination-host` (build **de worktree limpo**, `docker save/load`, host canônico, cadeia NPM). Ordem: backup → migrations 237–244 → api+worker+web da **mesma árvore** → `docker compose` com `stop_grace_period: 45s` (já no `docker-compose.yml`) → conferir saúde (`/healthz`, `scripts/homologation/status.sh` no ambiente de homologação) → chaves **desligadas**.
- **Rollback:** (a) desligar as chaves (instantâneo, sem perda); (b) rollback do módulo de atualização (`03-rollback-e-recovery.md`); (c) só em último caso, migrations `down` 244 → 243 → … (as tabelas do Copiloto são privadas por RLS; derrubá-las apaga o histórico do assistente).
- **Backup:** `scripts/backup-*.sh` existentes (ver `docs/ops/BACKUP-CLOUD.md`). **Banco:** política independente. **Mídia:** `scripts/backup-omnira-media.sh` copia e verifica; **a poda está desligada** (14.7); acompanhar `backups/omnira_media/storage-growth.tsv` e o aviso de disco ≥ 85 %. Restaurar um dump real em ensaio: `scripts/homologation/restore-rehearsal.sh`.

## 4A. Pré-requisito verificável: backup de mídia x legal hold (HML.05; migration 239)
**Risco:** a `main` ainda tem o `scripts/backup-omnira-media.sh` ANTIGO (`find -mtime +N -delete`, sem noção de hold). Depois da migration 239 (`retention_legal_holds`), esse script poderia apagar a cópia de uma evidência retida. Só o script novo (poda com lock consultivo, `HELD_PATHS`, `storage-growth`, alerta 85 %) é seguro, e **mesmo ele fica com `MEDIA_BACKUP_PRUNE=off`** (decisão do dono).
**Como o processo de atualização existente bloqueia (sem módulo novo):** `scripts/backup-media-prereq-check.sh` (somente leitura) é chamado por `omnira-updatectl start` e `reconcile`, pelo `MigrateRunner` do `omnira-update-agent` (`apps/updatectl/mediagate`) e por `updatectl rollback`, para toda release cujo alvo de migrations seja >= 239. Sem bypass; qualquer dúvida (arquivo ilegível, script de checagem ausente) = **BLOQUEIA**. Exige, tudo verificável: (1) script instalado no caminho configurado é o novo (marcador `MEDIA_BACKUP_CONTRACT>=2`, `--self-check`, sha256 igual ao da release); (2) o agendamento (crontab/cron.d/systemd entregues como ARQUIVOS) aponta exatamente para ele; (3) `MEDIA_BACKUP_PRUNE` efetivo = `off` em toda fonte (linha do cron, env files, `EnvironmentFile=`); (4) nenhum script antigo executável restante no diretório agendado/instalado; (4b) **todo** comando agendado é verificado, não só os com nome de backup de mídia: script legível (e o que ele chama/`source`, 2 níveis) que referencia as raízes do backup de mídia **e** apaga (`-delete`, `rm`, `rclone delete|purge|sync`) BLOQUEIA, assim como a própria linha do cron; comando ilegível/binário/não resolvido fora de `/usr/bin|/bin|/usr/sbin|/sbin` BLOQUEIA (`cannot verify`) salvo declaração auditável em `MEDIA_PREREQ_UNRELATED_CMDS` (`<caminho> <sha256>`, invalidada se o arquivo mudar; ex.: `backup-omnira-db.sh`, depois de lido); (4c) o `MEDIA_SRC` efetivo do job é lido do agendamento e comparado: origem ausente, sem permissão, divergente ou conflitante BLOQUEIA, e origem vazia só vale após leitura bem-sucedida; (5) disco externo montado e < 85 %, backup recente (marcadores `.external-last-ok`/`.cloud-last-ok`), alerta de 85 % presente no script; (6) rollback: o script antigo não volta e a poda continua off.
**Ordem segura (alvo):** (a) no host de destino, rodar a lista read-only de `docs/release/runbooks/02-release-e-promocao.md` §3A e `updatectl media-prereq` — **antes de qualquer outra coisa**; (b) instalar o script novo (checkout da release), apontar o cron para ele, retirar/`chmod -x` o antigo; (c) `media-prereq` = PASS; (d) só então `updatectl start` (a migration 239 é aplicada pelo agente, que reconfere antes do `Up`); (e) depois: conferir `storage-growth.tsv` e o alerta. **Nunca** ligar `MEDIA_BACKUP_PRUNE=on` sem ordem do dono (a poda durável no banco ainda não existe).
**Rollback:** `03-rollback-e-recovery.md` §1A. O rollback do motor só reinstala digests (nunca scripts do host); o risco é o operador reverter `scripts/` por checkout de tag antiga. `updatectl rollback` reexecuta a checagem em modo `rollback` e **bloqueia** se o script antigo estiver agendado/presente ou a poda estiver on.
**Provas (sem produção):** `scripts/test-backup-media-prereq.sh` (93 verificações; falha no estado antigo com `--against-old`), `go test ./apps/updatectl/...`. **Não provado aqui:** o estado real do host de destino (script instalado, cron, disco) — só os comandos read-only do runbook respondem.

## 5. Nginx e dimensionamento PostgreSQL
- **Nginx público:** aplicar `deploy/nginx/omnira-copilot-timeouts.conf` (150 s **só** nas duas rotas do Copiloto; o container `web` já tem o equivalente, provado por `scripts/test-web-nginx-copilot-timeout.sh`). Nunca expor `/internal/*`. **Não aplicado em produção.**
- **PostgreSQL:** fórmula e exemplo em 14.9 (pool **por processo**; +1 conexão `LISTEN` por api e por worker, fora do pool; outros serviços; reserva administrativa; `max_connections`). Não usar `pool_max_conns` como capacidade do servidor.

## 6. Dependências externas (nenhuma exercitada de verdade ainda)
Gemini (projeto pago + chave), K3G CRM (credencial dedicada), WAHA de homologação + número/grupo de teste, WhatsApp Oficial (Meta Cloud API; `docs/ops/META.md`) quando houver ambiente, Keycloak, ClamAV, Google Drive (backup cifrado), Nginx público.

## 7. Procedimento de homologação real (em ordem; parar no primeiro "abortar"; guardar capturas + `evidence.sh <passo>`)
**Onde entregar as credenciais (nunca pelo chat):** diretório `/data/cafegpt/omnira-hml/` (modo 700, fora de qualquer repositório; já contém `stack.env`): `gemini-homol.key` (modo 600; a chave do projeto **pago**) e `crm-homol.token` (modo 600; token do CRM de homologação). Eu leio o arquivo e repasso o valor ao `stack.env` com `hml_set` (o valor nunca vai a linha de comando, log ou chat); o `preflight.sh` recusa modo ≠ 600 e caminho dentro de repositório. Números/grupo/participantes do WhatsApp **não são segredos**: ficam na allowlist (`OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST`).
**Estado do ambiente:** a configuração do `omnira-hml` existe em `/data/cafegpt/omnira-hml/stack.env` (criada em 2026-12-09), mas a pilha **não está no ar** e **não** foi reconstruída com esta árvore. Subir só quando as credenciais chegarem: `scripts/homologation/up.sh` (constrói da árvore atual, migra, semeia, roda `status.sh`), depois `up.sh apply` após editar o `stack.env` (flags do Copiloto, allowlist, modelo/preços/teto do Gemini) — **uma chave por vez**.
**Ambiente:** `omnira-hml` (`scripts/homologation/up.sh`, `status.sh` PASS) com **esta árvore**, `OMNIRA_ENV` ≠ production, banco/NATS/mídia próprios, **sem dados reais de cliente**. Tudo sintético.
1. **Gemini** (`COPILOT-GEMINI-PROVIDER.md` §6): chave em arquivo modo 600 (**você me informa só o caminho; nunca pelo chat**); modelo configurável (recomendado `gemini-3.5-flash-lite`); `ai_model_prices` ≥ preço do dia; `ai_budget_limits` com `max_cost_usd = 10` **só após sua autorização expressa**. Executar `scripts/e2e-journeys.sh --copilot --real-gemini` e depois, no `omnira-hml`: (a) perguntas sobre o contexto; (b) **function calling** (consulta de chamados, empresa, histórico) com **fontes**; (c) **análise multimodal** (imagem, PDF, áudio, vídeo curto sintéticos); (d) **preparação de ações** (proposta → nada gravado até a confirmação humana); (e) consumo medido ≤ teto e coerente com o faturamento.
2. **K3G CRM** (`K3G-CRM-HOMOLOGATION.md`): credencial **dedicada de escopo mínimo** — leitura: empresas/contatos, chamados, timeline, anexos; escrita: criar chamado, alterar status, nota/follow-up na timeline, enviar anexo ao chamado; **sem** usuários, dispositivos, financeiro, nem outros ERPs. Validar no navegador: identificação da empresa; histórico de chamados; **criar** chamado; consulta; timeline; follow-up; anexos; **alteração de status**; reconciliação ("Conferir no CRM"); acesso **delegado pelo Hub** (claim → responder → revogar). As permissões da chave sobre `timeline`/`attachments` **não estão provadas** (confirmar no CRM de homologação). Não implementar IXC/SGP/MikWeb/HubSoft.
3. **WhatsApp (WAHA)** (`COPILOT-WHATSAPP-HOMOLOGATION.md`, W1…): WAHA de homologação pareado a **número de teste**; **grupo exclusivo** com **2 participantes autorizados**; `OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=<grupo>@g.us,<+E164 A>,<+E164 B>` e mais nada; agente **Tenant** e agente **Hub** (preset `copiloto`). Validar atendimento **privado** e **em grupo** com texto, **áudio, imagem, documento e vídeo suportado**; fluxo **WhatsApp → OMNIRA → Copiloto → K3G CRM**; análise multimodal no Workspace do Tenant e no do Hub. Nenhuma mensagem a cliente real.
4. **WhatsApp Oficial (Meta Cloud API):** **BLOCKED_EXTERNAL** até haver número/app de teste e credenciais por conexão (`docs/ops/META.md`: webhook assinado, janela de 24 h, `uncertain` sem reenvio). Repetir os passos de texto/mídia recebida/estado de entrega e o Copiloto sobre a conversa Oficial.
5. **Aceite:** invariantes (privado, com fonte, nada gravado sem confirmação, injeção inerte, revogação fecha o painel e recusa o agente), **R9 e CJ27 sem recorrência** (14.11/14.16), consumo Gemini ≤ teto, nenhum dado fora da allowlist.

## 8. GO / NO-GO por ambiente
| Ambiente | Decisão |
|---|---|
| Desenvolvimento / worktrees | **GO** |
| Homologação **sintética** (simuladores) | **GO** (feita: gate b93ef6b2) |
| Homologação interna com **Gemini real** (Free Tier, dados sintéticos) | **GO técnico (2026-12-11): 23/23 jornadas na árvore congelada `2f7cd248`; integrado localmente em `integ/omnira-copilot-ops-readiness` = `274fd2e0`** (`COPILOT-HOMOLOGATION.md` §17.8); revogação em voo corrigida, concisão e dBm corrigidos, Codex 4 rodadas sem CRITICAL. **NO-GO para dados reais**: chave Free Tier e a mesma da produção (`GEMINI-FREE-TIER-OCCURRENCE-2026-12-11.md`); liberar só com projeto pago, termos de dados e chave PROD separada, sem fallback automático. |
| Homologação interna com CRM/WhatsApp **reais** (`omnira-hml`) | **NO-GO até** credenciais + participantes (14.15); worker de saída ainda não medido com WhatsApp real |
| Piloto interno | **NO-GO** até a homologação real (credenciais) passar e a aprovação visual do dono. **R9 e CJ27 deixaram de ser impeditivos** (corrigidos e provados; ver §16 do documento mestre). Pendências aceitas como risco residual: §16.8 |
| Produção | **NO-GO** (nada implantado; chaves desligadas; poda do backup desligada por decisão do dono; legal hold: o portão de pré-requisito do processo de atualização bloqueia a implantação com script de backup incompatível (§4A), mas **o host de produção não foi inspecionado**; ordem explícita necessária para push/merge/tag/deploy) |

## 9. Integração final e decisões do dono (2026-12-11)
- **Candidato integrado:** `integ/omnira-copilot-ops-readiness` = `eaab64a5` (fast-forward local autorizado; branch de correção preservada; sem push/main/tag/deploy). Ciclo técnico Copiloto + Gemini real com dados sintéticos: **ENCERRADO**.
- **Planejado, não aplicado:** retenção 60 d padrão / 180 d K3G / backup de mídia K3G 210 d por tenant (sem 210 d global), legal hold até liberação formal, derivados com política própria; Nginx `proxy_read_timeout 150s` só nas rotas do Copiloto (validar limites internos/streaming/cancelamento antes). Poda de backup OFF; nenhuma exclusão.
- **Bloqueadores para dados reais (inalterados):** HIGH de revogação do membro direto (não aceito definitivamente), credencial Gemini Free Tier/desconhecida, separação LAB/PROD com chave PROD paga própria.
- **Próximo:** homologação operacional K3G CRM + WhatsApp + worker de saída + avaliação humana do Workspace + preparação do piloto interno K3G (`AI_HANDOFF.md`, bloco "Encerramento definitivo").
