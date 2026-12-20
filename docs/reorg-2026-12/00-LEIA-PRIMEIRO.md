# Reorganização OMNIRA 2026-12 — leia primeiro

**Data:** 2026-12-20
**Dono da decisão:** Keslley (CEO/CTO)
**Base analisada:** commit `ce9c8b0` (2026-12-07)

## O que é esta pasta

O OMNIRA se desviou do conceito, ficou complexo e com o frontend poluído. Esta pasta registra o conceito para o qual o produto volta, a análise do que existe, e as fatias de trabalho para chegar lá. Ela é a fonte de verdade da reorganização.

Nada está em produção; todo ambiente é de teste.

## Precedência

Onde esta pasta contradiz `docs/product/PRD.md`, `MVP.md` ou `ROADMAP.md`, **vale esta pasta**, até que esses documentos sejam revisados em fatia própria. A contradição principal: o PRD declara "IA generativa autônoma atendendo" como não objetivo; o conceito novo coloca a IA como primeira linha de atendimento, com alçadas e confirmação humana.

O que não muda: `AGENTS.md`, `CONTEXT.md`, os ADRs aceitos e `docs/delivery/DEFINITION-OF-DONE.md` continuam valendo. Em especial a ADR-0036 (o frontend evolui por adaptação, nunca por reescrita).

## Documentos

| Arquivo | Conteúdo |
|---|---|
| `01-CONCEITO-DE-PRODUTO.md` | As regras de produto decididas: recepção por IA, dois agentes, alçadas, Hub |
| `02-RELATORIO-DE-LACUNAS.md` | Comparação do conceito com o repositório; o que manter, adaptar, construir, congelar |
| `03-LINGUAGEM-VISUAL.md` | Linguagem visual aprovada e mapa das telas |
| `fatias/F0-HIGIENE-E-CONGELAMENTO.md` | Fatia 0 |
| `fatias/AI1-PORTA-DE-CONVERSA.md` | Fatia 1 |
| `prompts/` | Texto de abertura para o agente que executa cada fatia |

## Ordem das fatias

| # | Fatia | Estado |
|---|---|---|
| 0 | Higiene do repositório e congelamento | Especificada; a executar |
| 1 | AI.1: porta de conversa com ferramentas, provedor por papel, adaptador Anthropic | Especificada; a executar depois da 0 |
| 2 | Faturas e 2ª via do IXC dentro do gateway fechado de ferramentas | A especificar |
| 3 | IA como detentora da conversa + recepção em modo Sombra | A especificar |
| 4 | Passagem com resumo e painel do copiloto técnico | A especificar |
| 5 | Ensaio e degraus de autonomia | A especificar |
| 6 | Navegação nova em cinco destinos, tela a tela | A especificar |

## Regras de execução

1. **Uma fatia, uma branch, um PR.** Nunca duas fatias no mesmo PR. Nunca commit direto na `main`.
2. **Só o que a fatia pede.** Cada especificação lista os arquivos esperados; mudança fora da lista exige parar e registrar o motivo.
3. **Frentes congeladas não evoluem.** Ver `docs/FROZEN.md` (criado na fatia 0).
4. **Aceite é teste.** Uma fatia termina quando todos os critérios de aceite passam, não quando o código compila.
5. **Sem segredos.** Não ler, copiar nem alterar `.env`; não registrar chave em log, teste ou documento.
6. **Handoff.** Ao terminar, atualizar `docs/AI_HANDOFF.md` com o que foi feito, o estado e as validações.
7. **Dúvida de produto não se resolve com suposição.** Parar e perguntar ao dono.
