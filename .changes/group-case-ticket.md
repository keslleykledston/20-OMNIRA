# Chamado em conversa de grupo (ADR-0062)

A seção "Chamado" de um grupo de WhatsApp agora abre chamado no CRM. A conversa do grupo não tem chamado próprio: cada ocorrência do atendimento
abre o seu, com assunto preenchido pelo título e a empresa vinculada ao grupo. A seção mostra o número e a situação do chamado de cada ocorrência e
os de atendimentos anteriores. Sem ocorrência, sem responsável, sem cliente ligado ao CRM ou com o CRM fora do ar, a tela diz o motivo. Antes aparecia
só "Não há chamado ativo nesta conversa para vincular ao ERP", sem saída. O pedido usa a rota que já existia (`service_case_id`); sem migration e sem
mudança no servidor. Conversa privada não muda. Ainda não há, para grupo: atualizar ou mudar a situação do chamado e enviar nota pelo painel, nem
abertura pelos painéis do Hub.
