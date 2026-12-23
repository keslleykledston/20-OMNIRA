import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AppearanceMenu } from '../components/AppearanceMenu'
import { BrandMark } from '../components/BrandMark'
import { BRAND_KEY, installAppearance, MODE_KEY, setAppearance } from '../lib/appearance'

const root = document.documentElement
const shown = () => [root.getAttribute('data-theme'), root.getAttribute('data-brand'), document.querySelector('meta[name="theme-color"]')?.getAttribute('content')]
const initScript = readFileSync(resolve(__dirname, '../../public/theme-init.js'), 'utf8')

let systemListeners: (() => void)[] = []
let systemIsDark = false
beforeEach(() => {
  localStorage.clear()
  systemListeners = []
  systemIsDark = false
  vi.stubGlobal('matchMedia', () => ({ get matches() { return systemIsDark }, addEventListener: (_: string, l: () => void) => systemListeners.push(l) }))
  document.head.innerHTML = '<meta name="theme-color" content="">'
  act(() => setAppearance({ mode: 'light', brand: 'omnira' }))
  localStorage.clear()
})
afterEach(() => void vi.unstubAllGlobals())

describe('aparência', () => {
  it('sem escolha fica claro + OMNIRA, mesmo com o sistema no escuro', () => {
    systemIsDark = true
    installAppearance()
    expect(shown()).toEqual(['light', 'omnira', '#0a6a93'])
  })

  it('o script do <head> e o bundle chegam ao mesmo resultado em todas as combinações', () => {
    for (const dark of [false, true])
      for (const mode of [null, 'light', 'dark', 'auto', 'lixo'])
        for (const brand of [null, 'omnira', 'k3g', 'lixo']) {
          systemIsDark = dark
          localStorage.clear()
          if (mode) localStorage.setItem(MODE_KEY, mode)
          if (brand) localStorage.setItem(BRAND_KEY, brand)
          new Function(initScript)()
          const early = shown()
          installAppearance()
          expect(shown(), `${dark} ${mode} ${brand}`).toEqual(early)
        }
  })

  it('as duas entradas carregam o script antes do bundle, e o nginx não o guarda por um ano', () => {
    for (const f of ['index.html', 'admin.html']) {
      const html = readFileSync(resolve(__dirname, '../..', f), 'utf8')
      expect(html.indexOf('src="/theme-init.js"'), f).toBeGreaterThan(html.indexOf('theme-color'))
      expect(html.indexOf('src="/theme-init.js"'), f).toBeLessThan(html.indexOf('type="module"'))
    }
    expect(readFileSync(resolve(__dirname, '../../nginx.conf'), 'utf8')).toContain('location = /theme-init.js')
  })

  it('no automático acompanha o sistema; no claro, não', () => {
    installAppearance()
    act(() => setAppearance({ mode: 'auto' }))
    systemIsDark = true
    act(() => systemListeners.forEach((l) => l()))
    expect(shown()[0]).toBe('dark')
    act(() => setAppearance({ mode: 'light' }))
    act(() => systemListeners.forEach((l) => l()))
    expect(shown()[0]).toBe('light')
  })

  it('a escolha em outra aba chega a esta', () => {
    installAppearance()
    localStorage.setItem(BRAND_KEY, 'k3g')
    act(() => void window.dispatchEvent(new StorageEvent('storage', { key: BRAND_KEY })))
    expect(shown()[1]).toBe('k3g')
  })

  it('o menu troca modo e identidade, guarda a escolha, muda o logotipo e fecha com Esc', async () => {
    const user = userEvent.setup()
    render(<><BrandMark label="OMNIRA" /><AppearanceMenu /></>)
    const trigger = screen.getByRole('button', { name: 'Aparência' })
    await user.click(trigger)
    await user.click(screen.getByRole('radio', { name: 'Escuro' }))
    await user.click(screen.getByRole('radio', { name: 'K3G Solutions' }))
    expect(shown()).toEqual(['dark', 'k3g', '#051830'])
    expect([localStorage.getItem(MODE_KEY), localStorage.getItem(BRAND_KEY)]).toEqual(['dark', 'k3g'])
    expect(screen.getByRole('img', { name: 'K3G Solutions' })).toBeInTheDocument()
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(trigger).toHaveFocus()
  })
})
