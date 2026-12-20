# ADR-0063: Ciclo de vida do canal — remover, identificar e trocar de número

## Status
**Aceito em 2026-12-20 pelo dono, como exceção ao corte do piloto K3G** ("nada novo antes de usar o que existe"): sem isto um canal criado por engano ou um número trocado não têm saída pela tela. As três fatias estão implementadas e testadas em Postgres real com WAHA falso; nenhuma está implantada nem foi exercitada com WhatsApp real.

## Contexto

A gestão de canais só sabia criar, iniciar sessão, parar sessão e mostrar o QR. Não havia como tirar um canal de uso. Em 2026-12-20 a produção tinha quatro conexões WAHA, duas delas sem uso (uma criada no mesmo dia, sem número; outra presa em "preparando" desde novembro), e a única forma de removê-las era apagar a sessão no WAHA e a linha no banco à mão.

Três fatos do modelo limitam a solução:

- `conversations`, `messages`, `wa_groups`, `account_external_links`, `crm_contact_company_evidence` e `hub_group_catalog` apontam para `channel_connections` com `ON DELETE RESTRICT`. Uma conexão com histórico não pode ser apagada sem apagar o histórico.
- O status `revoked` já existe no `CHECK` da tabela, e os provedores WAHA e Meta já recusam envio por uma conexão revogada. Nada o atribuía.
- Na conexão WAHA, `external_number_id` é o próprio id da conexão, não o telefone. O número pareado só é gravado em `external_account_id` na primeira vez que a sessão fica ativa, e nada impede parear outro número na mesma conexão depois. O histórico e os grupos do número antigo ficariam sob o número novo.

## Decisão

1. **Remover é revogar, não apagar.** `DELETE .../channels/connections/{id}` apaga a sessão no provedor (desvincula o aparelho, quando há um pareado) e marca a conexão como `revoked`. A linha fica, porque o histórico aponta para ela. A ordem é provedor primeiro: se ele não responde, nada muda e a pessoa tenta de novo.
2. **Revogado é final.** A conexão revogada não é lida, listada, iniciada, parada nem pareada (404, igual a um id inexistente), não aparece no seletor de linhas, e um callback tardio da sessão apagada é recusado como conexão desconhecida. Remover de novo responde 204 sem chamar o provedor.
3. **Quem pode:** `channel.manage` na própria empresa, ou a pessoa do Hub a quem o contrato delega o escopo `channels` (as mesmas rotas e middlewares de iniciar/parar). Outra empresa recebe a mesma resposta de um id inexistente. Auditado como `channel.connection_removed`.
4. **Só WAHA nesta fatia.** CRM/ERP e Meta Cloud respondem 409 (`ErrCapabilityNotSupported`): a remoção deles envolve credencial e vínculos de empresa e fica para quando houver necessidade.
5. **Trocar de número é canal novo** (fatia 3). O número com que a conexão foi pareada pela primeira vez (`external_account_id`) é a identidade dela. A cada leitura do estado com a sessão ativa, o provedor é perguntado quem está pareado:
   - sem resposta, ou um id que não é telefone (`@lid`): nada se conclui;
   - mesmo número (comparado só pelos dígitos, sem o índice do aparelho): segue, e um aviso anterior é limpo;
   - outro número: a sessão é **parada** (não apagada), a conexão fica `disconnected` com `notice = number_mismatch` e o fato é auditado (`channel.number_mismatch`, sem o número). Parar em vez de apagar é deliberado: se o provedor apenas passou a descrever a mesma conta de outro jeito, nada se perde.
   - "Reconectar" numa conexão com esse aviso descarta a sessão do número errado e começa um pareamento novo (QR). É o único passo destrutivo, e só acontece por ação da pessoa.
6. **Nome e número visíveis** (fatia 2). `channel_connections.label` (até 60 caracteres, texto simples, migration 000245) é o nome que a empresa dá ao canal; `PATCH .../channels/connections/{id}` com `{"label": "..."}` define ou limpa, com a mesma permissão e auditoria (`channel.connection_renamed`). A tela mostra o rótulo como título, o provedor ao lado, e o seletor de linhas usa o rótulo. Conexões de CRM/ERP mostram "Servidor" no lugar de "Número" (o campo exibia o endereço da API como se fosse telefone).

## O que fica de fora

- **Apagar a linha quando não há histórico.** Seria um segundo caminho (com `DELETE` sob RLS e violação de FK a tratar) para um ganho que ninguém vê: a conexão revogada já não aparece em lugar nenhum.
- **Mover canal entre empresas.** Atravessa a fronteira de tenant; o caminho é remover numa e criar na outra.
- **Apagar o histórico junto.** É decisão de retenção de dados, não de gestão de canal.
- **Reativar um canal removido.** Final por decisão: reativar reabriria a mistura de históricos do item 5.

## Consequências

- Conversas abertas num canal removido continuam visíveis, mas não recebem nem enviam. A tela avisa antes de confirmar. Encerrá-las ou movê-las é trabalho manual do atendente.
- `channel_credentials` da conexão removida permanece (a chave HMAC do webhook, cifrada). Não é mais resolvida por nenhum caminho.
- `ports.SessionController` ganhou `Delete`; todo adaptador de sessão precisa implementá-lo.

## Testes

- `internal/channels/adapters`: `TestRemoveConnection` (Postgres real) — papéis sem permissão e admin de outra empresa recebem 403; conexão de outra empresa responde igual a id inexistente e fica intacta; provedor fora do ar não revoga; depois de remover, leitura/listas/início/QR respondem 404 ou omitem; idempotência; auditoria.
- `internal/channels/adapters/waha`: `TestSessionControllerDelete` — sessão pareada (logout e delete), aparelho já desvinculado, aguardando QR, sessão desconhecida, provedor fora do ar.
- `web`: `ChannelsPageRemove.test.tsx` — confirmação, cancelamento e recusa.
- Fatias 2 e 3: `TestRenameConnection` (normalização, entradas recusadas, papéis, outra empresa, canal removido) e `TestNumberMismatchStopsTheSession` (primeiro pareamento, mesmo número em outro formato, outro número, aviso persistente, reconectar, número certo; nenhum telefone na auditoria), ambos em Postgres real; `TestSessionControllerAccount`, `TestCleanLabel`; `ChannelsPageLabel.test.tsx`.

## Limites conhecidos

- A comparação de número acontece quando o estado é lido (a tela de Canais lê a cada poucos segundos enquanto está aberta), não no instante do pareamento. Entre parear o número errado e a próxima leitura, mensagens desse número podem entrar pela conexão.
- Nada impede o mesmo número de ser pareado em duas conexões diferentes.
- A comparação confia no `external_account_id` já gravado. Se uma conexão antiga tiver ali algo que não é o telefone, a primeira leitura com a sessão ativa a pára por engano; a sessão não é apagada, mas "Reconectar" pede um QR novo. Conferir os valores gravados antes de implantar (hoje nenhuma sessão de produção está ativa).
- Rótulo e remoção só existem para WAHA.
