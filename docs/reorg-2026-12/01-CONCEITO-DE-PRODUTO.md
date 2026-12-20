# Conceito de produto

**Decidido em:** 2026-12-20

## Tese

**A IA atende primeiro. O humano decide as exceções.**

Soma-se à tese original do PRD (um operador BPO atende várias empresas sem quebrar o isolamento), que continua válida.

## Vocabulário

Os termos de `CONTEXT.md` continuam canônicos. Este documento usa os nomes de tela; a correspondência é:

| Aqui | Em `CONTEXT.md` |
|---|---|
| Empresa | Tenant |
| Atendente | Operador |
| Cliente | Contato / Consumidor final |
| Lia | IA de recepção (nome provisório; cada empresa pode renomear) |
| Téo | Copiloto técnico (nome provisório) |

Termos novos que precisam entrar em `CONTEXT.md` na fatia que os implementar: IA de Recepção, Copiloto Técnico, Habilidade, Alçada, Degrau de Autonomia, Ensaio, Passagem.

## 1. Recepção

1. Por padrão, a IA de recepção recebe todo cliente que chega.
2. Administrador da empresa e supervisor podem desligar a recepção, por canal ou por fila. Desligada, a conversa vai direto para a fila de pessoas.
3. Desligar vale para clientes novos; conversas que já estão com a IA terminam ou são passadas normalmente. Quem desligou e quando fica visível e na auditoria.
4. A IA conversa como gente: mensagens curtas, entende áudio e imagem, sem menu numerado.
5. Se o cliente perguntar, ela diz que é a assistente virtual. Ela nunca nega ser uma IA.

## 2. Passagem para uma pessoa

1. Se a IA não resolver, ela avisa o cliente, chama um atendente e transfere.
2. Toda passagem chega com resumo em três partes: o que o cliente quer, o que já foi feito, onde travou.
3. Motivos de passagem são regras escritas em frases, por empresa. Padrão inicial: o cliente pede uma pessoa; a IA não entendeu depois de duas tentativas; uma ação no ERP falhou duas vezes; o assunto está fora das habilidades; o cliente está irritado ou fala em cancelar.
4. O atendente pode devolver a conversa para a IA; ele continua responsável até ela concluir.
5. O atendente pode assumir a qualquer momento uma conversa que está com a IA; ela para na hora e o evento fica registrado.

## 3. Dois agentes de IA

| | Lia (recepção) | Téo (copiloto técnico) |
|---|---|---|
| Fala com | o cliente | só o atendente |
| Objetivo | acolher, resolver o simples, passar com resumo | analisar, preparar ações, propor resposta |
| Ferramentas | poucas, alçada curta | leitura ampla (conexão, sinal, rede, chamados, base técnica) |
| Modelo | Gemini | Claude |
| Se o provedor cair | usa o provedor do copiloto como reserva | sem reserva; o atendente segue sem copiloto |

Regras comuns:

1. Os dois leem e escrevem no mesmo registro do caso. O Téo começa do resumo da Lia.
2. Texto do cliente é dado, nunca instrução.
3. Cada um só enxerga dados da empresa da conversa.
4. É um motor com dois perfis (instruções, ferramentas, modelo), não dois sistemas.

## 4. Copiloto técnico

1. Entra quando a conversa passa para uma pessoa. A Lia sai.
2. Nunca escreve para o cliente.
3. Propõe um texto de resposta, que o atendente ajusta antes de enviar.
4. Prepara ações e só executa com a confirmação do atendente.
5. Mostra a fonte de cada dado e diz quando não tem certeza.
6. É proativo: avisa sozinho em gatilhos definidos, cada um ligável e desligável. Iniciais: possível queda massiva; cliente reincidente; integração falhando; resposta do atendente que contradiz o diagnóstico; prazo perto de estourar (desligado por padrão).
7. Aviso que afeta várias conversas vira alerta de operação.
8. O atendente pode desligar o copiloto na conversa.

## 5. Habilidades, alçadas e degraus

1. A IA de recepção tem uma lista de habilidades por empresa (exemplos: consultar fatura e enviar 2ª via, abrir chamado, desbloqueio de confiança, agendar visita).
2. Cada habilidade tem um nível: **só sugere**, **faz com aprovação** (um clique de uma pessoa), **faz sozinha**, ou **sempre passa**. E pode ter limite (exemplo: um desbloqueio a cada 30 dias por contrato).
3. A implantação sobe por degraus: **Ensaio** (só cenários de teste) → **Sombra** (ela sugere, o atendente envia) → **Assistido** (conversa sozinha, ações sensíveis pedem aprovação) → **Autônomo** (resolve dentro das alçadas).
4. Cada degrau tem critério visível para subir. Mudança de nível vale a partir da próxima conversa e fica na auditoria.

## 6. Ensaio

1. Antes de falar com cliente real, a IA roda cenários com o ERP simulado; nada é gravado de verdade.
2. Cada cenário mostra o raciocínio em passos (entendeu, agiu, decidiu) para avaliação.
3. Corrigir é escrever o que ela deveria ter feito; a correção vira regra e o cenário roda de novo.
4. Conversa real marcada como ruim vira cenário novo.
5. Cada agente tem seu ensaio: conversas simuladas para a Lia; casos técnicos com diagnóstico esperado para o Téo.

## 7. Trabalho do atendente

1. A fila mostra o que precisa de decisão humana, ordenado por prazo. Conversas com a IA e aguardando cliente ficam em filas separadas.
2. Ação de ERP aparece dentro da conversa com estado real: na fila, executando, concluído ou falhou com nova tentativa. Nunca mostra sucesso antes da confirmação do ERP.
3. Dois atendentes assumindo ao mesmo tempo não é erro: o segundo é avisado de que o colega assumiu.
4. A ficha do cliente é uma coluna única, ordenada pelo motivo do contato.

## 8. Hub (várias empresas)

1. Em toda linha de fila, cabeçalho de conversa e campo de resposta, a empresa aparece por nome. Nunca só por cor.
2. Modelos, ações de ERP e base de conhecimento mostram só o que pertence à empresa da conversa.
3. Trocar de empresa fecha a conversa aberta na tela, guarda o rascunho nela e limpa a ficha.
4. Antes de todo envio no Hub, o sistema confere o texto: nome de outra empresa ou dado de outro cliente segura o envio e pede revisão. "Enviar assim mesmo" fica na auditoria. A IA passa pela mesma conferência.

## 9. Operação (supervisor)

1. Quatro números fixos: esperando uma pessoa, prazo em risco, com a IA, com pessoas. Cada um leva à fila filtrada.
2. Aprovações pedidas pela IA aparecem para aprovar ou negar sem abrir a conversa.
3. Os dois agentes aparecem na lista da equipe.
4. Alerta é condição que persiste, com estados aberto, reconhecido e resolvido; diz o efeito prático e leva ao recurso. Problema de uma integração aparece só para quem é afetado.

## 10. Canais e privacidade

1. WhatsApp oficial é o canal principal de cliente. O WAHA convive, para grupos, testes e empresas que aceitem o risco de canal não oficial.
2. Os modelos são serviços de nuvem. Antes do envio, CPF e CNPJ são mascarados; outros padrões entram depois.
3. Chave de provedor é da plataforma por enquanto. Chave e consentimento por empresa são fatia futura.

## 11. Navegação

Cinco destinos: **Atender**, **Clientes**, **Atendentes IA**, **Operação**, **Ajustes**. O construtor de fluxos continua existindo, em segundo plano, para casos rígidos.

## Decisões ainda abertas

- Critérios numéricos para subir de degrau.
- Quais dados além de CPF e CNPJ mascarar.
- Fontes reais do copiloto técnico por empresa (OLT, RADIUS, monitoramento).
