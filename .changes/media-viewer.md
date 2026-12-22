# Imagens e arquivos abrem num visualizador

Nas conversas 1:1 e nos grupos, clicar numa imagem ou num arquivo abre uma janela grande sobre a conversa, com ampliação e botão "Baixar". PDF é
desenhado página a página e texto aparece como texto puro; antes o arquivo só podia ser baixado. O conteúdo continua vindo só do endereço
autenticado e só depois de liberado pelo antivírus; nada do servidor nem da política de segurança do navegador mudou. Nova dependência do frontend:
`pdfjs-dist` 4.10.38 (Apache-2.0), carregada apenas quando alguém abre um PDF.
