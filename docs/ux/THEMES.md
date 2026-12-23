# Aparência: modo claro/escuro e identidade visual

## Decisão

Dois eixos independentes, escolhidos por cada pessoa no menu **Aparência** (cabeçalho; no celular, dentro de **Mais**):

| Eixo | Opções | Atributo no `<html>` |
|---|---|---|
| Modo | Claro, Escuro, Automático (segue o sistema) | `data-theme="light\|dark"` |
| Identidade | OMNIRA, K3G Solutions | `data-brand="omnira\|k3g"` |

O padrão continua claro + OMNIRA: quem não mexer em nada não vê mudança. A escolha fica no navegador (`omnira.appearance.mode` e `omnira.appearance.brand`); não vai ao servidor e vale para o aplicativo, o console `/admin` e a tela de entrada.

## Onde fica cada coisa

- `web/src/design/tokens.css`: valores do claro OMNIRA.
- `web/src/design/themes.css`: só o que muda no escuro e na K3G.
- `web/public/theme-init.js`: aplica a escolha antes da primeira pintura, para a tela escura não piscar branca. É um arquivo porque a página não executa script embutido. Repete a regra de `web/src/lib/appearance.ts`: mude os dois juntos.
- `web/src/components/BrandMark.tsx`: escolhe o logotipo.

## Regras para telas novas

1. Use as classes dos tokens (`bg-surface`, `text-text-primary`, `border-border-subtle`). Nada de `bg-white`, `text-gray-*` ou cor fixa.
2. Texto sobre fundo de acento é `text-on-accent`, nunca `text-white`: em três das quatro combinações ele é escuro.
3. Texto na cor de acento é `text-accent-primary`, que já aponta para um tom legível, diferente do tom de fundo.
4. Opacidade do Tailwind (`bg-accent-primary/10`) não funciona sobre os tokens: a classe não é gerada. Use a variante `-soft`.
5. Fundo branco fixo só para QR Code, documento e a bolinha dos interruptores.
6. Um token de cor novo entra também em `themes.css` e em `web/src/__tests__/themeContrast.test.ts`.

## Identidade K3G (manual da marca, 2019)

- Azul-marinho `#051830` e azul `#00A2DE`. O manual imprime `#051830` nos dois azuis; o valor do segundo foi tirado do próprio desenho.
- Branco sobre `#00A2DE` não atinge o contraste mínimo (4,5:1), então o texto dos botões é azul-marinho.
- Logotipo colorido só sobre branco; sobre fundo escuro, a versão branca. Largura mínima de 50 px, abaixo disso só o símbolo.
- As cores de situação (sucesso, atenção, erro) não mudam com a identidade.
- A interface continua com a fonte do sistema, nas duas identidades.

## Fora desta entrega

- Identidade padrão por empresa: precisa de configuração no servidor. Hoje a opção K3G aparece para pessoas de todas as empresas.
- Telas do Keycloak e a ajuda (`/ajuda`), que têm folhas de estilo próprias.
