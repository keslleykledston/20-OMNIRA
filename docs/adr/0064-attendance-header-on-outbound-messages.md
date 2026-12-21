# ADR-0064: Cabeçalho de atendimento na mensagem de saída

## Status
**Aceito em 2026-12-20 pelo dono** como item E1.3 do piloto K3G. Especificação: `docs/product/PILOT-K3G-E1-CABECALHO-DE-ATENDIMENTO.md`. Implementado e testado em Postgres real com WAHA falso; não implantado nem exercitado com WhatsApp real.

## Contexto

No piloto, vários técnicos respondem pelo mesmo número de WhatsApp, em grupos de clientes e em conversas privadas. Quem recebe não sabe quem escreveu. A especificação pede um cabeçalho de duas linhas (a linha da empresa e o nome do técnico em itálico) acima do texto, só nas mensagens que uma pessoa escreve, só no canal WAHA.

## Decisão

1. **O texto gravado é o texto digitado.** `messages.body` não muda. A mensagem ganha uma cópia do que foi usado no envio (`attendance_name`, `attendance_header`) e o worker de entrega monta o cabeçalho a partir da cópia (`channels/domain.WithAttendanceHeader`). A tela lê o texto limpo e mostra o nome como autor (`sent_as_name`).
2. **A cópia é tirada na criação da mensagem**, não na entrega. Nova tentativa de entrega e repetição da mesma chave de idempotência usam o que já está gravado, mesmo que o cadastro tenha mudado (o `INSERT ... ON CONFLICT DO NOTHING` nunca sobrescreve). O nome não entra no hash do pedido.
3. **O nome de atendimento fica por empresa, não em `users`.** `users` é global: a mesma pessoa pode pertencer a mais de uma empresa, e uma coluna ali não teria como ser isolada por RLS entre empresas. A tabela `attendance_names (tenant_id, user_id)` guarda o nome daquela pessoa naquela empresa; vazio, vale `users.display_name`.
4. **A opção é da empresa** (`attendance_header_settings`: liga/desliga e a linha), sem flag de ambiente. Sem linha gravada, a opção está desligada.
5. **Só o que a pessoa digitou no composer leva cabeçalho**: `Sender.Compose` e `Sender.ComposeMedia` (este só com legenda). `Sender.Send`, que envia os avisos disparados por uma ação da pessoa (chamado aberto, protocolo, despedida), não leva: o texto é do sistema. `SystemSender`, `ExternalSender`, `DelegatedSender` e template não foram alterados.
6. **Só WAHA**, verificado duas vezes: ao gravar a cópia e ao montar o texto na entrega.
7. **Limpeza em três camadas**: a aplicação limpa antes de gravar (uma linha, sem `*`, `_`, `~` e crase; nome até 40, linha da empresa até 60), o banco repete a regra em `CHECK`, e a montagem limpa de novo.

## Consequências

- Um agente do Hub que responde por delegação (`DelegatedSender`) continua sem cabeçalho.
- A linha da empresa nunca sai sozinha: sem nome utilizável (nome de atendimento e nome do cadastro vazios depois da limpeza) a mensagem sai sem cabeçalho.
- O cabeçalho soma até 104 caracteres ao texto entregue. O limite de 4096 caracteres vale para o texto digitado; o WhatsApp aceita o total.
- Mensagens enviadas antes desta mudança não têm cópia e continuam aparecendo como "Equipe".
- Quem define o nome é a própria pessoa (tela de Configurações). A RLS já permite que quem tem `tenant.manage` grave o nome de outro membro, mas não há tela para isso.

## Fora do escopo

Assinatura por setor, cabeçalho em mensagens da IA, omitir o cabeçalho em mensagens seguidas, canal Meta.

## Revisão em 2026-12-21 (pedido do dono, depois do primeiro uso no piloto)

O formato de duas linhas em itálico parecia parte do texto. Passou a ser **o nome do técnico em negrito, uma linha em branco e o texto**
(`*Keslley Santos*`, linha vazia, texto). **A linha da empresa deixou de sair**: o cliente já vê o contato com o nome que ele salvou.

- `WithAttendanceHeader(name, text)` não recebe mais a linha da empresa. Sem nome utilizável, a mensagem sai sem cabeçalho, como antes.
- A coluna `messages.attendance_header` e a tabela `attendance_header_settings.header` continuam gravadas e aceitas pela API (sem migration, sem
  mudar contrato); só não são mais enviadas. A tela de Configurações deixou de mostrar o campo da linha da empresa.
- Fonte "estilo bash" (letras Unicode monoespaçadas) **não** foi adotada: cobre só A–Z e a–z (nomes com acento misturam fontes), não recebe negrito
  do WhatsApp e atrapalha busca e leitores de tela.
- Mensagens já enviadas não mudam.
