# Grupos: estado de leitura (pendente / ativado / excluído) e mensagens privadas não utilizáveis

- `wa_groups.reading_state` (migration 000208) separa "ninguém decidiu ainda" (`pending`) de "um administrador desligou" (`excluded`). Desligar um grupo agora o marca como excluído; classificar o propósito ou vincular cliente só ativa grupos pendentes — um grupo excluído continua excluído. Ativar explicitamente continua reativando.
- Nova chave por empresa `group_pending_capture` (painel de controle, começa DESLIGADA): quando ligada, a primeira mensagem de um grupo novo/pendente é guardada (só texto, sem mídia) para o histórico existir quando o grupo for classificado. IA, análise, mídia e API externa só leem grupos ativados; o histórico pendente só aparece para quem pode classificar (`group.manage`). Desligada, nada muda em relação a hoje.
- WAHA (1:1): mensagem de remetente `@lid` sem `SenderAlt` e mensagem sem texto nem mídia (localização, contato, enquete, reação) passam a responder 202 com métrica (`unresolved_lid_sender`, `unsupported_content`) em vez de 400 retentado até o WAHA desistir. Continuam não sendo guardadas.
- Não validado contra WAHA real nem implantado.
