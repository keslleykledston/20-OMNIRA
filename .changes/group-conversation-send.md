# Grupos no inbox: responder ao grupo pelo composer (ADR-0062 G2b)

Com `OMNIRA_GROUP_CONVERSATIONS_ENABLED` ligado, quem pode operar a conversa do grupo (mesmas regras de assumir/atribuição do 1:1 e
`group.read` no papel) responde pelo composer normal do inbox, rotulado "Responder ao grupo": texto, resposta citada ("Responder" em cada
mensagem) e anexos (imagem, áudio, documento, vídeo, com `OUTBOUND_MEDIA`). O envio segue o caminho do 1:1 (mensagem `queued`, job no
outbox, worker de entrega, WAHA endereçando o grupo `...@g.us`; a citação vai como `reply_to`). Estados de entrega e falhas usam o caminho
existente. Só a linha conectada por QR code (WAHA) envia a grupo: numa linha da WhatsApp Cloud API o composer mostra o aviso e a API
responde `422 group_send_unsupported`. Automação continua desligada para grupos: bot, fluxos, avisos de abertura/protocolo/encerramento,
lembretes, despedida, aplicações externas e Hub nunca enviam ao grupo. O eco do WAHA da mensagem enviada não duplica a mensagem; mensagem
digitada no próprio celular aparece na conversa aberta como "enviada pelo aparelho". Migration 000215 (down volta a recusar todo envio a
grupo). Não validado contra WAHA real nem com telefone.
