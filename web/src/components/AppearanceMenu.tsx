import { useEffect, useId, useRef, useState } from 'react'
import clsx from 'clsx'
import { Icon, type IconName } from './primitives/Icon'
import { setAppearance, useAppearance, type AppearanceBrand, type AppearanceMode } from '../lib/appearance'

const MODES: { value: AppearanceMode; label: string; icon: IconName }[] = [
  { value: 'light', label: 'Claro', icon: 'sun' },
  { value: 'dark', label: 'Escuro', icon: 'moon' },
  { value: 'auto', label: 'Automático', icon: 'monitor' },
]
// As duas cores são amostras fixas da identidade: não acompanham o tema em uso.
const BRANDS: { value: AppearanceBrand; label: string; swatch: [string, string] }[] = [
  { value: 'omnira', label: 'OMNIRA', swatch: ['#167E7A', '#E0F1EF'] },
  { value: 'k3g', label: 'K3G Solutions', swatch: ['#051830', '#00A2DE'] },
]

const option = (checked: boolean) =>
  clsx(
    'relative flex min-w-0 cursor-pointer items-center justify-center gap-2 rounded-control border px-2 text-body-sm transition-colors',
    'has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-accent-primary',
    checked ? 'border-accent-primary bg-accent-primary-soft font-semibold text-accent-primary' : 'border-border-subtle text-text-secondary hover:bg-surface-hover hover:text-text-primary',
  )

/** As escolhas em si: usadas no menu do cabeçalho e na gaveta "Mais" do celular. */
export function AppearanceOptions() {
  const { mode, brand } = useAppearance()
  const name = useId()
  return (
    <div className="space-y-4">
      <fieldset className="m-0 border-0 p-0">
        <legend className="mb-2 text-xs font-semibold text-text-secondary">Modo</legend>
        <div className="grid grid-cols-3 gap-2">
          {MODES.map((m) => (
            <label key={m.value} className={clsx(option(mode === m.value), 'flex-col py-2 !gap-1 text-xs')}>
              <input type="radio" name={`${name}-mode`} className="sr-only" checked={mode === m.value} onChange={() => setAppearance({ mode: m.value })} />
              <Icon name={m.icon} size={18} />
              {m.label}
            </label>
          ))}
        </div>
      </fieldset>
      <fieldset className="m-0 border-0 p-0">
        <legend className="mb-2 text-xs font-semibold text-text-secondary">Identidade visual</legend>
        <div className="space-y-2">
          {BRANDS.map((b) => (
            <label key={b.value} className={clsx(option(brand === b.value), 'min-h-[40px] !justify-start')}>
              <input type="radio" name={`${name}-brand`} className="sr-only" checked={brand === b.value} onChange={() => setAppearance({ brand: b.value })} />
              <span aria-hidden="true" className="flex h-5 w-8 flex-shrink-0 overflow-hidden rounded border border-border-light">
                {b.swatch.map((c) => (
                  <span key={c} className="flex-1" style={{ backgroundColor: c }} />
                ))}
              </span>
              <span className="truncate">{b.label}</span>
              {brand === b.value && <Icon name="check" size={16} className="ml-auto flex-shrink-0" />}
            </label>
          ))}
        </div>
      </fieldset>
      <p className="m-0 text-xs text-text-tertiary">Vale só para você, neste navegador.</p>
    </div>
  )
}

export function AppearanceMenu({ className }: { className?: string }) {
  const { theme } = useAppearance()
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    if (!open) return
    const onDown = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setOpen(false)
        triggerRef.current?.focus()
      }
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [open])

  return (
    <div
      ref={ref}
      className={clsx('relative', className)}
      onBlur={(e) => {
        // Tab para fora fecha; relatedTarget nulo é clique em área sem foco, tratado acima.
        if (e.relatedTarget && !e.currentTarget.contains(e.relatedTarget)) setOpen(false)
      }}
    >
      <button
        ref={triggerRef}
        type="button"
        aria-label="Aparência"
        title="Aparência"
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="inline-flex h-9 w-9 items-center justify-center rounded-control text-text-secondary hover:bg-surface-hover hover:text-text-primary focus-visible:ring-2 focus-visible:ring-accent-primary"
      >
        <Icon name={theme === 'dark' ? 'moon' : 'sun'} size={18} />
      </button>
      {open && (
        <div role="dialog" aria-label="Aparência" className="absolute right-0 top-full z-50 mt-1 w-72 max-w-[calc(100vw-2rem)] rounded-card border border-border-subtle bg-surface p-4 shadow-lg">
          <AppearanceOptions />
        </div>
      )}
    </div>
  )
}
