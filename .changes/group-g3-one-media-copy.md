# Grupos: uma cópia da mídia e da análise de imagem (ADR-0062, G3)

Com `OMNIRA_GROUP_CONVERSATIONS_ENABLED` ligado, a mídia de uma mensagem de grupo em atendimento é baixada uma vez, pelo pipeline do inbox.
Desde a G2 a aba Grupos e a IA de grupo não a viam. Agora a aba Grupos serve esse arquivo e mostra a legenda da imagem, e o observador de IA
lê a mesma legenda. A imagem é analisada uma só vez e só com o consentimento de grupo (`group_media_enabled`) num grupo habilitado. Antes,
o consentimento do 1:1 bastava para enviar ao Gemini a imagem de grupo espelhada.

Histórico anterior ao atendimento, grupos pendentes e a flag desligada continuam pelo pipeline do grupo, como antes. `wa_group_messages`
continua como o registro completo do grupo e a chave da IA de grupo. Não é segunda cópia de mídia. Parar de gravá-la para grupos
habilitados (passo 2 do plano da G3) ficou para uma etapa própria. Sem migration e sem mudança de contrato. Não implantado.
