import { useSyncExternalStore } from 'react'

// Aparência da interface, por pessoa e por navegador: o modo (claro, escuro ou o do sistema) e a identidade visual (OMNIRA ou K3G Solutions).
// Só apresentação: não depende da empresa atendida nem dá acesso a nada. Sem escolha, claro + OMNIRA, como sempre foi.
// public/theme-init.js repete esta regra antes do bundle carregar; mudou aqui, mude lá.
export type AppearanceMode = 'light' | 'dark' | 'auto'
export type AppearanceBrand = 'omnira' | 'k3g'
export interface Appearance {
  mode: AppearanceMode
  brand: AppearanceBrand
  /** O modo já resolvido: o que está na tela. */
  theme: 'light' | 'dark'
}

export const MODE_KEY = 'omnira.appearance.mode'
export const BRAND_KEY = 'omnira.appearance.brand'

function stored(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

const systemDark = () => (typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-color-scheme: dark)') : null)

function resolve(mode: string | null, brand: string | null): Appearance {
  const m: AppearanceMode = mode === 'dark' || mode === 'auto' ? mode : 'light'
  return { mode: m, brand: brand === 'k3g' ? 'k3g' : 'omnira', theme: m === 'dark' || (m === 'auto' && !!systemDark()?.matches) ? 'dark' : 'light' }
}

let current = resolve(stored(MODE_KEY), stored(BRAND_KEY))
const listeners = new Set<() => void>()

function apply(next: Appearance): void {
  current = next
  const root = document.documentElement
  root.setAttribute('data-theme', next.theme)
  root.setAttribute('data-brand', next.brand)
  document.querySelector('meta[name="theme-color"]')?.setAttribute('content', next.brand === 'k3g' ? '#051830' : next.theme === 'dark' ? '#15252A' : '#0a6a93')
  listeners.forEach((l) => l())
}

export function setAppearance(patch: { mode?: AppearanceMode; brand?: AppearanceBrand }): void {
  const mode = patch.mode ?? current.mode
  const brand = patch.brand ?? current.brand
  try {
    localStorage.setItem(MODE_KEY, mode)
    localStorage.setItem(BRAND_KEY, brand)
  } catch {
    /* vale só até recarregar */
  }
  apply(resolve(mode, brand))
}

/** Uma vez por entrada (main.tsx): aplica o que está guardado e segue o sistema e as outras abas. */
export function installAppearance(): void {
  const reload = () => apply(resolve(stored(MODE_KEY), stored(BRAND_KEY)))
  reload()
  systemDark()?.addEventListener?.('change', () => apply(resolve(current.mode, current.brand)))
  window.addEventListener('storage', (e) => {
    if (e.key === MODE_KEY || e.key === BRAND_KEY || e.key === null) reload()
  })
}

export function useAppearance(): Appearance {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l)
      return () => listeners.delete(l)
    },
    () => current,
  )
}
