# Grupos: várias demandas num atendimento (ADR-0062, "Demandas no grupo")

Quem atende a conversa de um grupo de WhatsApp pode abrir o atendimento com protocolo, registrar várias demandas (uma tarefa para cada), abrir
ocorrências, acompanhar a situação de cada uma e concluí-las uma a uma, pelo painel "Protocolo e tarefas". Tudo é manual: nenhum chamado é
criado automaticamente e a IA não é exigida. Só uma pessoa da própria empresa com `group.read` (o agente tem desde a 000214) abre, vê ou
altera esses registros. Fluxos, sistema, aplicações externas e Hub não abrem nada. A sessão não tem contato e herda a empresa vinculada ao
grupo. Nenhum aviso de protocolo é enviado ao grupo. Finalizar a conversa do grupo fecha o protocolo como no 1:1 e deixa tarefas e ocorrências
como estão. No painel, a seção "Contato" de um grupo virou "Grupo", com o nome e a empresa. Sem migration. Não implantado e sem teste com
grupo real.
