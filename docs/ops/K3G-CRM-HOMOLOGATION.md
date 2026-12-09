# K3G CRM — homologação (P0)

Arquitetura e lacunas: `docs/architecture/K3G-CRM-INTEGRATION.md`. Este roteiro separa duas coisas que **não** se confundem:

| | Teste de contrato (já feito) | Homologação real (pendente) |
|---|---|---|
| Contra o quê | servidor HTTP **falso** (FIXTURE) com os formatos já observados ao vivo | o CRM K3G em ambiente de **homologação** |
| Prova | que o OMNIRA monta as chamadas certas e reage certo a respostas, quedas e timeouts | que o CRM real responde como o fixture supõe (lista, `name`, status) |
| Onde | `k3g_ticketing_list_test.go`, `internal/hub/adapters/k3g_crm_integration_test.go` | este roteiro, executado com o dono |
| Rótulo | FIXTURE / POSTGRES / HTTP VERIFIED | só depois de executado: VERIFIED LIVE (homologação) |

**Proibido nesta etapa:** token de produção, chamar a API de produção, criar chamado em empresa real, mensagem WhatsApp real para cliente.

## 1. Pedido ao dono / equipe do CRM (BLOCKED_EXTERNAL até responder)

1. **Ambiente de homologação** do K3G CRM (URL base separada da produção) ou, se não existir, uma organização de teste isolada na produção com
   aceite escrito do dono.
2. **Token de teste de escopo mínimo** dessa organização: ler empresas, ler chamados, criar chamado, mudar status. Sem usuários, dispositivos,
   financeiro. Validade curta; revogável.
3. **Dados de teste**: uma empresa de teste (id e nome; CNPJ se o diretório expuser), um contato de teste, um chamado de teste já aberto (status 4),
   e permissão para criar e resolver chamados nela.
4. **Eventos**: confirmar que não há webhook de saída (o OpenAPI v1.61.1 não tem). Se houver plano, responder a proposta do §7 do documento de
   arquitetura (webhook assinado, `Idempotency-Key`/`externalReference`, `updatedAfter` real, schemas tipados).
5. **Confirmar o formato da lista** `GET /api/support/tickets?companyId=&status=`: nome da chave do array (supomos `tickets`) e campo do título
   (supomos `name`). Até a confirmação, o adaptador falha fechado se a chave não vier.

## 2. Preparação (operador OMNIRA, ambiente LAB)

- Tenant de teste no OMNIRA (nunca um tenant de cliente). Conexão ERP `k3g_crm` com a URL e o token de **homologação**, pela tela de integrações
  (credencial cifrada; nunca em arquivo, fila ou log). A URL tem de ser **https e pública**; se a homologação do CRM estiver em rede privada,
  o operador libera só aquele tenant: `OMNIRA_CRM_PRIVATE_ALLOW=<tenant_id>=<cidr>` (api e worker). Nunca `OMNIRA_CRM_ALLOW_HTTP` fora do LAB local.
- Grupo WhatsApp de teste ligado à empresa de teste (Grupos → empresa), número de teste já homologado
  (`docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md`).
- Worker com `OMNIRA_TICKET_STATUS_POLL_ENABLED=true` **só no LAB**.

## 3. Roteiro das jornadas reais

Registrar para cada passo: horário, quem, id do chamado, resposta HTTP, print. Qualquer divergência para e vira registro.

| # | Jornada | Como | Esperado |
|---|---|---|---|
| J1 | Conexão | Integrações → testar conexão | OK; nenhum token na tela ou no log |
| J2 | Diretório | escolher empresa no seletor | a empresa de teste aparece |
| J3 | Contexto do grupo | abrir a conversa do grupo; `GET …/crm/context` | `identified`, empresa de teste, o chamado de teste (status 4) em `open_tickets` — **confirma a chave da lista e `name`** |
| J4 | Empresa errada | abrir chamado do grupo para outra empresa | `422 COMPANY_NOT_LINKED_TO_GROUP`, nada criado no CRM |
| J5 | Chamado da demanda | criar ocorrência no atendimento; abrir chamado para ela | 201; um único chamado no CRM, `companyId` da empresa de teste |
| J6 | Repetição | clicar de novo / outra chave | `409 TICKET_ALREADY_LINKED`; nenhum chamado novo no CRM |
| J7 | Mudança no CRM | resolver o chamado no CRM (status 5) | em até ~10 min a timeline da conversa mostra "Chamado X mudou para Resolvido no CRM" |
| J8 | Tarefa ≠ chamado | concluir uma tarefa da ocorrência | o chamado no CRM não muda |
| J9 | Fechar sem chamado | encerrar outro atendimento sem chamado | fecha normalmente |
| J10 | CRM indisponível | trocar a URL da conexão de teste por uma inválida | contexto com `crm_available=false`, mensagens e atendimento seguem; restaurar |
| J11 | Delegado do Hub | agente do Hub com `chamados` + `service.read` repete J5 | 201; o agente nunca vê a credencial |
| J12 | Timeout (opcional, só se o CRM tiver como simular) | — | `409 TICKET_RECONCILIATION_REQUIRED`, reconciliação pela tela; nunca retry automático |

## 4. Critério de aceite

J1–J11 executados com evidência, nenhum chamado duplicado no CRM, nenhum token exposto, formato da lista confirmado (ou o adaptador ajustado e o
FIXTURE atualizado). Só então o estado passa de FIXTURE para VERIFIED LIVE (homologação). Produção continua exigindo a decisão do dono.
