# Grupos: falha de armazenamento recuperável

Mensagens de grupos habilitados recebem falha temporária quando o limite de armazenamento é atingido, permitindo reentrega pelo provedor em vez de confirmar descarte. Grupos excluídos continuam sem coleta. Não há migration; reverter código restaura comportamento anterior, mas pode perder mensagens sob limite atingido.
