# Linguagem visual

**Aprovada em:** 2026-12-20
**Referência desenhada:** canvas "OMNIRA — conceito de produto e UX", https://claude.ai/artifact/KGZi6bsFvkCpFHFrLPWKBz (acesso do dono; o agente que não conseguir abrir deve pedir capturas de tela ao dono em vez de supor).

## Direção

iOS, puxando para o minimalismo, com a familiaridade do WhatsApp. O frontend atual foi avaliado pelo dono como "quadrado e poluído".

Isto é referência de UX, nunca base de código: vale a ADR-0036. Nada aqui autoriza reescrever `web/`; a mudança entra por tokens, primitives e reagrupamento, tela a tela, atrás de flag.

## Princípios

1. **Menos caixas.** Grupos brancos sem borda sobre fundo cinza-claro; linha fina separa itens dentro do grupo.
2. **Uma ação principal por área.** Ela é a única preenchida. Ação secundária é texto azul.
3. **Cor só com função.** Ver tabela de papéis.
4. **Familiar.** Lista de conversas com foto redonda, nome, prévia e hora; balões; campo de mensagem arredondado com enviar redondo.
5. **Não copiar o WhatsApp.** Verde próprio, mais escuro; sem fundo estampado; sem ícones dele.
6. **A empresa nunca some.** Nome da empresa em toda linha de fila, no cabeçalho da conversa e em "Respondendo como".

## Tokens propostos

`web/src/design/tokens.css` já é a fonte única de tokens. Os valores abaixo substituem os atuais **nos mesmos nomes de variável quando existirem**; token novo só quando não houver equivalente.

### Cor

| Papel | Valor | Token atual a ajustar |
|---|---|---|
| Fundo da aplicação | `#F2F2F7` | `--color-canvas` (hoje `#F6F8FB`) |
| Superfície | `#FFFFFF` | `--color-surface` |
| Fundo da conversa | `#F5F2EC` | novo |
| Texto principal | `#1C1C1E` | `--color-text-primary` (hoje `#101828`) |
| Texto secundário | `#5F5F66` | `--color-text-secondary` (hoje `#667085`) |
| Linha separadora | `#E5E5EA` | `--color-border-subtle` |
| Controle neutro (busca, segmentado) | `#E4E4EA` | `--color-surface-tertiary` |
| Ação principal | `#157A4C` | `--color-accent-primary` (hoje `#1683FF`) |
| Linha selecionada | `#E8F4EC` | `--color-accent-primary-soft` |
| Link e ação secundária | `#0A66D6` | `--color-accent-secondary` |
| IA de recepção (rótulo) | `#4A3DB0` sobre `#EEECFB` | novo |
| Copiloto técnico | `#0F5A4E` sobre `#E6F3F0` | novo |
| Prazo / atenção | `#8A5200` sobre `#FFF3D6` | conferir tokens de aviso existentes |
| Nota interna | `#6B4E00` sobre `#FFF3C9` | novo |
| Erro / vencido | `#A3341A` | conferir token de perigo existente |

Todo par texto/fundo acima foi escolhido para contraste de pelo menos 4,5:1. Ao aplicar, medir de novo.

### Forma e tipo

| Item | Valor |
|---|---|
| Fonte | `-apple-system, BlinkMacSystemFont, "SF Pro Text", Inter, system-ui, sans-serif` |
| Corpo | 14 px; mínimo de 12 px para conteúdo e 11 px só para hora e metadado (a auditoria de 17/10 achou 93 usos de 10–11 px) |
| Título de tela | 30 px, peso 700 |
| Título de grupo | 12 px, maiúsculas, texto secundário |
| Raio de grupo | 14–16 px |
| Raio de balão | 18 px, com um canto de 6 px do lado de quem fala |
| Botão | pílula (raio total), altura mínima de 44 px |
| Campo de mensagem | altura 44 px, raio 22 px |
| Avatar | círculo; 46 px na lista, 42 px no cabeçalho |

## Componentes

| Componente | Regra |
|---|---|
| Menu lateral | 5 ícones com rótulo: Atender, Clientes, IA, Operação, Ajustes. Largura fixa de 84 px |
| Fila | Título grande, busca, controle segmentado com três filas (Você, Lia, Espera) e contagem, linhas em um grupo branco |
| Linha de conversa | Avatar, nome, prazo ou hora à direita, prévia de uma ou duas linhas, empresa e canal em texto pequeno |
| Balão do cliente | Esquerda, branco |
| Balão da IA de recepção | Direita, lilás claro, com rótulo "assistente virtual" |
| Balão do atendente | Direita, verde claro |
| Nota interna | Direita, amarelo, com rótulo "só a equipe vê" |
| Evento de sistema | Pílula centralizada, texto pequeno; não é balão |
| Resultado de ação | Cartão branco com origem (ex.: IXC), estado confirmado e a ação seguinte |
| Resumo da passagem | Cartão no topo da conversa, três colunas: quer, já foi feito, travou em. Recolhível |
| Faixa do copiloto | Acima do campo de mensagem: texto proposto com "Usar" e três atalhos (aviso, ação pronta, perguntar) |
| Campo de resposta | "Respondendo como <empresa>" acima; botão + à esquerda; enviar redondo à direita |
| Ficha | Avatar e nome centralizados; grupos com título em maiúsculas; linhas rótulo/valor; ação como linha azul |
| Controle de nível | Botão em pílula com o estado atual e "mudar" |

## Telas de referência no canvas

| # | Tela | Destino |
|---|---|---|
| 1 | Atender | fila, conversa, ficha |
| 2 | Lia | recepção, degraus, habilidades e alçadas, regras de passagem |
| 2b | Téo | avisos proativos, fontes de análise, limites |
| 3 | Ensaio | cenários, raciocínio em passos, correção, critério de degrau |
| 4 | Operação | números, aprovações, recepção por empresa, equipe, alertas |
| 5 | Hub | escolher empresa, trocar de empresa, envio segurado |
| 6 | Celular | fila → conversa → ficha em pilha |

## Responsivo

- **Largo:** menu, fila, conversa, ficha.
- **Notebook:** a ficha vira painel que abre sob demanda.
- **Tablet:** fila e conversa; ficha como painel deslizante.
- **Celular:** pilha de navegação (fila → conversa → ficha) e barra inferior com quatro destinos. Nunca três colunas espremidas.

## Acessibilidade

WCAG AA; foco visível; alvo de toque de 44 px; estado nunca só por cor (sempre texto junto); respeitar `prefers-reduced-motion`.
