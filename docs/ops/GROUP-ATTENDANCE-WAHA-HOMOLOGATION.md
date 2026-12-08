# Homologação real: atendimento de grupo pelo WAHA (ADR-0061)

Estado: **preparado, NÃO executado.** Nada aqui foi rodado contra WAHA real. Só vale como aprovado depois de executado e com
evidência anexada na tabela do fim.

## O que o dono precisa fornecer (pedido único)

1. **Ambiente de homologação** isolado da produção (host, banco e NATS próprios), com esta branch implantada. Nunca o `omnira-remoto` de
   produção.
2. **Instância WAHA de homologação** com uma sessão autorizada num **número de teste** (não o número de atendimento real).
3. **Grupo exclusivo de teste** criado por esse número, com **2 participantes autorizados** (celulares de pessoas da K3G que aceitam
   receber mensagens de teste). Nenhum cliente real.
4. **Pessoas no OMNIRA:** um `tenant_agent` do tenant de teste e um agente de um Hub (organização operadora) com contrato + grant que
   incluam `group.read` e a fila do grupo.
5. Uma janela de ~1 h com um participante disponível para mandar mensagens, mídia e áudio do celular.

## Configuração (feita por nós no ambiente de homologação)

- Flags: `OMNIRA_GROUP_CONVERSATIONS_ENABLED=true`; `OMNIRA_WORKSPACE_OPS_ENABLED=true` (para o agente do Hub).
- Grupo: Grupos → classificar o grupo de teste como `enabled` (nunca `pending`/`excluded`), vincular a empresa de teste, definir a fila.
- Hub: contrato com escopo de filas explícito contendo a fila do grupo e `group.read` no teto; grant da pessoa com `group.read` e
  `finalize` (para o caso de encerrar).
- Registrar antes de começar: versão da branch (commit), versão do WAHA, engine da sessão (WEBJS/NOWEB/GOWS).

## Roteiro (executar em ordem; parar no primeiro item de "abortar")

| # | Passo | Esperado | Evidência |
|---|---|---|---|
| 1 | Participante A manda texto no grupo | Conversa do grupo aparece no Workspace do `tenant_agent`; autor = nome de A (ou fallback), sem contato criado | print + `SELECT count(*) FROM contacts` antes/depois |
| 2 | Agente assume e responde texto | Mensagem chega no grupo uma única vez; aparece com o nome do agente; estado vai a enviado → entregue (se o WAHA mandar ack de grupo) | print do celular + linha em `messages` com `provider_message_id` |
| 3 | Eco do passo 2 | Nenhuma linha duplicada em `messages` (eco descartado como nosso) | `SELECT count(*) ... WHERE provider_message_id=...` = 1 |
| 4 | Agente responde **citando** a mensagem de A | Citação aparece no WhatsApp | print |
| 5 | Agente envia imagem, documento (PDF) e áudio | Chegam uma vez cada; citação em mídia: registrar se o WAHA respeitou `reply_to` (hoje não confirmado) | prints + linhas |
| 6 | Participante B manda imagem, áudio e documento | Mídia baixada e visível no Workspace; remetente B | print |
| 7 | Participante digita do **celular do número de teste** | Entra como saída "device" na conversa aberta; nunca abre atendimento | linha `messages` sem `sent_by_user_id` |
| 8 | Reenvio/duplicata: mesmo webhook entregue 2× (repetir pelo painel do WAHA, se houver) | Uma linha só | contagem |
| 9 | Derrubar e religar a sessão WAHA | Mensagens do período chegam ou ficam explicitamente pendentes; nada duplicado | log + contagem |
| 10 | Envio com falha (desligar a sessão e enviar) | Mensagem fica `failed`/`uncertain` visível ao agente; nada reenviado sozinho em duplicata | print |
| 11 | Agente do Hub (operação do cliente) vê o grupo, lê histórico, responde e cria/conclui tarefa | Funciona dentro do escopo; identidade real do agente na auditoria | `audit_events` |
| 12 | Encerrar atendimento; A manda nova mensagem | Novo atendimento abre; histórico anterior preservado | print |
| 13 | Revogar o grant do agente do Hub com o Workspace aberto | Grupo some sem reload (SSE) e API passa a negar | print + resposta 403/404 |

**Abortar** e reportar se: mensagem chegar duplicada no grupo, mensagem for para outro grupo/contato, o agente do Hub ver grupo fora da
fila, ou algo for enviado sem ação de pessoa.

## Resultado

| Data | Commit | WAHA/engine | Passos OK | Falhas | Responsável |
|---|---|---|---|---|---|
| — | — | — | não executado | — | — |
