# Recuperação do produto — evidências e direção

2026-12-07. Baseline 950514ce; branch refactor/omnira-product-simplification.
Auditoria parcial, sem comprovação de operação comercial ou jornadas externas.
Benchmark e matriz funcional: [MARKET-BENCHMARK.md](MARKET-BENCHMARK.md).

## Decisão de execução

**B — refatoração estrutural incremental do núcleo.** Go, React, PostgreSQL e
monólito modular permanecem adequados. A não corrige sozinha a separação entre
atendimento de grupos/privados/Hub. C aumenta risco de perda de histórico e exige
refazer módulos que já demonstram comportamento útil. Não há estimativas de prazo
ou custo financeiro suficientemente sustentadas; comparação é qualitativa.

| Alternativa | Esforço inicial | Risco aos dados | Manutenção resultante | Evidência |
|---|---|---|---|---|
| A: recuperar sem alterar estrutura | Menor | Menor | Mantém caminhos paralelos | grupos e conversas separados; dois workspaces |
| B: refatorar módulos existentes | Intermediário | Controlável por vínculos aditivos | Pode consolidar regras gradualmente | servicectx já oferece casos/tarefas e isolamento |
| C: reconstruir tudo | Maior e incerto | Maior na substituição | Benefício não demonstrado | nenhum bloqueio tecnológico comprovado |

## Núcleo e domínio

Tenant é fronteira SaaS, não grupo nem empresa atendida. Empresa cliente e contato
são cadastros do tenant; CNPJ é atributo. Operação é contexto operacional visual e
autorizado; não cria tenant recursivo. Hub é capacidade delegada, preservando
propriedade dos dados no tenant titular e concessão explícita revogável.

Conversa mantém comunicação; grupo identifica conversa coletiva com autor por
mensagem. Ocorrências (`service_cases`) e tarefas (`service_tasks`) representam
demandas independentes da vida da conversa. Múltiplas ocorrências podem coexistir;
encerrar demanda não apaga nem encerra grupo. Não transformar participantes em
representantes empresariais automaticamente.

`servicectx` é candidato ao núcleo comum, e não autorização para adicionar outro
motor. Integração ainda incompleta: FK geral de grupos não existe; Hub só enxerga
casos ligados a sessões/conversas autorizadas. Extensão exige testar criação e
leitura com a mesma autorização antes de prometer operação delegada de grupos.

```mermaid
flowchart LR
  UI[Workspace único / CRM headless] --> API[API Go: mesmos serviços de negócio]
  WH[Webhooks verificados] --> AD[Adaptadores Meta / WAHA]
  AD --> API
  API --> AUTH[Identidade e contexto autorizado direto/delegado]
  AUTH --> DB[(PostgreSQL + RLS)]
  API --> WORK[Worker / entrega assíncrona existente]
  WORK --> ERP[Adaptadores ERP / CRM]
  WORK --> MEDIA[Armazenamento de mídias]
```

Diagrama indica direção de consolidação, não implementação concluída. Manter NATS
enquanto fluxos dependem dele; remoção só após medir dependências e testar
substituição. IA permanece opcional. Workspace e headless compartilham negócio;
especificidade de protocolo pertence ao adaptador.

## Evidências observadas

- 39 diretórios imediatos em `internal`, 195 migrations up e 35 páginas TSX no
  baseline da branch. Contagens físicas não medem qualidade ou excesso sozinhas.
- Separação de grupos justificada historicamente por ausência de fila/ticket
  (ADR-0015), premissa revogada pelo produto. Migrar referências incrementalmente.
- RLS: 10 testes Hub em PostgreSQL descartável passaram, incluindo concessão,
  revogação e escopo de fila. Não prova todos endpoints nem ambiente implantado.
- Sete testes servicectx em PostgreSQL passaram, incluindo concorrência,
  idempotência e isolamento. Não demonstra jornada de grupo integrada ao serviço.
- Troca de tenant recarrega shell. Estado imperativo em localStorage e callbacks
  pendentes exigem contexto congelado por operação antes de eliminar recarga.
- Build frontend passou; suíte completa anterior teve 1343 passes e uma falha de
  data/hora. Sem resultado E2E real declarado.

## Antes/depois confirmado

| Aspecto | Antes | Depois nesta branch |
|---|---|---|
| WAHA no Compose lab | chave fixa versionada | variáveis obrigatórias, sem rotação remota |
| Grupo habilitado sob limite de disco | confirmação sem guardar | erro temporário para retry sem dedup prematuro |
| Grupos excluídos | sem coleta | preservado, testado sob limite |
| Callback de template/troca de canal | relê tenant ao concluir | invalida origem; evita ação visual em outro tenant |
| Quantidade de serviços/módulos | baseline existente | sem redução aplicada |
| Cliques e tempo operacional | não medidos | não alegar melhora quantitativa |

Próximas provas: vínculo manual de grupo às ocorrências sem IA; autorização Hub
para recursos de grupo; uma inbox com contexto explícito; envio/mídia ponta a ponta;
integração ERP piloto. As 17 jornadas solicitadas permanecem abertas até execução
integrada com evidências; teste isolado não substitui jornada.
