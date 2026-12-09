# Grupos no inbox: mensagens na conversa do grupo (ADR-0062 G2)

Com `OMNIRA_GROUP_CONVERSATIONS_ENABLED` ligado, cada mensagem nova de um grupo **habilitado** também entra na conversa do grupo no inbox
(mesma transação e mesma deduplicação da ingestão do grupo), com o autor de cada mensagem, a resposta citada e a mídia baixada uma única vez
pelo pipeline de anexos do inbox. Grupos pendentes ou excluídos nunca entram. A conversa do grupo segue o ciclo do 1:1: sem conversa aberta,
a próxima mensagem abre uma nova (nunca reabre a finalizada), na fila da conversa anterior do grupo, senão da linha, senão a padrão; sem
roteamento automático, fluxo ou aviso. Uma conversa nova recebe as últimas 200 mensagens do grupo como contexto (sem baixar mídia de novo).
Finalizar funciona para grupo: fecha, registra o encerramento e a auditoria, não envia nada ao grupo e não grava memória de contato.
Só quem tem `group.read` vê essas mensagens, mídias, encerramentos e os eventos em tempo real; Hub nunca. Migration 000213 (down apaga as
cópias, recusa se houver encerramento de grupo). Flag desligada: comportamento idêntico ao anterior.
