# IXC — estado e o que falta (P2 / roadmap)

Decisão do dono (2026-12-08): IXC saiu de P0 e foi para P2. O primeiro CRM integrado é o K3G CRM (`k3gcrm`). Ainda **não** pedimos ao dono uma instância de homologação do IXC.

O descritor `ixc` continua **INDISPONÍVEL** no catálogo (`apps/api/cmd/omnira-api/main.go`, `IXCDescriptor(false, …)`). Nenhuma ação usa o conector.

## Estado por capacidade

| Capacidade | Configurada | Conectividade | Autenticação | Implementada | Testada (contrato/fake) | Homologada (IXC real) |
|---|---|---|---|---|---|---|
| Testar conexão | sim (form; descritor indisponível) | sim | **sim**: listagem autenticada de 1 cliente, só leitura; 401/403 = credencial recusada; um 200 que não seja listagem é recusado | sim | UNIT (`ixc_probe_test.go`, fixture) | não |
| Identificar cliente (telefone, CPF, CNPJ) | — | — | — | parcial: manda só dígitos, mas a doc consulta com máscara | UNIT (fake com a suposição antiga) | não |
| Contratos, login/serviço, status de conexão | — | — | — | não | não | não |
| Faturas em aberto, segunda via | — | — | — | não | não | não |
| Chamados (consultar/abrir/atualizar) | — | — | — | adapter usa `su_oss_chamado` (que é OS); atendimento é `su_ticket`; não ligado ao mecanismo de chamados | UNIT (fake) | não |
| Desbloqueio de confiança | — | — | — | não | não | não |

## Documentação pública conferida

Fonte: <https://wikiapiprovedor.ixcsoft.com.br/>. Páginas: `formulario.php?form=<tabela>`, `recursos_api.php`, `config_webservice.php`, `erros_api.php`. Consultado em 2026-12-08.

| Item | Situação |
|---|---|
| Auth Basic `base64("ID:TOKEN")`, token gerado em Configurações do sistema → Usuários ("Permite acesso ao webservice") | CONFIRMADO |
| Listar: `POST /webservice/v1/<tabela>`, header `ixcsoft: listar`, corpo `{qtype,query,oper,page,rp,sortname,sortorder}` e `grid_param` opcional | CONFIRMADO |
| Resposta da listagem com `registros` | CONFIRMADO (exemplos PHP); `total` e `type` NÃO CONFIRMADOS |
| Inserir com `POST /<tabela>`; editar com `PUT /<tabela>/<id>` enviando o registro inteiro | CONFIRMADO; edição parcial e formato da resposta da inserção NÃO CONFIRMADOS |
| 401 = token alterado ou usuário de API apagado | CONFIRMADO (`erros_api.php`) |
| Cliente: CPF consultado com máscara (`qtype=cnpj_cpf`, `115.895.877-31`); telefone com máscara `(xx) xxxx-xxxx` em `telefone_celular`, `fone`, `telefone_comercial`, `whatsapp`, `ramal` | CONFIRMADO (recursos "Listar clientes por CPF" e "Listar clientes por telefone") |
| `cliente_contrato`: `status` P/A/I/N/D; `status_internet` A/D/CM/CA/FA/AA; `desbloqueio_confianca` e `desbloqueio_confianca_ativo` | CONFIRMADO (form) |
| `radusuarios`: `login`, `ativo`, `online` S/N/SS, `ultima_conexao_*`, `id_contrato` | CONFIRMADO (form) |
| `fn_areceber` em aberto: `qtype=fn_areceber.id_cliente` + `grid_param` liberado=S, status≠C, status≠R; campos `valor_aberto`, `linha_digitavel`, `gateway_link`, `pix_txid` | CONFIRMADO (form e recurso "Listar boletos abertos") |
| Segunda via `get_boleto` (`boletos`, `juro`, `multa`, `atualiza_boleto`, `tipo_boleto` dados/arquivo/mail/sms, `base64`) | parâmetros CONFIRMADOS; formato da resposta NÃO CONFIRMADO |
| Atendimento `su_ticket` (`id_ticket_setor`, `prioridade`, `menssagem`, `su_status` N/P/EP/S/C são obrigatórios); `gerar_protocolo_atendimento`; interação/status via `su_mensagens` | CONFIRMADO |
| `su_oss_chamado` é Ordem de Serviço (status A/AN/EN/AS/AG/DS/EX/F/RAG) | CONFIRMADO |
| Desbloqueio de confiança `desbloqueio_confianca` `{id: <contrato>}`; liberar temporariamente `cliente_contrato_btn_lib_temp_24722` `{id}` | endpoint e parâmetro CONFIRMADOS; resposta e regras de elegibilidade NÃO CONFIRMADAS |

## O que falta, quando o IXC voltar ao roadmap

1. Corrigir os dados que divergem da doc: máscara de CPF/CNPJ e telefone; usar `su_ticket` para atendimento, não `su_oss_chamado`; atualizar status por `su_mensagens`, não por PUT parcial.
2. Ligar o IXC nas portas que já existem, sem criar uma segunda implementação. Para chamados, o resolvedor por tenant (`tickets/ports.TicketingRuntimeResolver`, hoje `K3GTicketingRuntimeResolver`) com a mesma idempotência, `outcome_unknown` e reconciliação do `create_external_ticket.go`. Candidato a chave de reconciliação: o protocolo de `gerar_protocolo_atendimento`, gravado antes do POST e consultado por `su_ticket.protocolo` (o recurso da doc faz exatamente isso).
3. Leituras (contratos, login, faturas, segunda via) só depois de existir uma porta comum de consulta que o K3G CRM também use.
4. Desbloqueio de confiança: permissão explícita, auditoria e idempotência, e o formato da resposta confirmado em um IXC real.
5. Homologação: instância ou cliente de teste e um usuário de API com o mínimo de permissões. Fica para quando o dono reabrir o tema.
