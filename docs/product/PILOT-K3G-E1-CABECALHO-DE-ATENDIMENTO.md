# E1.3 — Cabeçalho de atendimento na mensagem de saída

## Comportamento
- Toda mensagem de texto enviada por uma pessoa (não por sistema, automação ou aplicação externa) sai com um cabeçalho de duas linhas e o texto abaixo:
  linha 1: NOC K3G Solutions   (cabeçalho do tenant)
  linha 2: _Keslley Santos_    (nome do técnico, em itálico do WhatsApp)
  linha 3 em diante: o texto
- Vale para grupo e para conversa privada, no canal WAHA.
- Em mídia com legenda, o cabeçalho vai na legenda. Mídia sem legenda sai sem cabeçalho.
- O nome vem de um campo novo do usuário, "nome de atendimento". Vazio, usa o nome completo do cadastro.
- O cabeçalho da linha 1 é um texto configurável por empresa (tenant). No tenant K3G_Solutions: "NOC K3G Solutions". Vazio, sai só a linha do nome.
- Liga e desliga por tenant, ligado no K3G_Solutions. Sem flag de ambiente nova.

## Regras de implementação
- A mensagem é gravada com o texto original e com o nome usado naquele envio (cópia, não referência). O cabeçalho é montado só na entrega ao canal. A tela mostra o texto limpo com o autor, sem cabeçalho duplicado.
- Ponto de entrada: internal/messages/application/send.go (Sender.Send) e os envios de mídia em attachment.go. SystemSender, ExternalSender e DelegatedSender não mudam.
- Template da Meta fica fora (texto aprovado não aceita prefixo). O canal oficial da Meta não recebe cabeçalho nesta etapa.
- Limpeza antes de gravar: sem quebra de linha, sem * _ ~ e crase. Nome até 40 caracteres, cabeçalho do tenant até 60.
- Reenvio pela mesma chave de idempotência usa o nome já gravado, mesmo que o cadastro tenha mudado.

## Testes exigidos
1. Envio por pessoa em grupo e em privado entrega o cabeçalho ao WAHA falso; a linha em messages guarda o texto sem cabeçalho e o nome usado.
2. Envio de sistema e de aplicação externa sai sem cabeçalho.
3. Opção desligada no tenant: sai sem cabeçalho.
4. Nome com caracteres de formatação é limpo; nome vazio cai no nome completo do cadastro; cabeçalho do tenant vazio sai só com a linha do nome.
5. Reenvio idempotente não duplica o envio nem troca o nome.
6. RLS: um tenant não lê nem altera o nome de atendimento nem o cabeçalho de outro.

## Fora do escopo
Assinatura por setor, cabeçalho em mensagens da IA, omitir cabeçalho em mensagens seguidas, canal Meta.
