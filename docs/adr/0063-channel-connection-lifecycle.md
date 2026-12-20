# ADR-0063: Ciclo de vida do canal — remover, identificar e trocar de número

## Status
**Aceito em 2026-12-20 pelo dono, como exceção ao corte do piloto K3G** ("nada novo antes de usar o que existe"): sem isto um canal criado por engano ou um número trocado não têm saída pela tela. Fatia 1 (remover) implementada e testada em Postgres real com WAHA falso; não implantada. Fatias 2 e 3 descritas abaixo, ainda não implementadas.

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
5. **Trocar de número é canal novo** (fatia 3): criar, parear, remover o antigo. Parear um número diferente do já registrado em `external_account_id` será recusado.
6. **Nome e número visíveis** (fatia 2): rótulo editável por conexão e o número pareado exibido na tela, para distinguir canais do mesmo provedor.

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
