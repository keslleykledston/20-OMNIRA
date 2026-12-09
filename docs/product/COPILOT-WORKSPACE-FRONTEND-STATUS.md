# OMNIRA Copilot Workspace — estado do frontend

Atualizado em 2026-12-09. Implementação aditiva na branch `feat/omnira-copilot-workspace-web`; este documento não declara integração HTTP nem E2E real verificada.

## Implementado nesta fatia

- `CopilotPanel` atrás de `localStorage['omnira.copilot.panel'] === '1'` ou `VITE_COPILOT_PANEL=1`. Sem a flag, o Workspace mantém `ContextPane`; quando `isActing()` é verdadeiro, continua usando `DelegatedContextPane`.
- Estados normal, expandido e recolhido, com preferência local persistida; abaixo de 1440 px, o Workspace usa o Drawer existente.
- Abas Contexto, Chamados e Copiloto. A pergunta permanece no rodapé, troca para Copiloto ao enviar e preserva a conversa enquanto a pessoa consulta chamados.
- Contexto compõe conversation read, protocolo/empresa e tarefas existentes, `context-view`, tópicos e CRM context. O componente `ServiceSessionPanel` mantém o seletor de empresa atual do protocolo. O bloco legado fica recolhido sob Detalhes.
- Chamados usa `crmTicketsAPI`, filtros e paginação da API; indisponibilidade do CRM não desmonta o restante. Nota, follow-up/anexos, status e vínculo são oferecidos segundo capabilities. Follow-up reutiliza `TicketFollowupDialog`; notas/status reutilizam clientes existentes com a identidade do chamado selecionado e `client_request_id`.
- Copiloto usa `copilotAPI`, fontes clicáveis, propostas com edição/confirm/cancel e confirmação com o `payload_hash` retornado pelo servidor. Rascunhos vão ao armazenamento em memória por conversa do `MessageComposer`; nunca são enviados automaticamente e a substituição pede confirmação.
- Respostas em voo são invalidadas ao trocar conversa/empresa. `UnsavedChangesGuard` protege texto ainda não enviado no campo do Copiloto e no compositor.

## Pendente / limite conhecido

- O backend da feature está sendo construído em paralelo. Chamados e Copiloto são **NOT WIRED / não verificados contra HTTP real** até o backend integrar os endpoints dos contratos `COPILOT-WORKSPACE-API-CONTRACT.md`.
- A API de Chamados não retorna um catálogo de transições de status. Enquanto isso, o campo de status mostra o código aceito pelo CRM; não presume nomes de estados específicos de provedor.
- Os dados sintéticos da spec visual existem somente em `web/e2e/copilot-visual.spec.ts`; cada nome/texto carrega o rótulo `[SINTÉTICO]`. Não são fixtures de aplicação nem valor padrão.
- Hub delegado permanece no `DelegatedContextPane`. A integração futura precisa de rotas CRM/Copilot delegated, headers/escopo delegado e revisão de grant; nenhuma dessas ações é habilitada nesta fatia.
- A seleção do rascunho de resposta ocorre na sessão privada atual; o mecanismo existente guarda somente texto por conversa/tenant/operação e não persiste mídia no rascunho.

## Evidência

Vitest/TypeScript e screenshots precisam ser registrados pelo agente que executar os comandos no worktree. Testes mockados e screenshots de fixtures não comprovam autorização, isolamento, CRM real ou IA real.
