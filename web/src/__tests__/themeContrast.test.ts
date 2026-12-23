import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

// Contraste WCAG AA dos tokens em cada combinação de aparência, lido dos próprios arquivos CSS.
const css = ['tokens', 'themes'].map((f) => readFileSync(resolve(__dirname, `../design/${f}.css`), 'utf8')).join('\n').replace(/\/\*[\s\S]*?\*\//g, '')
const blocks = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map(([, selector, body]) => ({
  selector: selector.trim(),
  vars: Object.fromEntries([...body.matchAll(/(--[\w-]+):\s*([^;]+);/g)].map((m) => [m[1], m[2].trim()])),
}))

type Vars = Record<string, string>
const attrs = (selector: string) => [...selector.matchAll(/data-(theme|brand)='(\w+)'/g)].map((m) => m[2])
function tokens(theme: string, brand: string, scope: string[] = []): Vars {
  const own = blocks.filter((b) => b.selector.startsWith(':root') && attrs(b.selector).every((a) => a === theme || a === brand))
  const at = (part: string) => own.filter((b) => (b.selector.split(' ').slice(1).pop() ?? '') === part).map((b) => b.vars)
  return Object.assign({}, ...at(''), ...scope.flatMap(at))
}
const value = (v: Vars, name: string): string => {
  const ref = v[name]?.match(/^var\((--[\w-]+)\)$/)
  return ref ? value(v, ref[1]) : v[name]
}
const luminance = (hex: string) => {
  const [r, g, b] = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4))
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}
const contrast = (a: string, b: string) => {
  const [x, y] = [luminance(a), luminance(b)].sort((p, q) => q - p)
  return (x + 0.05) / (y + 0.05)
}

const PAIRS: [string, string, number][] = [
  ...['canvas', 'surface', 'surface-muted', 'surface-tertiary', 'surface-hover'].flatMap((bg) => [
    [`text-primary`, bg, 4.5], ['text-secondary', bg, 4.5], ['text-tertiary', bg, 4.5],
  ] as [string, string, number][]),
  ...['canvas', 'surface', 'surface-muted', 'accent-primary-soft'].map((bg) => ['accent-text', bg, 4.5] as [string, string, number]),
  ['link', 'surface', 4.5], ['link', 'canvas', 4.5],
  ['text-on-accent', 'accent-primary', 4.5], ['text-on-accent', 'accent-primary-hover', 4.5],
  ...['success', 'warning', 'danger', 'info'].flatMap((s) => [
    [`status-${s}-text`, `status-${s}-soft`, 4.5], [`status-${s}-text`, 'surface', 4.5], ['text-primary', `status-${s}-soft`, 4.5],
  ] as [string, string, number][]),
]

function failures(v: Vars, pairs: [string, string, number][]) {
  return pairs.map(([fg, bg, min]) => ({ pair: `${fg} / ${bg}`, ratio: +contrast(value(v, `--color-${fg}`), value(v, `--color-${bg}`)).toFixed(2), min })).filter((r) => !(r.ratio >= r.min))
}

describe('contraste dos temas', () => {
  // O claro OMNIRA é o tema anterior, sem mudança: não é o objeto deste teste (alguns pares dele ficam pouco abaixo de 4,5).
  for (const [theme, brand] of [['dark', 'omnira'], ['light', 'k3g'], ['dark', 'k3g']]) {
    it(`${brand} ${theme}`, () => {
      const v = tokens(theme, brand)
      expect(failures(v, PAIRS)).toEqual([])
      for (const bg of ['canvas', 'surface']) expect(contrast(value(v, '--focus-ring-color'), value(v, `--color-${bg}`)), `foco / ${bg}`).toBeGreaterThanOrEqual(3)
    })
  }

  it('botões de perigo e sucesso com texto branco no escuro', () => {
    for (const brand of ['omnira', 'k3g']) expect(failures(tokens('dark', brand), ['danger', 'danger-hover', 'success', 'success-hover'].map((s) => ['text-on-danger', `status-${s}`, 4.5]))).toEqual([])
  })

  it('barra lateral azul-marinho da K3G no claro, e o topo branco do logotipo', () => {
    const pairs = PAIRS.filter(([fg, bg]) => /^(text-(primary|secondary|tertiary)|accent-text)$/.test(fg) && /^(surface|surface-muted|surface-hover|accent-primary-soft)$/.test(bg))
    expect(failures(tokens('light', 'k3g', ['.shell-sidebar']), pairs)).toEqual([])
    const top = { ...tokens('light', 'k3g', ['.shell-sidebar', '.shell-brand']), '--color-surface': '#FFFFFF' }
    expect(failures(top, pairs.filter(([fg, bg]) => fg.startsWith('text-') && /^surface(-muted)?$/.test(bg)))).toEqual([])
  })

  it('o claro OMNIRA continua com os mesmos valores de antes', () => {
    const v = tokens('light', 'omnira')
    expect([value(v, '--color-accent-text'), value(v, '--color-link'), value(v, '--color-link-hover'), value(v, '--color-text-on-accent'), value(v, '--focus-ring-color')]).toEqual(['#106661', '#167E7A', '#106661', '#FFFFFF', '#167E7A'])
  })
})
