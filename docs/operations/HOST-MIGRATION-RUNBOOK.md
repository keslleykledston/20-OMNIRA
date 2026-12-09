# Migração do OMNIRA para outro host

**Estado em 2026-10-20:** migração operacional concluída; destino é o único escritor da aplicação. Core, Hub BPO, stack Headless, serviços de apoio, backups e verificações recorrentes estão no destino. O tráfego de `omnira.devops.k3gsolutions.com.br` e `auth.devops.k3gsolutions.com.br` passa pelo Nginx da origem até o Nginx remoto com TLS validado. O Nginx externo responsável por `*.k3gsolutions.com.br` e os registros DNS não foram alterados. O HD externo independente está montado no destino por SSHFS restrito e o arquivamento de grupos foi ativado. Dry-run ACME dos domínios do certificado passou. Resta o aceite interativo de login/callback/logout com uma conta de teste autorizada; não foi usado login de usuário real. O host de origem e o HD externo precisam permanecer ligados para cópias externas e arquivamento; se o HD ficar indisponível, o arquivador falha sem apagar as mensagens do banco.
**Escopo:** mover a instalação piloto atual para um host remoto novo, preservando domínio, identidade, conversas, integrações e operação.
**Runbooks relacionados:** [PILOT-RUNBOOK.md](PILOT-RUNBOOK.md), [DISASTER-RECOVERY.md](DISASTER-RECOVERY.md), [MEDIA.md](../ops/MEDIA.md), [KEYCLOAK.md](../ops/KEYCLOAK.md), [BACKUP-CLOUD.md](../ops/BACKUP-CLOUD.md).

## Execução da janela e proxy — 2026-10-20

A origem principal foi pausada para cópia final; os serviços `api`, `worker`, `web`, `waha`, `keycloak` e `nats` permanecem parados. PostgreSQL, Keycloak-Postgres, ClamAV, Valkey e OTel da origem continuam ligados. O destino recebeu dumps finais dos bancos principais, cópia consistente de mídia e sincronização final dos volumes WAHA/NATS, com checksums conferidos. Os bancos principais e privilégios/RLS foram comparados; schema `000168`; Keycloak tem 7 usuários como na origem.

No destino, API, web, worker, WAHA, Postgres, NATS, Valkey, Keycloak, Keycloak-Postgres e ClamAV estão `healthy`; migration saiu com sucesso sem mudanças. O stream NATS principal possui quatro consumers duráveis e nenhum item pendente. WAHA responde com uma sessão `WORKING`. API/web/Auth foram validados internamente; Nginx/TLS privado atende app e auth, com certificado válido e issuer OIDC coerente. Nginx `-t` passa. Não foi executada suíte geral nem tráfego de mensagem real.

Foi necessário adicionar no `docker-compose.override.yml` privado do destino a variável WAHA do provider, mapeada da variável existente usada pela integração OMNIRA. Isso corrige uma configuração vazia sem revelar o `.env`; o override é local, não versionado e com permissão restrita. (2026-12-08: o override versionado virou `deploy/compose/k3g-production.yml`, carregado via `COMPOSE_FILE`; ver `docs/architecture/DEPLOYMENT-NGINX.md` §5.1.)

Conforme orientação do usuário, o DNS HostGator permaneceu apontado para a origem. Os vhosts app/auth da origem foram atualizados para proxy reverso sobre HTTPS ao endereço IPv6 do Nginx remoto, com SNI e validação da CA; backups dos vhosts anteriores foram mantidos. O destino escuta essa porta também no IPv6 e restringe o acesso HTTP à origem por ACL (`allow` do IPv6 `/128` da origem; `deny all`). Não é necessário alterar NAT nem HostGator para esta topologia.

Validação pública via DNS: app e auth redirecionam HTTP para HTTPS (301); HTTPS app retorna 200 e auth 302, ambos com TLS válido; descoberta OIDC responde 200 com issuer esperado; rota API não autenticada retorna 401. `nginx -t` e reload passaram em ambos hosts. A origem mantém seus processos de aplicação parados e funciona somente como proxy; não reativar escritores antigos porque o destino já recebeu eventos e iniciou como escritor único.

**Pós-corte:** o hook `/etc/letsencrypt/renewal-hooks/deploy/20-omnira-remote-cert-sync` na origem propaga certificados renovados por SSH e recarrega Nginx remoto. O Certbot timer está ativo; o smoke manual do hook e o dry-run ACME para `omnira.devops.k3gsolutions.com.br` e `hub.devops.k3gsolutions.com.br` passaram. Os ciclos de backup, cópia externa e nuvem passaram. Falta registrar login/callback/logout interativo com uma conta de teste autorizada.

### Dependências adicionais migradas — 2026-10-20

- A stack isolada `omnira-hl` foi parada na origem sem remover volumes. Compose e `.env` foram transferidos por SSH para `/opt/omnira/private/headless` no remoto (diretório 0700, arquivos 0600); oito volumes persistentes foram copiados para volumes novos. A stack foi iniciada em `/opt/omnira/worktrees/headless-crm` no commit `b3c30a653c8c9b810006459db6b39d1586fe7710`. Migração encerrou com código 0; API/web, bancos, NATS, Valkey, Keycloak, ClamAV, WAHA e Mailpit estão saudáveis. Web e liveness da API respondem 200. Portas publicadas continuam em loopback.
- Collector OTel principal e headless respondem 200 em seus endpoints locais `/healthz`. O estado Docker do collector headless continua `unhealthy` porque a imagem não contém `curl`, usado pelo healthcheck declarado; o collector responde 200 no probe HTTP feito pelo host. Registrar como limitação de healthcheck, não como falha de serviço.
- Whisper foi migrado com o modelo `large-v3-turbo-q5_0`; como o destino não tem GPU NVIDIA, o servidor foi compilado para CPU. O serviço systemd `omnira-whisper` roda com limites de 3 GiB de memória e 400% de CPU, preso ao gateway Docker, sem exposição pública. `omnira-worker` e `omnira-hl-worker` alcançam `/health` no remoto. A transcrição agora usa CPU e poderá ter maior latência que a origem com GPU.
- O serviço Whisper da origem foi desabilitado/parado após validar o endpoint pelos workers remotos; seus arquivos e modelos permanecem no host para rollback. `omnira-hl` também permanece parado na origem e seus volumes originais foram mantidos. Para rollback após novas escritas, reconciliar os dados remotos antes de reabrir writers de origem.
- O llama.cpp local em `tools/ai/` é tooling de Codex/Claude, não dependência do produto, conforme [LOCAL-AI.md](../architecture/LOCAL-AI.md); ele não foi migrado. A feature Hub BPO é parte do core OMNIRA (API/worker/configuração), e foi levada com o core.

### Fechamento operacional — 2026-10-20

- Backups históricos do banco, mídia, estado de mídia e staging de grupos foram copiados para o destino; comparação `rsync -rctn` não encontrou diferenças nos conjuntos importados. Os dados de produção continuam preservados na origem para rollback.
- No destino, um backup novo de `omnira_dev` foi criado com `pg_dump`, copiado para `/opt/omnira/Backup/omnira_dev` e para o HD externo em `/mnt/omnira-backup-external/omnira_dev`; ambas as cópias passaram SHA-256. A cópia criptografada do rclone em `omnira-backup:omnira_dev` passou `cryptcheck`. O dump tem cerca de 6 MB e schema `000168_hub_delegated_attendance_events`.
- O backup de mídia limpa encontrou 143 arquivos; as cópias para `/opt/omnira/Backup/omnira_media`, HD externo em `/mnt/omnira-backup-external/omnira_media` e nuvem cifrada `omnira-backup:omnira_media` passaram as verificações. Os checks de frescor do banco e da mídia retornaram sucesso.
- Cron do usuário `omnira` no remoto executa backup de banco por hora, arquivamento diário de grupos às 03:30 (`America/Manaus`) e verificações de NATS JetStream, WAHA, backup de nuvem, arquivamento, deadman e Hub. O cron root executa backup/verificação de mídia porque os diretórios de mídia são propriedade do UID usado pelos containers. Os dez jobs correspondentes foram removidos do cron da origem após a validação do destino; os outros 19 registros ficaram intactos, e uma cópia privada do crontab anterior foi guardada para rollback.
- A checagem operacional final retornou sucesso para NATS, WAHA (`WORKING`), Hub, backup de nuvem, backup de mídia e deadman. Os quatro agregados de banco (`tenants`, `contacts`, `conversations`, `messages`) conferem entre origem e destino: 3, 164, 202 e 3244. App público e descoberta OIDC retornaram HTTP 200 com validação TLS; API, web, WAHA, Headless API e Whisper responderam em seus endpoints internos.
- O `docker ps` ainda marca os dois collectors OTel como `unhealthy`; o healthcheck da imagem invoca `curl`, que não existe na imagem. Os endpoints `/healthz` dos dois collectors retornaram HTTP 200. Tratar como healthcheck defeituoso da imagem, não como prova de collector indisponível.
- O HD externo independente da origem (`/dev/sda2`, NTFS, 3,7 TB, aproximadamente 2,3 TB livres no check) está exposto ao remoto por SSHFS criptografado. Uma conta SFTP dedicada e sem shell fica presa a um chroot que publica somente três diretórios do HD: `groups`, `omnira_dev` e `omnira_media`. A chave pública do host remoto está autorizada com `restrict`; o host key da origem foi fixado no cliente remoto. A unidade systemd de montagem está habilitada/ativa e sobreviveu a restart com teste de escrita. Os bind mounts da origem só apontam para os diretórios do HD; se o disco faltar, os diretórios de reserva no chroot são somente leitura.
- `archive-wa-groups.sh` está ativo diariamente com `REQUIRE_MOUNTPOINT=1`, `HOT_DAYS=30`, `COLD_MONTHS=12`, `ARCHIVE_DIR=/mnt/omnira-backup-external/groups` e staging local protegido. A primeira rodada passou, marcou e removeu 0 mensagens, purgou 0 arquivos e expirou 0 lotes; marcador `.last-ok` atualizado. Antes da execução, as consultas de escopo também retornaram 0 mensagens elegíveis, 0 lotes pendentes, 0 purgas solicitadas e 0 lotes expirados. Cópia remota e caminho no HD passaram teste de escrita. Não relaxar esses guardrails.
- A unidade remota depende da conectividade SSH privada com a origem e de a origem/HD permanecerem ligados. Em indisponibilidade, os backups locais e cifrados em nuvem continuam; cópia externa ou arquivamento falham fechados. `df` executado sobre SSHFS reporta a capacidade do filesystem visível ao servidor SFTP, não a capacidade real do NTFS; medir espaço livre no host da origem. No check, o HD externo tinha aproximadamente 2,3 TB livres.
- Não houve login interativo com usuário de teste, envio de e-mail ou envio de mensagem WhatsApp. Não foi executada suíte geral. O dry-run de renovação ACME permanece pendente; o hook de sincronização foi instalado e testado manualmente com os certificados atuais.

## Decisão e regra de segurança

O novo host deve ser preparado sem receber tráfego público enquanto o atual continua sendo a única instância gravável. O corte só acontece depois de restaurar e verificar os dados no destino. Durante a migração deve existir **um único escritor** para Postgres, WAHA e consumidores NATS.

O deploy de aplicação (`scripts/deploy.sh`) não migra host nem dados. Este documento não afirma que a infraestrutura está pronta: inventário, cópia, restore e smoke no destino são evidências obrigatórias antes do corte.

Não use `docker compose down -v`, não apague volumes/diretórios de origem e não rode `migrate down`. Migrations são aplicadas para frente pelo serviço `migrate`. Um rollback para o host antigo só é seguro antes de permitir novas escritas no destino. Após escritas no destino, voltar DNS sozinho perde essas alterações; é preciso reconciliar ou restaurar o destino como fonte antes de reabrir a origem.

## Estado observado do destino (2026-10-19)

O alias de administração `omnira-remoto` resolve para `root@131.108.136.134:60022`; o alias recomendado para trabalho é `omnira-dev`, usuário `omnira` sem sudo. Host observado: `onmira-server`, Ubuntu 26.04, x86_64, Docker 29.1.3 e Compose 2.40.3. A raiz tinha 98 GB (29 GB usados); `/opt/omnira` está em LV ext4 separado de 344 GB (4 GB usados no check) e `/opt/omnira-media` contém aproximadamente 25 MB, com 143 arquivos limpos e zero em quarentena.

Já existem checkout `/opt/omnira/20-OMNIRA` em `main` no commit `714c114`, 10 worktrees, bundle Git com 33 refs, imagens Docker carregadas, volumes de duas stacks e quatro dumps lógicos (Postgres OMNIRA, Keycloak principal, Postgres headless e Keycloak headless). As quatro bases foram abertas em containers PostgreSQL temporários isolados (`--network none`), consultadas e os containers de validação removidos. Versão e contagens principais conferem com a origem; os dois Keycloaks têm as mesmas contagens de usuários da origem; o banco headless também respondeu com sua versão de schema. Os logs têm conflitos de role/database default já criados pela imagem, classificados pelo handoff do destino como esperados. Isso comprova leitura básica das bases, mas não substitui gates de aplicação/RLS nem a cópia final. Os arquivos privados estão sob `/opt/omnira/private/`; não copiar seus conteúdos para o repositório.

**Estado de execução isolada:** API, web, Postgres, NATS, Valkey, Keycloak/Postgres e ClamAV estão `healthy`; `migrate` encerrou com sucesso e zero migrations aplicadas. `/healthz` da API e frontend local responderam 200; Nginx/TLS em loopback respondeu 200 para app e auth, OIDC issuer confere, e rota API sintética sem credencial respondeu 401 direto e pelo proxy. Nginx está habilitado no boot, ativo apenas em loopback; usuário confirmou NAT público 80/443 para portas HTTP/HTTPS configuradas no host remoto, ainda sem validação externa. Nginx não foi aberto na interface privada. Worker, WAHA e stack headless continuam desligados. API registrou outbound media desabilitada por permissão negada ao criar diretório no mount read-only; avaliar antes do corte. Certificados Let's Encrypt válidos da origem foram transferidos por SSH para staging, mas são temporários; emitir certificados próprios e configurar renovação no destino antes do corte. A mídia de origem e destino tinha 25 MB, 143 arquivos limpos e zero em quarentena em ambos; não foi feita varredura checksum integral nesta sessão. O handoff do destino registra que volumes persistentes foram copiados enquanto a origem estava ativa; sessão WAHA/NATS exigem janela de quiescência e delta/snapshot final antes de ativar. A montagem atual de `/opt/omnira` foi confirmada; o reboot para validar a persistência no `fstab` continua pendente. Codex e Claude Code estão instalados, mas o login OAuth interativo permanece pendente.

**Origem observada:** hostname `devops.k3gsolutions.com.br`, IP público `131.108.136.133`; os dois registros A atuais (app e auth) apontam para esse IP com TTL observado de 7097 s. Nameservers são HostGator (`ns824/ns825.hostgator.com.br`). Nginx está ativo na origem e os certificados públicos Let's Encrypt estão válidos no momento da inspeção (app até 2027-01-05; auth até 2026-12-25). A origem segue atendendo; API/web/worker e dependências principais estão saudáveis, mas o collector OpenTelemetry principal está `unhealthy`; na stack headless, API e collector também estão `unhealthy` e precisam de decisão antes de migrar essa stack.

O estado descrito aqui vem de inspeção remota, consultas SQL sem dados pessoais e do handoff do destino; **não** constitui gate de RLS/aplicação, validação de integração, validação de cutover nem autorização para mudar DNS.

## 1. Inventário e condições de início

Preencha e guarde este inventário fora do Git, sem copiar valores de segredos para tickets, logs ou chat:

| Item | Origem | Destino | Evidência exigida |
|---|---|---|---|
| OS/arquitetura, Docker/Compose, espaço e memória | a preencher | a preencher | versões e capacidade suficientes para imagens, Postgres, NATS, ClamAV e mídia |
| Checkout, branch e commit implantado | a preencher | commit aprovado | `git status`, SHA; checkout limpo no destino |
| Domínios OMNIRA e Keycloak / DNS TTL | a preencher | IP novo planejado | registros A/AAAA/CNAME e TTL conhecidos |
| PostgreSQL (`omnira_dev`) e roles | container/volume atual | container/volume novo | dump custom + roles; restore isolado conferido |
| NATS JetStream | volume atual | volume novo | streams/consumers e contagens antes/depois |
| Keycloak PostgreSQL, realm, versão e hostname issuer | container/volume atual | container/volume novo | backup restaurado e issuer idêntico |
| WAHA versão, engine, sessões e mídia | container/volume atual | container/volume novo | sessão autenticada e `WORKING` após retomada |
| Mídia OMNIRA limpa | `/opt/omnira-media` ou volume | diretório/volume novo | cópia verificada por checksum; contagem compatível com Postgres |
| Configuração e chaves | `.env`, override e `/etc/omnira` | cofre/arquivos protegidos do destino | nomes presentes, permissões restritas, sem expor valores |
| Nginx, certificados e renovação | `/etc/nginx`, certbot | configuração equivalente | `nginx -t`, certificado válido e timer ativo |
| Cron, timers e alertas externos | usuário `suporte`, systemd | agendamentos reconstruídos | lista de jobs e um ciclo observado por job crítico |
| Integrações externas | Meta/SMTP/ERP/ntfy/Drive/healthchecks | mesmo endpoint/credenciais ou novas | smoke autorizado; nenhum segredo em saída |

**Não iniciar serviços nem cutover** enquanto não houver validação dos dumps já transferidos, acesso às chaves de criptografia e às senhas/credenciais necessárias, confirmação de hostname/issuer e DNS, janela acordada e plano de retorno. O host atual descrito nos runbooks é um piloto com backups horários (RPO de até 1 h), não o alvo de DR de 5 min; comunicar essa perda potencial antes da janela.

### Segredos e identidade

Transferir `.env`, `docker-compose.override.yml`, `/etc/omnira/*`, `~/.config/omnira/rclone-backup.conf` e credenciais do sistema por canal seguro de segredo, preservando permissões mínimas. Não usar Git, argumentos de linha de comando, saída de `docker compose config`, issue, chat ou SCP sem transporte e destino protegidos. Não regenerar `OMNIRA_CREDENTIALS_KEY`, `OMNIRA_SESSION_CTX_KEY`, segredo OIDC, segredo de criptografia de backup ou chaves usadas para cifrar credenciais do tenant: perder ou trocar uma chave pode tornar dados existentes ilegíveis ou invalidar sessões assinadas. Se uma chave foi exposta, tratar como rotação separada com plano próprio.

Confirme que o `OMNIRA_AUTH_ISSUER` continuará byte-idêntico ao issuer público do Keycloak. Mover o Keycloak mantendo o hostname requer transportar seu banco e sua configuração; importar apenas `omnira-realm.json` não migra usuários, sessões nem estado administrativo.

## 2. Preparar o destino sem tráfego público

1. Instalar OS atualizado, Docker Engine e Compose v2; configurar usuário operacional, SSH com chave, firewall e relógio/fuso conforme [TIMEZONE.md](../ops/TIMEZONE.md). Expor externamente somente 80/443 e SSH restrito; portas de Postgres, NATS, Keycloak management e serviços internos ficam privadas/loopback.
2. Clonar o commit de release aprovado (não necessariamente o HEAD local, que pode conter commits ainda não enviados) e conferir `git status --short --branch` e SHA. Não fazer push como parte desta migração.
3. Provisionar `.env` e override com permissões restritas. Comparar nomes de variáveis entre `.env.example` e configuração operacional sem imprimir valores. Validar compose sem divulgar saída que contenha segredos.
4. Configurar diretórios de dados e volumes com owners/permissões corretos: Postgres, NATS, Keycloak Postgres, sessão WAHA, mídia OMNIRA e quaisquer arquivos auxiliares. Não reutilizar nomes/volumes vazios achando que são dados restaurados.
5. Instalar Nginx, os dois vhosts, headers, WebSocket/SSE, limites de upload e TLS válido para `omnira.devops.k3gsolutions.com.br` e `auth.devops.k3gsolutions.com.br`. Preferir DNS-01 para obter os certificados sem apontar o tráfego de produção ao destino; habilitar renovação automática.
6. Subir infra isolada, sem expor o endereço público: Postgres, NATS, Valkey, Keycloak, WAHA, ClamAV e demais dependências que a configuração realmente habilite. Confirmar imagens/versões e healthchecks.
7. Copiar mídia limpa e restaurar o banco Keycloak segundo o método suportado pela versão implantada. Não iniciar API/worker apontando a usuários até o restore do Postgres OMNIRA estar concluído.

## 3. Backup e transferência inicial

Faça inventário de volumes com `docker volume ls` e mounts de cada container; nomes reais podem ser prefixados pelo projeto Compose. Não presuma que todos os dados estão no volume `postgres_data` nem copie um diretório de Postgres enquanto o processo escreve nele.

1. Na origem, verificar saúde e estado atual: API/worker, Postgres, NATS, Keycloak, WAHA `WORKING`, checks de backup, espaço e mídia pendente/quarentena. Registrar horários, contagens, versão de schema e estado das sessões sem coletar PII.
2. Executar `scripts/backup-omnira-db.sh` e `scripts/backup-omnira-media.sh`; confirmar sucesso, metadados, tamanho e cópia em destino seguro. Se a nuvem criptografada for usada, confirmar acesso ao arquivo de configuração e fazer download/restauração do artefato de modo controlado. O disco USB atual não acompanha automaticamente o novo host.
3. Obter também dump das roles PostgreSQL (`pg_dumpall --roles-only`) sem transportar roles privilegiadas indevidas. Aplicar as roles exigidas no destino antes de restaurar o dump do banco. Usar o procedimento e os filtros já provados em `scripts/backup-restore-check.sh`/`docs/audit/GATE-INBOX-WAHA-LAB.md`; confirmar que nenhum role de owner/superuser da origem ganha acesso operacional indevido.
4. Restaurar o dump OMNIRA em banco destino isolado, sem `--clean` contra banco que contenha dados a preservar. Conferir `schema_migrations`, RLS/roles, contagens por tabela crítica, constraints e amostras sintéticas; não executar migrações automaticamente antes de saber qual commit será implantado.
5. Restaurar banco Keycloak e mídia, validar checksums e associar os arquivos aos registros `message_media`. Restaurar/transferir estado NATS JetStream por procedimento compatível com versão/configuração; se não houver método comprovado, documentar a reconstrução/reconciliação permitida antes do corte, sem descartar mensagens pendentes.
6. Preparar transferência da sessão WAHA. O estado de autenticação da sessão é durável e não é substituído por `WAHA_API_KEY`; copie-o com WAHA parado ou use o mecanismo suportado pelo WAHA. Não conectar a mesma conta WhatsApp simultaneamente nos dois hosts.

Este primeiro restore pode ficar defasado. Serve para provar que o destino restaura e inicia; a cópia final consistente é feita na janela de corte.

## 4. Ensaio no destino

Antes da janela, com destino fechado ao tráfego público:

- Aplicar apenas migrations pendentes com `docker compose run --rm migrate`, registrando versão anterior e final; não rodar `down`.
- Subir API e worker com as mesmas chaves/configuração válidas e conferir healthchecks. Garantir que o destino não execute ações duplicadas contra WAHA, ERP, SMTP ou integrações externas enquanto a origem está ativa. Manter workers/consumidores pausados até a transferência final.
- Testar Nginx/HTTPS usando resolução temporária de hostname no cliente de teste ou outro método que preserve Host e SNI. Não trocar DNS de produção durante o ensaio.
- Verificar issuer OIDC, login de conta de teste autorizada, sessão, leitura permitida, envio controlado conforme janela, upload/download de mídia e status da sessão WAHA. Não usar conta/contato real sem autorização operacional.
- Conferir logs sem PII/segredos, métricas, alertas, backup novo e pelo menos uma restauração de validação. Registrar evidências e falhas; fechar todas as falhas bloqueantes antes da janela.

## 5. Janela de corte

1. Anunciar manutenção e suspender novos atendimentos/escritas; confirmar quem executa e quem decide abortar. Registrar hora UTC/Manaus e o SHA de origem.
2. Parar consumidores e produtores da origem na ordem adequada: primeiro API/worker e integrações que escrevem; manter infraestrutura viva até os backups/exportações finais. Desconectar/parar WAHA de origem para não duplicar processamento nem usar a mesma sessão em paralelo.
3. Fazer backup final do PostgreSQL e roles; copiar e verificar o dump no destino. Fazer cópia final da mídia e dos dados persistentes que mudaram após o ensaio. Sincronizar NATS/Keycloak/WAHA pelo método ensaiado. Se qualquer etapa não puder provar completude, **abortar e reabrir a origem**.
4. Restaurar a cópia final no destino (roles primeiro), comparar versão de schema, contagens e checksums; confirmar que não existem escritores conectados à origem.
5. Iniciar no destino: Keycloak e validação do issuer; Postgres/NATS/Valkey/ClamAV; WAHA; migrações pendentes aprovadas; API; worker. Liberar consumers apenas quando o estado estiver coerente.
6. Para esta topologia, manter DNS apontado à origem e configurar o Nginx da origem como proxy reverso HTTPS para o Nginx do destino; validar SNI/certificado e limitar o listener remoto à origem. Manter os escritores antigos parados; não apagar nada.
7. Executar os gates abaixo. Registrar cada resultado com horário e responsável. Só declarar migração concluída depois de observação acordada sem erros bloqueantes.

## 6. Gates de aceite pós-corte

- DNS de ambos hostnames permanece na origem; o Nginx da origem encaminha para o destino, valida TLS do upstream e serve certificado público válido; HTTP redireciona para HTTPS. Renovação dos certificados upstream precisa estar ativa.
- Issuer publicado e `OMNIRA_AUTH_ISSUER` são idênticos; login/callback/logout funcionam.
- API, worker, Postgres, NATS, Keycloak, WAHA e ClamAV estão saudáveis; WAHA está `WORKING` e só existe uma sessão conectada.
- Usuários autorizados conseguem acessar; memberships, grants e fronteiras de tenant permanecem intactos; nenhum teste de saúde consulta dados de outros tenants.
- Conversas/mensagens recentes, filas, status e mídia existente conferem com o registro da origem. Mídia é servida apenas quando liberada e arquivo/hash confere.
- Webhook inbound de teste controlado é idempotente; outbound controlado não duplica. Conferir NATS backlog e reconciliações antes de permitir tráfego normal.
- SMTP/convites, integrações ERP/Meta habilitadas, uploads, realtime/SSE/WebSocket e rotas públicas funcionam conforme recursos ativos.
- Backup DB e mídia são executados no destino; checks de frescor, deadman, alertas, cron/timers e logs têm um ciclo observado. Confirmar `/etc/omnira` e o cofre de rclone sem expor conteúdo.
- Aplicar os gates do [PILOT-RUNBOOK.md](PILOT-RUNBOOK.md), incluindo app público e issuer OIDC com TLS válido. Não aceitar respostas com TLS ignorado como aprovação.

## 7. Abortar e rollback

**Antes de qualquer escrita no destino:** parar serviços do destino, restaurar o proxy da origem para os upstreams locais e reabrir API/worker/WAHA na origem; validar gates.

**Depois de qualquer escrita no destino:** não reativar a origem como escritor nem reverter o proxy como se fosse rollback de DNS. Congelar escritas no destino, determinar o conjunto de alterações posteriores ao corte e escolher uma estratégia de reconciliação/restore com autoridade operacional. Sem replicação reversa ensaiada, não há retorno automático sem perda.

Falha de restore, divergência de contagens/checksums, sessão WAHA inválida, issuer OIDC divergente, mídia faltante ou health crítico são critérios de abortar antes de abrir tráfego. Não corrigir apagando volume ou executando migration `down`.

## 8. Pós-migração e encerramento

Manter origem isolada, sem processar jobs ou webhooks, por período de retenção definido pelo responsável. Depois de confirmados backups no destino e janela de rollback encerrada, decidir separadamente a desativação da origem, revogação de chaves temporárias e retenção segura dos dados antigos.

Atualizar este runbook com hostnames/IPs (não credenciais), data, commit, versões, duração, RPO/RTO observados, checks executados, contagens/checksums, desvios, incidentes e responsável. Atualizar handoff e estado de prontidão. A migração só pode ser marcada **concluída** com evidência do destino real; este documento sozinho é planejamento, não prova de execução.

## Itens que ainda exigem dados/ação do operador

- Validar independentemente os quatro bancos importados e os dados dos volumes; investigar os conflitos esperados registrados nos logs, sem presumir que existência do volume prova integridade.
- Autenticar Codex/Claude no destino se necessário para trabalho assistido; não copiar tokens OAuth do host de administração.
- Confirmar o commit de release desejado. O destino e o HEAD deste checkout estão em `714c114`; a consulta direta `git ls-remote origin refs/heads/main` também retornou `714c114`. A contagem local de 29 commits à frente era causada por tracking ref desatualizada; não fazer push durante a migração.
- Confirmar as chaves/configs necessárias no cofre operacional, sem copiá-las para Git ou chat.
- O Nginx externo responsável por `*.k3gsolutions.com.br` e os apontamentos DNS não foram alterados; os hostnames OMNIRA continuam chegando à origem, que faz proxy reverso para o destino.
- Nginx de origem e destino passam `nginx -t`; proxy público app/auth via IPv6 remoto e TLS validado. `.env` continua privado.
- Core, worker e WAHA estão ativos e saudáveis no destino. Certificados transferidos temporariamente da origem validam internamente; após corrigir NAT e antes/na mudança DNS, emitir certificados próprios no destino e comprovar renovação automática.
- Diagnosticar/aceitar explicitamente o estado `unhealthy` da API e do collector headless na origem, antes de decidir incluir essa stack no corte.
- A janela foi executada: origem principal permanece em manutenção e destino é escritor único. Não reabrir origem sem reconciliação explícita.
- Checksums de mídia/volumes, issuer OIDC, rotas públicas e dry-run ACME foram validados. Falta aceite interativo de login/callback/logout com conta de teste autorizada. Não foram feitos envios reais de e-mail ou WhatsApp.
- Validar a montagem persistente de `/opt/omnira` após reboot em janela apropriada, mantendo `/opt/omnira.pre-lv` até lá.
- Rodar os gates e observar um ciclo dos backups/alertas no destino antes de declarar concluído.

### Preparação de rotação após exposição — auditoria 2026-12-07

O Compose chamado `prod` no repositório descreve laboratório com autenticação mock e
continha chave WAHA e chave mestra de credenciais fixas. A remoção da chave WAHA do
arquivo não a revoga no serviço existente. Não foi verificado se esses valores
continuam em uso no host implantado; comparação deve ocorrer no ambiente autorizado,
sem imprimir valores, hashes de segredos ou conteúdo de `.env`.

A chave mestra tem consumidores além de `channel_credentials`: integrações de IA
(`tenant_ai_integrations.secret_ciphertext`), segredos atuais/anteriores de webhooks
externos e blobs de importação de grupos. Estes últimos usam HKDF da mesma chave
(`internal/groupai/adapters/aux.go`); derivação separa propósitos, mas não elimina
dependência da chave mestra. Inventário ainda deve ser fechado com os consumidores
API/worker antes de implementar uma ferramenta de rotação.

Procedimento de preparação, ainda não validado como drill:

1. Inventariar colunas e objetos cifrados por todos os consumidores da chave e
   mapear ambiente/volume/backup, sem decifrar para logs. Diferenciar credenciais
   de provedores (revogáveis) de chaves de proteção de dados.
2. Restaurar backup em ambiente descartável com chave antiga protegida; confirmar
   leitura de todas as categorias, contagens e autorização sob runtime sem BYPASSRLS.
3. Preparar recriptografia autenticada por categoria, usando os ciphers existentes
   e a derivação correta para imports. Validar plaintext em memória e roundtrip
   com chave nova; nunca gravar plaintext ou valores de chaves em argumentos/logs.
4. Ensaiar interrupção e recuperação. Escolher janela sem escritores, backup
   consistente e fronteira atômica entre dados e configuração; não publicar chave
   nova com dados parcialmente convertidos. Retomar API e workers juntos.
5. Comparar contagens, integridade, leitura, envio e assinatura de webhooks no
   ambiente de teste. Recuperação deve restaurar conjuntamente dados e chave
   anteriores. Manter chave antiga protegida enquanto backups dependerem dela.
6. Somente após drill e autorização de produção executar a rotação real e revogar
   credenciais expostas nos provedores. Nenhuma execução de produção foi realizada.

Não há ferramenta nem migração de rotação completa validada neste ponto. Não usar
esta preparação como instrução para simplesmente trocar `OMNIRA_CREDENTIALS_KEY`.
