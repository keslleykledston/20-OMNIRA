# OMNIRA Copilot — contrato visual (fonte: missão "COPILOT WORKSPACE", seções 6-9 e 14)

Branch `feat/omnira-copilot-workspace`. O Codex lidera a construção visual; este documento é o contrato. Não inventar outra proposta de produto.

## Filosofia
A conversa com o cliente fica no centro. Todo conhecimento e ferramenta para resolver o atendimento fica no painel direito. O Copilot não é só chatbot: é a interface de contexto, conhecimento e assistência operacional.

## Estilo
Profissional, premium, fluido, familiar: WhatsApp Desktop (familiaridade), iOS (organização, hierarquia), copilotos modernos (assistência contextual), identidade OMNIRA Graphite Teal **usando os tokens atuais**. Ferramenta de trabalho de muitas horas: densidade adequada, leitura rápida, estabilidade visual.
EVITAR: gradientes excessivos, glassmorphism indiscriminado, card para tudo, bordas/sombras desnecessárias, excesso de ícones, badges sem função, texto administrativo permanente, accordions empilhados, espaço desperdiçado, componentes gigantes, rolagem contínua obrigatória.

## Layout desktop (4 áreas)
1. Navegação principal compactável (~56-64 px). 2. Lista de conversas (~280-340 px). 3. Mensagens (flexível). 4. Sidebar Copilot (normal ~340-400 px; expandido ~460-560 px; recolhido).
Valores são referência. Resoluções menores: drawer/painel sobreposto/navegação progressiva; nunca rolagem horizontal. Não virar dashboard de cards.

## Comportamento
Recolher/expandir; preferência do agente persistida; trocar de aba/operação sem recarregar a aplicação; conversa preservada enquanto consulta chamado; rascunhos preservados (mecanismos existentes); aviso claro de alterações não salvas (`UnsavedChangesGuard`); carregamentos localizados; sem saltos de layout; tooltips só quando úteis; teclado e foco acessíveis.

## Cabeçalho "OMNIRA Copilot"
Compacto, sem repetir em vários componentes: identidade do contato/grupo, empresa selecionada, operação, estado do atendimento, controle expandir/recolher.

## Abas (exatamente três): Contexto | Chamados | Copiloto
Informação administrativa rara fica em "detalhes secundários" (roteamento, SLA, histórico de distribuição), sob demanda.

### Contexto (padrão) — "O que preciso saber para atender agora?"
- Identificação: nome, empresa do atendimento (seletor existente; trocar NÃO altera vínculos permanentes; grupo mantém contexto padrão; sem alterar fora da autorização), CNPJ quando relevante, operação, vínculo CRM, classificação.
- Resumo operacional curto: motivo, o que já aconteceu/foi feito, situação, próximo passo. Distinguir comprovado / relatado pelo cliente / inferência da IA / sugestão. Sem IA: dados operacionais disponíveis. Não inventar.
- Assuntos e pendências: título, resumo, estado (Pendente, Em tratamento, Aguardando, Resolvido), última atualização, mensagens relacionadas, demanda/chamado vinculado, próxima ação. Reutilizar estados/entidades existentes. Correção manual.
- Chamados relacionados (compacto): número, assunto, status, última atualização; clique abre detalhe na aba Chamados (sem outra página).
- Ações rápidas conforme autorização: Novo chamado, Nota interna, Registrar demanda, Consultar histórico.
- Corrigir a inconsistência "em andamento + agente responsável + painel 'aguardando atendente'" na origem.

### Chamados — "Quais chamados esse cliente tem e como atuo neles?"
- Lista da empresa selecionada (não só o da conversa). Diferenciar: vinculados ao atendimento / ativos da empresa / históricos. Item: número, título, status, responsável, última atualização, marca de vínculo. Filtros Todos/Ativos/Resolvidos, busca, paginação (sem carregar todo o histórico).
- Detalhe dentro do sidebar: número, título, status, empresa, responsável, descrição, timeline, anexos, últimas atualizações, relação com o atendimento. Voltar à lista.
- Ações SÓ se suportadas e autorizadas: criar, vincular existente, adicionar informação/follow-up, anexar mensagens e mídias (selecionadas na conversa), alterar status, histórico, abrir no CRM. Anexos: follow-up -> persistir followupId -> enviar -> confirmar -> reconciliar falha parcial. Não copiar mensagens automaticamente; nome de arquivo não é identidade.
- Estados distintos: conectado, carregando, indisponível, credencial inválida, sem autorização, nenhum chamado, desatualizado, resultado incerto. CRM fora do ar NÃO bloqueia o WhatsApp.

### Copiloto — "O que preciso entender ou fazer?"
- Conversa compacta e privada com o agente: perguntas, respostas, fontes, referências de mensagens, chamados encontrados, sugestões, propostas de ação. Sempre ciente do atendimento atual.
- Campo de pergunta fixo no rodapé, acessível das 3 abas; enviar leva à aba Copiloto sem perder contexto. Placeholder: "Pergunte sobre este cliente, atendimento ou chamado...". Rótulo claro: "Assistência privada ao agente" (nunca confundir com o compositor do WhatsApp).
- Sugestões de pergunta contextuais (não dezenas fixas): resumir, o que o cliente pede, pendências, chamado aberto?, já relatou antes?, quem trata o chamado?, última atualização, sugerir resposta, preparar chamado.
- Sessão isolada por agente + atendimento/empresa/operação; trocar invalida/revalida; resposta atrasada de outro atendimento NUNCA aparece; histórico privado não vai ao cliente nem a outros agentes.
- IA desabilitada/indisponível/sem orçamento: dizer claramente; sem respostas falsas; Contexto/Chamados seguem funcionando.

## Propostas de ação (seção 14)
Cartão compacto: tipo, empresa, assunto, descrição, anexos; botões Editar / Confirmar / Cancelar. Só o backend executa, após confirmação humana vinculada a ação+conteúdo+contexto exatos. "Usar como rascunho": copia a sugestão ao compositor, nunca envia, preserva ou pede confirmação antes de substituir rascunho existente. "Adicionar informação ao chamado": chamado, empresa, texto, visibilidade (`isPrivate` real do CRM; nota interna OMNIRA != follow-up privado do CRM), anexos.

## Validação visual obrigatória
Playwright/browser real, screenshots em 1920x1080, 1440x900, 1280x800, 1024x768 e mobile. Estados: tema claro (escuro se suportado), textos/nomes longos, muitos chamados, grupo com vários participantes, mídias, histórico extenso, painel recolhido/expandido, indisponibilidade. Capturas: antes; depois Contexto, Chamados, Detalhe, Copiloto, Confirmação de ação, Grupo.
Dados sintéticos identificados como tal; mocks não são implementação final.
