# CONTEXT — Vocabulário canônico do OMNIRA

Este arquivo contém **termos de domínio**, não detalhes de implementação.

## Tenant

Organização SaaS isolada logicamente na plataforma: fronteira de dados e de RLS. Não é sinônimo de CNPJ nem de empresa atendida; o CNPJ é atributo de cadastro e nunca fronteira de autorização.

**Evitar:** usar “cliente” para significar Tenant e também consumidor final.

## Hub BPO

Agrupador operacional que concede a uma organização terceirizada acesso controlado a um conjunto de Tenants. O Hub não é proprietário dos dados dos Tenants.

## Organização Operadora

Empresa que executa atendimento para terceiros por meio de um Hub BPO.

## Usuário

Identidade humana autenticada.

## Membership

Relação entre Usuário e Tenant ou entre Usuário e Hub, contendo papel e permissões.

## TenantContext

Contexto explícito e imutável aplicado a cada operação de domínio que acessa dados de um Tenant.

## Actor do Sistema

Identidade não humana usada por webhooks e workers após o Tenant ser derivado de um registro persistido confiável. Não possui `UserID` e nunca pode ser construída a partir de `tenant_id` recebido em payload.

## Operação

Par (Tenant, modo de atuação): o próprio vínculo do usuário (`member`) ou o serviço delegado por um Hub (`hub:<id>`). É onde o agente trabalha no Workspace. Membro e delegado do mesmo Tenant são duas operações, nunca somadas. Agrupamento visual (organização > operação > empresa > grupos/conversas) é navegação, não hierarquia de Tenants.

## Empresa cliente

Empresa atendida, cadastrada dentro de um Tenant (`customer_accounts`). O mesmo CNPJ pode existir em Tenants diferentes, de forma independente.

**Evitar:** tratar Empresa cliente como Tenant.

## Conversa

Thread omnichannel em um canal com um contato, um colaborador interno ou um grupo. Existe sem atendimento ativo e pode ter vários atendimentos ao longo do tempo.

## Grupo

Conversa coletiva de WhatsApp tratada como canal de negócio completo (fila, responsável, atendimento, várias demandas). Tem contexto empresarial próprio; o remetente de cada mensagem não é necessariamente o titular desse contexto. Estado de leitura: pendente de classificação, habilitado ou excluído.

## Atendimento

Ciclo de trabalho humano sobre uma conversa: entrada em fila, responsável, finalização. Um ativo por conversa; o histórico permanece.

## Ocorrência

Demanda ou registro relevante dentro de um contexto de conversa. Várias podem coexistir (comum em grupos). Pode ser resolvida sem gerar chamado.

## Tarefa

Atividade a executar, interna ou ligada a um chamado de sistema externo.

## Ticket

Unidade de trabalho operacional com estado, fila, prioridade, SLA e responsável.

## Contato

Pessoa física ou entidade externa atendida pelo Tenant. Um mesmo ser humano presente em dois Tenants produz dois registros independentes. Dentro de um Tenant, um contato pode representar várias Empresas clientes; o vínculo nunca é automático.

## Identidade de comunicação

Endereço de um participante em um canal (número, LID). Identifica o remetente; não define a empresa da conversa.

## Canal

Origem/destino de mensagens: WhatsApp, Webchat, Instagram, Telegram, E-mail etc.

## Conexão de Canal

Credencial/configuração de um Canal pertencente exclusivamente a um Tenant.

## Fila

Conjunto ordenado de Tickets aguardando roteamento ou atendimento.

## Departamento

Agrupamento operacional dentro de um Tenant.

## Skill de Atendimento

Capacidade atribuída a operadores e exigida por filas/regras de roteamento. Não confundir com “Agent Skill” de automação do repositório.

## Operador

Usuário que atende Tickets. Pode ser interno ao Tenant ou terceirizado via Hub BPO.

## Integração ERP

Adapter do Tenant para um sistema externo, como IXC, SGP ou Hubsoft.

## Ação de Self-Service

Operação automatizada iniciada por chatbot ou operador, como segunda via, desbloqueio em confiança ou abertura de chamado.

## Evento de Domínio

Fato imutável ocorrido no domínio, usado para integrações, auditoria e automações.

## Auditoria

Registro append-only de ações relevantes à segurança, acesso e alteração de estado.

## Isolation Tier

Política de persistência e isolamento de dados atribuída a um Tenant.

### Shared Strong Isolation
Modelo padrão do SaaS: infraestrutura de banco compartilhada, `tenant_id` obrigatório, enforcement por aplicação + RLS/controle equivalente, auditoria e testes adversariais.

### Dedicated Database
Tier Enterprise/BPO: banco dedicado ao Tenant (ou conjunto contratualmente definido), mantendo os mesmos contratos de domínio e autorização da aplicação.

O tier de isolamento é uma propriedade de implantação/persistência e não altera a semântica de Tenant, Hub, Ticket, Conversa ou autorização.
