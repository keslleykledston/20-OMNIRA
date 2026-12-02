# AI handoff — migração de MCPs para o host remoto

**Atualizado:** 2026-10-20

## Estado

- Codex e Claude no host remoto têm `ai-memory` e `lovable` configurados em escopo de usuário.
- Claude reporta os dois MCPs como conectados. A credencial OAuth específica do Lovable foi transferida para o armazenamento privado do Claude (`~/.claude/.credentials.json`, modo `0600`). Nenhum token de login geral do Claude/Codex foi copiado.
- Codex usa o serviço ai-memory existente no remoto (`127.0.0.1:49374`, bearer token no arquivo privado do serviço). O shell Bash carrega o token sem duplicá-lo; a lista do Codex confirma a configuração.
- O Lovable do Codex ainda requer autenticação OAuth própria: não havia credencial MCP do Codex na origem; o login geral do Codex foi preservado e não foi copiado. O token OAuth do Claude não é reutilizado pelo Codex. Comando no remoto: `~/.local/bin/codex mcp login lovable`.
- Nenhum `.env` foi lido ou copiado durante este trabalho.

## Validações

- `claude mcp list`: `ai-memory` e `lovable` conectados.
- `codex mcp list`: `ai-memory` configurado com `AI_MEMORY_AUTH_TOKEN`; `lovable` configurado, sem login.
- `ai-memory status`: serviço remoto ativo, versão 3.1.1.
- Configurações e credenciais privadas do usuário remoto mantidas com modo `0600`.

## Pendências

- Autenticar o Lovable no Codex remoto via OAuth.
- O snapshot filtrado do ai-memory OMNIRA em `/opt/omnira/private/ai-memory/omnira-ai-memory.sqlite` ainda não está sendo servido pelo MCP. Ele tem histórico de schema distinto do banco do ai-memory já ativo em `~/.local/share/ai-memory/db/memory.sqlite`; não substituir nem mesclar os bancos sem validar uma migração/estratégia de importação. O snapshot foi preservado.

## Escopo não alterado

Os arquivos de configuração MCP no host remoto foram mesclados sem apagar outros MCPs. Nenhum arquivo de aplicação, `.env`, schema de produção ou dado fora do escopo foi alterado.
