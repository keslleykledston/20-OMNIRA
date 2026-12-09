# Agentes atendem grupos do WhatsApp (ADR-0062 "Agentes")

- O papel de sistema `tenant_agent` passa a ter `group.read` (migration 000214). Papéis personalizados das empresas não são alterados.
- A conversa de grupo segue exatamente o escopo da conversa privada: mesma RLS por empresa, mesmo escopo de setor/fila (ADR-0043 S3, quando a empresa o ligou), mesmas regras de atribuição e transferência, mesmo filtro do tempo real. O agente vê, assume, registra ocorrência, finaliza e abre chamado na conversa de grupo como numa privada. Envio ao grupo continua fora (G2b).
- Arquivo bruto da aba Grupos (lista, contagem por cliente, mensagens, participantes, mídia): sem `group.manage` e com o escopo de setor restringindo a pessoa, só aparecem os grupos cuja conversa de atendimento ela vê no Inbox. Administrador, supervisor e papéis com `group.manage` continuam vendo tudo.
- Mídia do arquivo: a mensagem precisa pertencer ao grupo da URL e a mídia de grupo pendente só é servida a `group.manage` (antes bastava o id da mensagem).
- Administração (ativar/excluir grupo, apagar histórico, IA observadora, canal de alerta, vínculo com cliente, abrir atendimento) continua só com `group.manage`. Hub continua sem grupos (G4).
- Não implantado. Testado em Postgres real.
