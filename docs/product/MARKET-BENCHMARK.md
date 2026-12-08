# Benchmark público de atendimento e provedores

Pesquisa em 7 de dezembro de 2026. Escopo: H1 operação K3G, H2 provedores ISP, H3 expansão SaaS. Fontes primárias e descrições publicadas pelos próprios fornecedores; não houve contratação, demonstração, teste independente ou verificação de preços, disponibilidade, segurança ou qualidade. Documentação descreve procedimento; anúncio é declaração comercial. Ausência de evidência não significa ausência de recurso.

| Plataforma | Evidência pública | Estado da evidência | Implicação para OMNIRA |
|---|---|---|---|
| Opa! Suite | [Lista, filas e permissões](https://central-opasuite.ixcsoft.com.br/documentacao/atendimentos/listas-de-atendimentos); [integração bidirecional de aplicativo via webchat](https://central-opasuite.ixcsoft.com.br/documentacao/opa%21-store/canais-de-comunicacao/webchat-modo-api); [cobrança IXC](https://central-opasuite.ixcsoft.com.br/documentacao/opa%21-store/canais-de-comunicacao/whatsapp/cobranca-por-whatsapp-atraves-do-disparo-crm). | Documentada; operação real não verificada. | H1 filas e contexto; H2 integração ERP e API headless. |
| ChatMix VMIX | [WhatsApp, Telegram, departamentos, multiatendimento e notificação integrada ao ERP](https://vmixsolucoes.com.br/). | Anunciada; ERP específico e funcionamento não verificados. | H1 distribuição simples; não presumir suporte a grupos. |
| Fortics SZ.chat | [Atendimento em múltiplos canais, bot, histórico e integração ERP/CRM](https://www.fortics.com.br/fortics-szchat/). | Anunciada; disponibilidade por plano e integrações específicas não verificadas. | H1 histórico e atendimento humano; H3 canais adicionais por demanda. |
| SMBOT | [Distribuição, múltiplos canais, API, webhooks e CRM](https://smbot.com.br/). | Anunciada; contratos e limites da API não verificados. | H1 filas e respostas rápidas; H2 API para integração, sem reproduzir CRM. |
| ISPChat | [Aplicativo lista atribuição, atendimentos abertos e envio/recepção de mídia](https://play.google.com/store/apps/details?id=br.com.vmix.quarka). | Descrição do desenvolvedor; versão web, ERP e operação não verificados. | H1 atribuição e mídias; H3 mobilidade conforme demanda. |
| Omni Athostec | [Aplicativo informa chatbot, departamentos e assumir, encerrar e reabrir](https://play.google.com/store/apps/details?id=new.omniathostec.com.br). | Descrição do desenvolvedor; integração e operação não verificadas. | H1 ciclo de atendimento simples; H3 mobilidade conforme demanda. |
| Withub / Mundiale | [Página ISP anuncia atendimento via WhatsApp oficial, transferência com resumo e integrações IXC, HubSoft, SGP/TSMX, MK e Voalle](https://www.mundiale.ai/provedores-de-internet.html). | Anunciada; escopo contratual, conectores e resultados não verificados. | H2 integração comprovada por cliente e assistência contextual opcional. |
| MikWeb | [Guia WhatsApp](https://www.mikweb.com.br/integracoes/whatsapp) descreve Cloud API e QR, contexto lateral, equipes e respostas salvas; [base de ajuda Cloud API](https://ajuda.mikweb.com.br/pt-BR/articles/6602592-como-cadastrar-canal-waba-whatsapp-cloud-api). | Documentada/anunciada; versão e operação real não verificadas. | H1 contexto e distinção de canal oficial/não oficial; H2 contexto ISP. |
| Evotrix | [Guia de WhatsApp](https://wiki.evotrix.com.br/getstarted/whatsapp/) descreve QR, Meta Cloud API e fila; [notificações](https://wiki.evotrix.com.br/notifications/whatsapp/) documentam integração ERP com limites de anexos e PIX; [site](https://www.evotrix.com.br/) anuncia IXC, SGP, MK-Auth e ISPFY. | Procedimentos documentados e integrações anunciadas; operação não verificada. | H1 contingência e estado do canal; H2 conectores conforme demanda real. |

## Matriz funcional para decisão

Complexidade expressa qualitativamente, sem medição: **localizada** = implementação concentrada; **fragmentada** = múltiplos caminhos ou integrações; **a apurar** = evidência insuficiente. Proposta é direção de investigação, não garantia de redução nem arquitetura aprovada. Estado indica código encontrado; somente testes e execução em ambiente adequado comprovam comportamento.

| Funcionalidade | Referência de mercado | Estado OMNIRA e evidência | Utilidade / impacto comercial | Complexidade atual → proposta | Decisão | Horizonte |
|---|---|---|---|---|---|---|
| Inbox, filas e atribuição | [Opa](https://central-opasuite.ixcsoft.com.br/documentacao/atendimentos/listas-de-atendimentos), [MikWeb](https://www.mikweb.com.br/integracoes/whatsapp) | Implementação e testes em `internal/inbox/adapters/http.go`, `internal/inbox/adapters/queue_filter_test.go`; fluxo real ponta a ponta não verificado nesta pesquisa. | Operação diária e expectativa básica de compra. | A apurar → interface unificada com filas claras. | FIX | H1 |
| WhatsApp privado e status | [MikWeb](https://www.mikweb.com.br/integracoes/whatsapp), [Evotrix](https://wiki.evotrix.com.br/getstarted/whatsapp/) | Adaptadores WAHA e Meta em `internal/channels/adapters/waha/` e `internal/channels/meta/`; testes de pacote passaram nesta sessão, sem prova de canal real. | Comunicação principal; confiança no estado de entrega. | Fragmentada por provedor → contrato comum preservando diferenças. | FIX | H1 |
| Grupos e remetentes | [WAHA: grupos](https://waha.devlike.pro/docs/how-to/groups/) | Parser de participante em `internal/channels/adapters/waha/webhook.go`; ingestão separada em `internal/groups/adapters/intake.go`. Grupos não habilitados são descartados; comportamento real não verificado. | Essencial para suporte B2B da K3G. | Fragmentada entre conversa privada e grupo → unificar experiência e regras onde seguro. | SIMPLIFY | H1 |
| Mídias | [ISPChat](https://play.google.com/store/apps/details?id=br.com.vmix.quarka), [MikWeb](https://www.mikweb.com.br/integracoes/whatsapp) | Processamento e armazenamento em `internal/media/application/processor.go` e `internal/media/adapters/`; não comprovado fim a fim com provedor. | Evidências técnicas e atendimento operacional. | A apurar → fluxo comum com limites explícitos. | FIX | H1 |
| Contatos, empresas e contexto | [Opa: lista de atendimentos](https://central-opasuite.ixcsoft.com.br/documentacao/atendimentos/listas-de-atendimentos) | Vínculos em `migrations/000074_contact_classification.up.sql`, participantes em `internal/inbox/adapters/participants.go`; jornadas de contato multiempresa e desconhecido não validadas. | Identificação correta reduz erro operacional. | A apurar → preservar pessoa e selecionar contexto sem vínculo automático. | FIX | H1 |
| Chamado e ERP | [Opa + IXC](https://central-opasuite.ixcsoft.com.br/documentacao/opa%21-store/canais-de-comunicacao/whatsapp/cobranca-por-whatsapp-atraves-do-disparo-crm), [Evotrix](https://www.evotrix.com.br/) | `internal/tool/connectors/ixc.go` declara ausência de exercício contra IXC real; `internal/inbox/adapters/crm_handlers.go` contém ações CRM. | Fluxo ISP e valor imediato quando o ERP requerido é conhecido. | Fragmentada por fornecedor e resultado externo → adaptar somente sistemas necessários, preservar IDs e erros. | FIX | H1 se indispensável à K3G; demais H2 |
| Operações delegadas | Comparação de mercado específica não verificada. | `internal/hub/application/effective_access.go` e `authorization.go`; `internal/inbox/adapters/sse_delegated_test.go`. Fluxo real integral e revogação em sessão não verificados nesta pesquisa. | Diferencial para terceirização; segurança é requisito de compra. | Fragmentada → aproveitar regras comuns com contexto autorizado consistente. | SIMPLIFY | H1 se indispensável à K3G; demais H2 |
| API de comunicação e eventos | [Opa: webchat API](https://central-opasuite.ixcsoft.com.br/documentacao/opa%21-store/canais-de-comunicacao/webchat-modo-api), [Evotrix: gateway ERP](https://wiki.evotrix.com.br/notifications/whatsapp/) | Adaptadores em `internal/external/adapters/`; inbox e webhook em `internal/inbox/adapters/`. Paridade headless/workspace não verificada. | Integração com CRM sem construir produto separado. | Fragmentada → compartilhar regras e autorização entre interfaces. | MERGE | H2 |
| IA contextual | [Mundiale](https://www.mundiale.ai/provedores-de-internet.html) anuncia resumo e transferência. | `internal/groupai/application/engine.go` e `internal/groupai/application/flags.go`; qualidade e uso real não verificados aqui. | Acelerar leitura e preservar contexto, sem bloquear operação. | A apurar → assistência opcional com evidências de origem. | SIMPLIFY | H2 |
| Canais e automações adicionais | [Fortics](https://www.fortics.com.br/fortics-szchat/), [SMBOT](https://smbot.com.br/) | Canais e automações exigem auditoria específica de funcionamento e uso; não inferir completude de arquivos. | Ampliam mercado quando houver demanda comprovada. | A apurar → implantar por caso de uso. | DEFER | H3; regras indispensáveis H1/H2 |

## Padrões observados e lacunas

- Fluxo recorrente nas ofertas: caixa de entrada, atribuição, histórico e equipe. São referências de experiência, não prova de paridade ou de maturidade do OMNIRA.
- ISP valoriza dados e ações do sistema de origem junto à conversa. Priorizar integração requerida pela K3G com contrato verificável; não replicar ERP ou todos os conectores anunciados.
- A evidência coletada **não estabelece** suporte a grupos, isolamento multiempresa, delegação, revogação em tempo real ou concorrência dos nove produtos. Exigem demonstração ou documentação específica antes de comparações.
- Preços, planos e capacidades mudam. Nenhuma comparação comercial quantitativa foi validada; fonte de oferta não prova comportamento no ambiente contratado.

## Fontes técnicas complementares

- [Meta — plataforma e webhooks](https://developers.facebook.com/documentation/business-messaging/whatsapp/overview): API oficial fornece mensagens e webhooks. [Guia de webhooks](https://developers.facebook.com/docs/graph-api/webhooks/getting-started) trata reentregas e deduplicação. A [Groups API oficial](https://developers.facebook.com/documentation/business-messaging/whatsapp/groups) documenta grupos por convite para contas Official Business Account, com máximo de oito participantes e texto, mídia e templates. Não está disponível para números do WhatsApp Business app ou multi-solution conversations; há outras restrições. O suporte do adaptador Meta do OMNIRA, sua versão e elegibilidade da conta para esse recurso ainda exigem verificação; não presumir equivalência com WAHA.
- [WAHA — grupos](https://waha.devlike.pro/docs/how-to/groups/) documenta operações de grupos e avisa que respostas dependem do engine. Validar separadamente engine, versão instalada e licença antes de afirmar cada capacidade. Integração não oficial traz risco operacional e contratual; conexão por QR não comprova conformidade ou estabilidade.
- H1: viabilizar atendimento K3G com texto, mídia, grupos quando disponíveis, filas e contexto; H2: conectores ISP, operação delegada conforme necessidade, API headless e inteligência contextual opcional; H3: expansão de canais e outras capacidades. Ordem sujeita à comprovação operacional, não arquitetura final.

## Limites de acesso às fontes

Em consulta direta, `https://quarkplus.com.br/ispchat`, `https://mundiale.ai/provedores-de-internet`, `https://mikweb.com.br/precos` e `https://evotrix.com.br` não foram acessíveis pela ferramenta. Foram encontradas alternativas públicas vinculadas acima: aplicativo ISPChat na Play Store, página Mundiale com extensão `.html`, páginas com `www` da MikWeb e Evotrix. A página principal [Withub](https://withub.ai/) não retornou conteúdo útil na extração; a referência utilizada foi a página da própria Mundiale. O site [Athostec](https://athostec.com.br/) descreve serviços gerais, mas não detalhou o produto Omni; utilizou-se a descrição do aplicativo. A falta de acesso não demonstra inexistência de funcionalidade.

---

## Aprofundamento (2026-12-07, segunda rodada)

Pesquisa web em 2026-12-07. Complementa `MARKET-BENCHMARK.md` (não repete). Sem demonstração, contratação ou teste: tudo é o que o fornecedor (ou terceiro) publica.

Rótulos: **DOC** = documentado em ajuda/wiki/doc; **ANN** = anunciado em marketing/loja de apps; **3P** = afirmação de terceiro/concorrente (enviesada); **NF** = não encontrado em fonte pública (não prova ausência); **UNV** = não verificável (site inacessível).

### Fontes principais por fornecedor

- **Opa! Suite:** [central de ajuda (índice)](https://central-opasuite.ixcsoft.com.br/documentacao), [oficial x não oficial](https://central-opasuite.ixcsoft.com.br/documentacao/opa!-store/canais-de-comunicacao/whatsapp/whatsapp-api-x-whatsapp-api-nao-oficial), [atalhos do atendente por ERP](https://central-opasuite.ixcsoft.com.br/documentacao/atendimentos/atalhos-do-atendente-por-erp), [webhooks](https://central-opasuite.ixcsoft.com.br/documentacao/menu-configuracoes/11-webhooks/webhooks), [grupos = chat interno](https://central-opasuite.ixcsoft.com.br/documentacao/nova-interface/7-conversas/grupos-de-conversa-da-nova-interface), [integrações](https://www.opasuite.com.br/integracoes), [preço](https://www.opasuite.com.br/quanto-custa)
- **ChatMix (VMIX):** [página do produto](https://site.chatmix.com.br/chatmix/), [VMIX](https://vmixsolucoes.com.br/), [análise btw.media](https://btw.media/en/chatmix-and-the-green-tick-problem-can-vmix-make-isp-support-more-reliable), [Talqui x ChatMix (3P)](https://talqui.chat/en/alternativas/chatmix)
- **Fortics SZ.chat:** [tabela de preços](https://www.fortics.com.br/tabela-de-precos-sz-chat/), [changelog 5.2.0 (doc IXC)](https://support.fortics.com.br/en/support/solutions/articles/61000283591-sz-chat-changelog-version-5-2-0-17-09-2020), [changelog 4.2.8 (JERA desbloqueio)](https://partner.fortics.com.br/en/support/solutions/articles/61000269230-sz-chat-changelog-version-4-2-8-04-17-2020), [app iOS](https://apps.apple.com/br/app/sz-chat/id1471084613), [Reclame Aqui falhas BSP](https://www.reclameaqui.com.br/fortics/falhas-recorrentes-na-fortics-geram-prejuizo-desgaste-com-clientes-e-risco-comercial-falta-de-solucao-definitiva-e-respostas-padrao_esNcLau1SpX-XV2F/)
- **SMBOT:** [site](https://smbot.com.br/), [app iOS](https://apps.apple.com/mt/app/smbot/id6547871432), [Reclame Aqui](https://www.reclameaqui.com.br/smbot/sistema-nao-funciona_SmaouadWDGFM5vOW/)
- **ISPChat (Quark Plus/VMIX?):** quarkplus.com.br/ispchat retorna HTTP 500; domínio raiz é "Agência Quark – Marketing para Provedores". App Play Store `br.com.vmix.quarka` (pacote VMIX — provável white-label do ChatMix; UNV).
- **Omni Athostec:** [athostec.com.br](https://athostec.com.br/) só descreve telecom/VoIP/dev sob medida; app `new.omniathostec.com.br` sem descrição extraível. Athostec aparece na [lista de integrações do Opa!](https://www.opasuite.com.br/integracoes) como "Fornecedor de linhas digitais e VoIP".
- **Withub / Mundiale:** [página ISP](https://www.mundiale.ai/provedores-de-internet.html); withub.ai sem conteúdo extraível; [Talqui x Mundiale (3P)](https://talqui.chat/en/alternativas/mundiale-provedores)
- **MikWeb:** [preços](https://www.mikweb.com.br/precos), [integração WhatsApp](https://www.mikweb.com.br/integracoes/whatsapp), [Cloud API (ajuda)](https://ajuda.mikweb.com.br/pt-BR/articles/6602592-como-cadastrar-canal-waba-whatsapp-cloud-api)
- **Evotrix:** [site](https://www.evotrix.com.br/), [wiki canais](https://wiki.evotrix.com.br/settings/whatsapp/channels/), [wiki chat](https://wiki.evotrix.com.br/attendance/chat/), [wiki API](https://wiki.evotrix.com.br/api/), [changelog](https://wiki.evotrix.com.br/changelog/)

### Tabela comparativa

| Capacidade | Opa! Suite | ChatMix | SZ.chat | SMBOT | ISPChat | Omni Athostec | Withub/Mundiale | MikWeb | Evotrix |
|---|---|---|---|---|---|---|---|---|---|
| **Atendimento em GRUPOS WhatsApp** | NF — "grupos" documentados são **chat interno entre atendentes** (DOC) | NF | NF | NF | UNV | UNV | NF | NF — "grupos" = permissões de usuário | NF — "grupos de balanceamento não têm relação com grupos do WhatsApp" (DOC) |
| WhatsApp oficial x não oficial | Ambos; broker próprio; não oficial "com risco de bloqueio" (DOC) | Oficial, "parceiro oficial Meta" (ANN) | Oficial, Fortics BSP obrigatório (ANN) | Oficial na faixa "Completa" (ANN); QR não explicitado | UNV | UNV | Só oficial, número verificado (ANN) | Cloud API + QR ("Em parte", risco de bloqueio) (ANN) | Cloud API + QR; tipo imutável após criar (DOC) |
| ERPs ISP | IXC, HubSoft, SGP, MK-Auth, MK Solutions, Voalle, RouterBox, Adapter, Beesweb, Controllr, IXC Franquia (DOC) | "todos os ERPs", 22 nomeados (SGP, IXC, HubSoft, MK-Auth, MK Sol., Voalle, Altarede, TopSapp…) (ANN); só HubSoft comprovado (3P/parceiro HubSoft) | Doc de integração IXC (DOC, 2020); JERA (DOC); escopo atual NF | NF (só Asaas, Cobre Fácil) | UNV | NF | IXC, HubSoft, SGP/TSMX, MK, Voalle (ANN) | É o próprio ERP (MikWeb) | MK-Auth, SGP, IXC, ISPFY, HubSoft (ANN; datas no changelog DOC) |
| 2ª via boleto | Sim, todos ERPs listados (DOC) | Cobrança com PDF/Pix (ANN); 2ª via NF | NF (JERA: enviar boleto, DOC 2020) | NF | UNV | UNV | Agente IA gera 2ª via (ANN) | Link, linha digitável, PIX (ANN) | Bot + app (ANN) |
| Desbloqueio de confiança | IXC, HubSoft, SGP, Voalle, MK Sol., Adapter, Beesweb (DOC) | NF | JERA (DOC 2020) | NF | UNV | UNV | "religue em confiança" (ANN) | IA confere comprovante e libera (ANN) | Bot + app (ANN) |
| Status de conexão / diagnóstico | Diagnóstico: IXC e MK Solutions (DOC); MCP IXC ACS (DOC) | Exemplo de troubleshooting pela IA (ANN) | NF | NF | UNV | UNV | Diagnóstico, teste de velocidade, aviso de falha massiva (ANN) | Aviso de incidente de rede (ANN) | Consulta de sinal (ANN); status no app (ANN) |
| Chatbot / flow builder | Fluxo de comunicação com cards, HTTP low-code, intenção por IA (DOC) | Menus/fluxos por provedor (ANN) | Bot + agentes IA (ANN) | Fluxos de chatbot por plano (ANN) | UNV | Chatbot (app, ANN) | Agentes IA (suporte/vendas/cobrança) (ANN) | Atendente Virtual IA "em breve" (ANN) | Editor de fluxo "Evotrix One", nó Assistente IA (DOC changelog) |
| IA | Opa! IA, assistentes ilimitados "sem custo extra", MCP (ANN/DOC) | Agente autônomo + handoff com histórico (ANN); transcrição beta no app | Incluída em todos os planos; motor GenAI cobrado à parte (ANN) | JADI Copiloto, IA Completo, Virtual Bot (ANN) | UNV | UNV | Agentes + Wit Guard audita 100% das conversas (ANN) | Copiloto (sugere, resume, abre chamado) (ANN) | Copiloto + Cortex AI; escolhe Claude/GPT/Gemini/Grok; EvoTokens (ANN/DOC) |
| Multiempresa / terceirização (BPO) | NF; "IXC Franquia" (ANN) é o mais próximo | NF | NF | NF (departamentos ilimitados) | UNV | UNV | NF | Enterprise: "múltiplos contratos e logins por cliente" (ANN) — não é BPO | NF; "separação por empresa ISPFY" (DOC changelog) |
| API / webhooks | API + token (DOC); webhooks: atendimento movimentado, resposta a template, inatividade (DOC); webchat modo API (DOC) | NF | "Integrações (REST, RPA)" (ANN) | Webhook + "API Ativa" (contatos, abrir atendimento, tags) (ANN) | UNV | UNV | NF | Tokens de API (ANN) | API pública Bearer, 600 req/min, contatos + notificações; sem webhooks de atendimento (DOC) |
| App móvel | Opa! Mobile (DOC) | Android/iOS; 3,1★ (29 aval.) (ANN/3P) | iOS/Android (ANN) | Android/iOS (ANN) | Android (ANN) | Android (ANN) | NF | Apps Gestor/Técnico/Assinante (ANN) | App cliente + app técnico (ANN) |
| Modelo de preço | Sob consulta; modular (ANN) | Sob consulta; atendentes ilimitados; teste 7 dias (ANN) | Por mensagem: FLEX R$838/mês (1k msg) +R$0,04/msg; Growth R$2.838/mês (50k msg) +R$0,012; Premium sob consulta; agentes/canais ilimitados (ANN) | 4 planos por nº de atendentes (2/5/15/30), msgs ilimitadas, sem fidelidade; valores não exibidos (ANN) | UNV | UNV | NF | Por faixa de assinantes; ERP R$99/mês até 100 assinantes; módulo Atendimento à parte; Meta cobra direto (ANN) | Sob orçamento via WhatsApp (ANN) |
| Onboarding | Implantação guiada na doc (DOC) | NF | Planos de ativação sob consulta (ANN) | NF | UNV | UNV | >30 dias para ir ao ar (3P) | All in One: migração assistida (ANN) | "Em poucas semanas" (depoimento, ANN) |

Referência externa útil (fora da lista): Digisac anuncia [gestão de grupos](https://digisac.com.br/blog/gestao-de-grupos-no-whatsapp) com um atendente por vez e devolução à fila (ANN). A [Groups API oficial da Meta](https://developers.facebook.com/documentation/business-messaging/whatsapp/groups) limita a grupos por convite com até 8 participantes — grupos B2B reais de ISP hoje dependem de conexão não oficial (WAHA/QR), que concorrentes "só oficial" (ChatMix, SZ.chat, Mundiale) não oferecem.

### Por concorrente

#### Opa! Suite (IXC Soft)
- **+** Documentação pública mais madura do grupo: fluxo low-code com HTTP, webhooks, API com token, app móvel, MCP.
- **+** Maior cobertura de atalhos ERP documentados (2ª via/desbloqueio em ~10 ERPs; diagnóstico IXC/MK Solutions).
- **+** Oficial e não oficial (broker próprio) — flexibilidade de canal.
- **−** Nenhuma evidência de atendimento de grupos de clientes; "grupos" é chat interno.
- **−** Orbita o IXC; relatos de cobrança à parte e instabilidade (3P, Talqui/Reclame Aqui IXC); preço opaco; sem multiempresa/BPO documentado.

#### ChatMix (VMIX)
- **+** Discurso forte de ERP (22 ERPs nomeados), atendentes ilimitados, app white-label do provedor.
- **+** API oficial Meta, agente de IA com handoff.
- **−** Só HubSoft comprovado por parceiro; sem API/webhooks públicos; sem doc pública.
- **−** Relatos de queda de 2 dias (Reclame Aqui, abr/2026); app 3,1★.
- **−** Sem grupos (oficial-only torna inviável grupos B2B comuns).

#### Fortics SZ.chat
- **+** Único com preço público e transparente (por mensagem); muitos canais (Teams, Reclame Aqui, Mercado Livre…).
- **+** BSP próprio; IA inclusa.
- **−** Genérico, não vertical ISP; integração IXC só em changelog 2020.
- **−** Entrada cara (R$838/mês) para ISP pequeno; WhatsApp amarrado ao BSP Fortics (lock-in, relatos de perda de número — 3P).
- **−** Falhas recorrentes de BSP relatadas.

#### SMBOT
- **+** Webhook + API ativa já na faixa Básica; CRM kanban; planos por atendentes sem fidelidade.
- **−** Nenhuma integração ERP ISP; sem automações ISP.
- **−** Preços não exibidos; reclamações de venda enganosa/sistema que não funciona.

#### ISPChat
- **−** Presença web quebrada (HTTP 500); pacote do app é VMIX (`br.com.vmix.quarka`) — provável revenda/white-label do ChatMix. Concorrente de distribuição (agência de marketing para provedores), não de produto.

#### Omni Athostec
- **−** Sem página de produto; Athostec é operadora VoIP/telecom regional que fornece linhas para o Opa!. Concorre por bundle telecom+atendimento, não por recurso.

#### Withub / Mundiale
- **+** Narrativa mais avançada de IA para ISP: agentes de suporte/vendas/cobrança, religue, teste de velocidade, aviso de falha massiva, auditoria 100% (Wit Guard), voz no WhatsApp.
- **+** ERPs principais (IXC, HubSoft, SGP, MK, Voalle).
- **−** Só oficial; sem grupos; sem API/preço/doc públicos; implantação >30 dias (3P).

#### MikWeb
- **+** ERP + atendimento no mesmo produto (contexto do assinante nativo); preço de entrada baixo (R$99/mês ERP até 100 assinantes).
- **+** Cloud API e QR com aviso honesto de risco; copiloto com resumo/abrir chamado.
- **−** Atendimento só funciona com o ERP MikWeb (lock-in); IA ainda "em breve"; sem grupos.

#### Evotrix
- **+** Vertical ISP de ponta a ponta: bot com 2ª via, desbloqueio, chamado; app cliente + app técnico; PIX/baixa automática.
- **+** Changelog público ativo (v7.12, nov/2026), escolha de LLM, API com limites documentados, 5 ERPs.
- **−** Foco em notificação/cobrança; API sem eventos de atendimento; sem grupos; sem multiempresa (só "separação por empresa ISPFY").

### Onde o OMNIRA pode vencer

1. **Grupos de WhatsApp como canal de negócio** vinculado a empresa/CNPJ: nenhum dos 9 documenta atendimento de grupos de clientes; os "só oficial" não conseguem estruturalmente.
2. **Terceirização/BPO multi-ISP num só workspace** (Hub, contratos, grants): nenhum concorrente documenta isso; Opa tem "IXC Franquia", MikWeb tem "multi-logins" — nada equivalente.
3. **Contato ligado a várias empresas** (técnico de cliente B2B, síndico, revenda): ausente em todos.
4. **Independência de ERP**: Opa orbita IXC, MikWeb exige o próprio ERP, SZ.chat é genérico. OMNIRA funciona sem ERP e integra quando houver.
5. **Webhooks/API headless de atendimento completo**: só Opa tem eventos de atendimento; Evotrix só notificação; ChatMix/Mundiale nada público. Doc OpenAPI/AsyncAPI pública vira argumento de venda.
6. **Híbrido oficial + não oficial com transparência de risco**, por canal (grupo via WAHA, 1:1 via Meta) — só Opa/MikWeb/Evotrix oferecem os dois, e nenhum para grupos.
7. **Preço transparente e previsível** para ISP pequeno/médio (só Fortics publica, e caro): tabela pública por canal/atendente vence "sob consulta".
8. **Confiabilidade comprovada**: Reclame Aqui mostra quedas em ChatMix, Fortics, IXC/Opa, SMBOT — status page, métricas e SLA operacional honesto diferenciam.
9. **IA com evidência de origem e opcional** (resumo, copiloto de grupo) sem lock-in de motor; contra Mundiale (caixa-preta) e Evotrix (tokens).
10. **Onboarding rápido** (dias, não >30 dias como relatado da Mundiale).

### Table stakes OMNIRA precisa ter (H1/H2)

H1 (operação K3G):
1. Inbox unificada com filas, departamentos, transferência com nota e aviso ao cliente, devolução à fila.
2. WhatsApp 1:1 em Cloud API **e** QR/WAHA, com status de conexão visível e alerta de queda (Evotrix alerta via Discord/WhatsApp).
3. Mídia (áudio, imagem, documento) bidirecional confiável.
4. Respostas rápidas/atalhos, etiquetas, observações, histórico do contato.
5. Horário de funcionamento por setor/canal + mensagem fora de horário.
6. Protocolo/chamado ao abrir e NPS/CSAT ao encerrar.
7. Dashboards básicos: volume, TMA/TME, por atendente/fila.
8. Permissões por grupo/perfil e 2FA/SSO.

H2 (provedores ISP):
9. Conectores IXC, HubSoft, SGP, MK-Auth, Voalle (mínimo top 3 com prova real) com 2ª via + PIX copia-e-cola, desbloqueio de confiança, consulta de contrato/status de conexão.
10. Flow builder com nó HTTP (low-code) e nó de IA para intenção; menu → IA conversacional.
11. Notificações/cobrança ativa (vencimento, pagamento, falha massiva) com templates Meta e opt-out.
12. Agente/copiloto IA: resumo na transferência, sugestão de resposta, transcrição de áudio.
13. API pública + webhooks de eventos de atendimento (criado, assumido, transferido, encerrado), token por tenant, rate limit documentado.
14. App móvel do atendente (ou PWA) com push confiável.
15. Preço publicado e onboarding/migração assistida (importar contatos e canais).
