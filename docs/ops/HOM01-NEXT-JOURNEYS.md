# HOM.01 — próximas jornadas (preparação; nada executado) — 2026-12-13

Estado: **preparação**. Nenhuma escrita real está autorizada além da H2b, já executada; a trava `hom01/h7/h7-attachment.lock` fica e o upload **não se repete**. Dev e produção preservados; IA, Copiloto e automações desligados; sem push, tag, merge na main nem deploy sem ordem específica.

## 0. Regras que valem para todas as jornadas
- Escrita real no CRM **só pelo produto** (frontend → API → conector Go → PostgreSQL → auditoria → CRM real), com confirmação humana por escrita. **Nunca mais por script isolado.**
- Uma tentativa por escrita, sem retry. Resultado incerto: só reconciliação por **leitura**; nada é excluído ou religado sem ordem.
- Privacidade: arquivo **sintético GO**; arquivo **confidencial/de cliente NO-GO**. O 401 anônimo do download **não** prova a privacidade do follow-up. A ausência de notificação observável **não** prova ausência de notificação externa. As **cinco perguntas ao CRM** seguem abertas (efeitos de `isPrivate=true`; herança de privacidade do anexo; autorização no download; escopo da chave opaca; idempotência e anexos órfãos).
- Não modificar o banco para simular tentativa histórica. Sem CP.10, sem funcionalidade nova, sem migration, sem auditoria geral; não repetir testes já aprovados.

## 1. Contrato real da timeline: anexo aninhado sem `eventId` (verificado, sem rede)
Pergunta: o parser reconhece o anexo pelo aninhamento no follow-up quando o `GET .../timeline` não traz `eventId`? **Sim, sem defeito.**
- Fonte: snapshot redigido da H2b (`hom01/h7/after-timeline.json`: 7 entradas, 3 anexos, nenhum com `eventId` na listagem). Reconstruí o JSON (conteúdo substituído por texto neutro do mesmo tamanho) em 3 envelopes (array na raiz, `items`, `timeline`) × `eventId` ausente ou nulo (6 variações) e passei pelo parser real `parseK3GTimeline`: sempre 7 itens, 3 anexos, 0 ignorados, sem corte; o anexo novo sai dentro do item do follow-up da H2 com `EventID=""`, `text/plain`, 246 bytes.
- Reconciliação (`settleFilesByRead`, `reconcile_followup_by_read.go:~370-376`): aceita o anexo `att.EventID == "" || att.EventID == followupId` no item achado **pelo id do follow-up**; o arquivo só é `proven` quando o id de anexo **que o OMNIRA já guarda** (vindo da resposta do upload) reaparece nesse item. Alimentada com a timeline parseada, o resultado foi `proven` (`HELD_ID_LISTED`), sem novo upload nem nova nota.
- Nenhum mecanismo novo foi criado e nenhum código foi alterado. Os dois testes eram temporários (guardados fora do repo em `hom01/h7/parser-check/`); `TestRead*` e os testes de timeline existentes continuam verdes. Limite: o envelope exato do CRM não foi registrado na H1/H2b, por isso testei os três suportados; ids trocados só para casar com o harness, a estrutura é a real.

## 2. Jornada J-CRM — follow-up privado + anexo pelo fluxo normal (PREPARADA; **não executar sem autorização específica**)
### 2.1 Por que o 28677 não serve ao fluxo normal (fatos de hoje, só leitura no dev)
| Fato | Evidência |
|---|---|
| A conversa ligada ao 28677 (`51276a6f`) está **fechada** (2026-12-11) no canal WAHA `85af82d7`, **desconectado** | `conversations`, `channel_connections` |
| O contato dela é `…2183`, tipo `internal`; as únicas mídias (4 JPEG + 1 OGG, todas `clean`) são de 2026-12-09 e **não são arquivos sintéticos controlados** | `message_media` |
| Um chamado fica ligado a **uma** conversa (`tickets.conversation_id`); o navegador de chamados só **lista e detalha**: não há "ligar chamado existente" | `crm_browse.go`, `omnira-v1.yaml` |
| O produto **sempre cria um follow-up novo** (`AddTicketNote`, `add_external_ticket_followup.go:448`); o upload só usa o `followupId` de uma tentativa gravada. O follow-up da H2 foi feito por script e não tem tentativa | código |
| O 28684 (H6) já foi encerrado pelo dono | HOM01 §7.8 |

Logo, o 28677 não é alcançável pelo fluxo normal sem fabricar estado no banco (proibido) ou construir funcionalidade (fora de escopo).

### 2.2 Desenho recomendado
Conversa **nova** do telefone de teste `…2864` (allowlist) pela linha WAHA `475fe23c` → "Abrir chamado" na K3G Solutions (precedente H6) → follow-up **Interna** com **1 arquivo sintético** (TXT ou PNG identificado, nome exclusivo). Isso exige autorização que cubra **exatamente**: (a) criar 1 chamado de teste na K3G Solutions, (b) 1 follow-up privado, (c) 1 upload; e que o dono encerre o chamado no CRM ao final (como o 28684). Alternativa de produto (decisão do dono, fora do HOM.01): "ligar chamado existente". Alternativa de fabricar tentativa no banco: **rejeitada**.

### 2.3 Pré-voo (somente leitura; refazer no dia)
- Flags do api e do worker (IA, Copiloto, fluxos, avisos, poller de status, auto-abrir/finalizar, grupos, roteamento por IA = `false`); allowlist com só o telefone de teste; WAHA `475fe23c` WORKING; ClamAV e worker saudáveis; outbox sem pendência.
- CRM (só GET): empresa K3G Solutions (id `7fc2c40c…`) acessível; credencial `ad4cdcfa` ativa. Backup do banco dev antes de qualquer mudança relevante; evidência em `/data/cafegpt/tmp/omnira-evidence/hom01/`.
- Dono presente na janela; nenhum agente de outra jornada tocando o dev.

### 2.4 Passos (cada escrita é ação humana na tela, uma tentativa)
| # | Quem/onde | Ação | Observar |
|---|---|---|---|
| 1 | Dono, WhatsApp `…2864` | envia texto "HOM.01 sintético" e 1 arquivo sintético à linha `475fe23c` | mensagem entra; mídia `clean` (ClamAV); nada sai a outro destino |
| 2 | Dono, Inbox | assume o atendimento | titularidade registrada |
| 3 | Dono, painel do chamado | **ESCRITA CRM nº 1:** "Abrir chamado" (K3G Solutions) | chamado novo; GET antes/depois; `sync_status` |
| 4 | Dono, "Adicionar ao chamado" | **ESCRITAS CRM nº 2 e 3:** selecionar o arquivo, **Interna**, confirmar (1 clique) | tela por arquivo; tentativa gravada **antes** do envio |
| 5 | Operador, leitura | PostgreSQL (`ticket_external_note_attempts`, `ticket_external_followup_files`), auditoria (ids, contagens, hash; nunca texto), CRM GET | follow-up privado, anexo aninhado, id guardado = id listado, nenhum campo operacional alterado, sem entrada nova inesperada |
| 6 | Dono | download do arquivo novo **só se autorizado** | 200 autenticado / 401 anônimo (não prova privacidade) |
| 7 | Dono | se incerto: **não reenviar**; "Conferir no CRM" (leitura) | veredito `proven`/`probable_match`/…; decisão humana |
| 8 | Dono | encerrar o chamado de teste no CRM | evidência final |

### 2.5 O que cada camada prova
Frontend (seleção, padrão Interna, aviso de público, confirmação) · API (`ticket.update` + `media.read`, dono da conversa, sem `tenant_id` do payload) · conector Go (um `POST timeline` e um multipart com `followupId` primeiro; confirma só com `eventId == followupId`; sem redirecionamento) · PostgreSQL (tentativa antes do envio, `UNIQUE (tenant_id, idempotency_key)`, trava consultiva) · auditoria (sem conteúdo) · idempotência (mesma chave = replay; mesmo texto em 30 s = `NOTE_DUPLICATE`) · confirmação humana (incertos só por decisão de pessoa) · CRM real (escopo da chave e efeitos).

### 2.6 Critérios de parada (interromper e reportar)
Qualquer flag de IA/automação ligada · allowlist diferente · WAHA fora de WORKING · empresa errada · 4xx definitivo · resultado incerto (nunca retry) · qualquer campo operacional alterado · notificação percebida pelo dono · arquivo que não seja o sintético.

### 2.7 Fora do escopo
Duplo clique, chave repetida e duplicata contra o CRM real (provados em Postgres + CRM falso, sem necessidade demonstrada de repetir); anexo confidencial; nota pública; mudança de status; PDF; qualquer outro chamado.

## 3. Prontidão das demais jornadas (prioridade do dono)
| Jornada | Estado hoje | Falta | Depende de |
|---|---|---|---|
| WhatsApp real | H3/H4 **GO limitado** com cliente simulado `…2864` (texto, áudio, imagem; PDF com ressalva F2) | amostra maior; PDF após a correção F2/F3 (já em `integ`, **não** no dev `76c5d04a`) | dono: janela com o telefone; rebuild do dev para F2/F3 = deploy |
| Worker de saída com canal real | 3 saídas reais (texto, imagem, texto), 1 tentativa cada, sem duplicata; allowlist provada | amostra maior e p50/p95 | dono: janela; a linha `…8736` **nunca** recebe |
| Atendimento completo pelo Workspace | Workspace CP.09 **não está no dev**; existe no HML `0b9f8dc3` (sem canal, CRM nem IA) e no lab-sim; correções visuais locais em `fix/cp09-visual-review` | ambiente com CP.09 e canal real (deploy) ou avaliação em HML/lab-sim | ordem do dono (ambiente/deploy); integração das correções visuais |
| Operação do CRM pelo conector Go | H2b feita **por script**; conector completo (caso de uso + rota) **nunca** exercido no CRM real | §2 | autorização específica (§2.2) |
| Avaliação humana (H7) | material pronto: galeria antes/depois e relatório da revisão visual | avaliador e horário | dono |
Ordem sugerida: (1) WhatsApp real + worker de saída (já no dev, sem deploy); (2) J-CRM, com a autorização do §2.2; (3) Workspace + H7, quando houver ambiente.

## 4. Backlog registrado (2026-12-13) — NÃO implementar; sem CP.10
**Vincular um chamado já existente a um atendimento do OMNIRA.** Hoje o OMNIRA só abre chamado novo a partir da conversa; um chamado que já existe no CRM (como o 28677) é inalcançável pelo fluxo do produto (§2.1). Necessidade futura: buscar chamados da empresa autorizada, selecionar um, vincular ao atendimento e depois registrar follow-ups e anexos nele. Requisitos a preservar quando for desenhado: permissões (`ticket.update`, `media.read`) e isolamento por tenant/empresa; auditoria do vínculo (quem, quando, qual chamado) sem conteúdo sensível; busca restrita à empresa autorizada; sem escrita no CRM ao apenas buscar/vincular; sem herdar solicitante ou notificações do chamado; ligar a conversa ao chamado **pelo produto**, nunca por SQL. Fora do escopo da HOM.01.

## 5. Estado em 2026-12-14
J-CRM (§2) **executada** pelo dono na UI do dev antigo no chamado **28689** (K3G Solutions, sintético): 2 follow-ups privados e 2 anexos TXT íntegros (limite autorizado era 1+1; excedido por ação do dono). Resultado, tabela e pontos não provados: `HOM01-OPERATIONAL-HOMOLOGATION.md` §7.11. HML atualizado para `05431787` (§7.10); o HML não hospeda a J-CRM. Evidência: `/data/cafegpt/tmp/omnira-evidence/hom01/jcrm/`.
Pendente: amostra ampliada de WhatsApp/worker (§7.12; exige janela do dono), 5 perguntas ao CRM, backlog de vincular chamado existente (§4).
