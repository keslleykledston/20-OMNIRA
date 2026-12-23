# Nota, arquivos, situação e encerramento no chamado do grupo (ADR-0062)

No painel "Chamado" de um grupo de WhatsApp, o chamado de cada ocorrência agora aceita nota, mensagens e arquivos da conversa, mudança de situação e
encerramento, com confirmação antes de mudar o CRM. O painel também lista, quando pedido, os chamados abertos do cliente no CRM. As rotas de situação,
nota e acréscimo passam a aceitar `service_case_id`: quem chama diz a ocorrência, e o servidor confere que ela é da conversa e usa o chamado dela. Sem
esse campo, tudo continua como antes. Vale a permissão que já existia (`ticket.update`, com a conversa sob a responsabilidade da pessoa). Sem migration.
