import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Input } from '../primitives'
import { accountsAPI } from '../../lib/accounts'
import { serviceAPI } from '../../lib/serviceContext'
import type { DelegatedTarget } from '../../lib/acting'
import { useDebounced } from '../../hooks/useDebounced'

interface Props {
  // The company now chosen (null = none) and what to do when the person picks another (null = back to "no company").
  value: string | null
  onChange: (customerId: string | null) => void
  // The contact of the attendance (null for a group). Its linked companies are the ones that may be chosen; with none, any company of the tenant may.
  contactId: string | null
  // A group with a company: the company is the group's and is only shown.
  lockedName?: string | null
  hub?: DelegatedTarget
  // Same cache scope the panel uses (per viewer's capacity and per Hub).
  scope: string
  disabled?: boolean
  // Name to show for `value` when the server has not told it (the group's company, for instance).
  knownName?: string | null
  ariaLabel?: string
}

// One component to pick the company of an attendance or of a demand. The server decides what is allowed (the contact's own companies, or any company when the
// contact has none); this only offers what it would accept: the linked companies as a list, or a search over the tenant's companies when there is no link.
export default function CompanyPicker({ value, onChange, contactId, lockedName, hub, scope, disabled = false, knownName, ariaLabel = 'Empresa' }: Props) {
  const [term, setTerm] = useState('')
  const [searching, setSearching] = useState(false)
  const [picked, setPicked] = useState<{ id: string; name: string } | null>(null)
  const debounced = useDebounced(term.trim(), 250)

  const ctx = useQuery({ queryKey: ['service-contact-context', scope, contactId], queryFn: () => serviceAPI.contactContext(contactId!, hub), enabled: !!contactId, retry: false })
  const linked = ctx.data?.customers ?? []
  const loadingLinks = !!contactId && ctx.isLoading
  const mustPickLinked = linked.length > 0

  const results = useQuery({
    queryKey: ['service-company-search', scope, debounced],
    queryFn: () => accountsAPI.list({ q: debounced, status: 'active', limit: 10 }, hub),
    enabled: searching && debounced.length >= 2 && !mustPickLinked,
    retry: false,
  })

  // the name of a company chosen earlier (by someone else, or before this screen opened)
  const nameOf = useQuery({
    queryKey: ['service-company-name', scope, value],
    queryFn: async () => (await accountsAPI.get(value!)) ?? null,
    enabled: !!value && lockedName == null && !hub && !mustPickLinked && !loadingLinks && !(picked && picked.id === value) && !knownName,
    retry: false,
    staleTime: 60_000,
  })

  if (lockedName !== undefined && lockedName !== null) {
    return <p className="m-0 break-words text-sm text-text-primary" aria-label={ariaLabel}>{lockedName}</p>
  }
  if (loadingLinks) return <p className="m-0 text-xs text-text-tertiary">Carregando empresas…</p>

  if (mustPickLinked) {
    if (linked.length === 1) return <p className="m-0 break-words text-sm text-text-primary" aria-label={ariaLabel}>{linked[0].name}</p>
    return (
      <select
        aria-label={ariaLabel}
        disabled={disabled}
        value={value && linked.some((c) => c.id === value) ? value : ''}
        onChange={(e) => { if (e.target.value) onChange(e.target.value) }}
        className="h-8 w-full min-w-0 rounded-control border border-border-subtle bg-surface px-2 text-sm text-text-primary focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-60"
      >
        <option value="" disabled>Escolha a empresa</option>
        {linked.map((c) => <option key={c.id} value={c.id}>{c.name}{c.is_primary ? ' (principal)' : ''}</option>)}
      </select>
    )
  }

  // no link to choose from: search any company of the tenant visible to this person
  const shownName = picked && picked.id === value ? picked.name : knownName || nameOf.data?.name
  if (value && !searching) {
    return (
      <div className="flex items-center justify-between gap-2">
        <span className="min-w-0 break-words text-sm text-text-primary">{shownName || 'Empresa escolhida'}</span>
        {!disabled && (
          <span className="flex flex-shrink-0 gap-2 text-xs">
            <button type="button" className="text-accent-primary hover:underline" onClick={() => setSearching(true)}>Trocar</button>
            <button type="button" className="text-text-secondary hover:underline" onClick={() => { setPicked(null); onChange(null) }}>Remover</button>
          </span>
        )}
      </div>
    )
  }
  if (disabled) return <p className="m-0 text-xs text-text-tertiary">Sem empresa.</p>
  return (
    <div className="space-y-1">
      <Input aria-label={`${ariaLabel}: buscar pelo nome`} placeholder="Buscar empresa pelo nome" value={term} maxLength={80} onFocus={() => setSearching(true)} onChange={(e) => { setTerm(e.target.value); setSearching(true) }} />
      {results.isError && <p className="m-0 text-xs text-text-tertiary">Não foi possível buscar as empresas.</p>}
      {results.isSuccess && (results.data ?? []).length === 0 && <p className="m-0 text-xs text-text-tertiary">Nenhuma empresa encontrada.</p>}
      {(results.data ?? []).length > 0 && (
        <ul role="listbox" aria-label="Empresas encontradas" className="m-0 max-h-40 list-none space-y-0.5 overflow-y-auto p-0">
          {(results.data ?? []).map((a) => (
            <li key={a.id} role="option" aria-selected={a.id === value}>
              <button type="button" className="w-full rounded-control px-2 py-1 text-left text-sm text-text-primary hover:bg-surface" onClick={() => { setPicked({ id: a.id, name: a.name }); setSearching(false); setTerm(''); onChange(a.id) }}>
                {a.name}
              </button>
            </li>
          ))}
        </ul>
      )}
      {value && <button type="button" className="text-xs text-text-secondary hover:underline" onClick={() => { setSearching(false); setTerm('') }}>Cancelar</button>}
    </div>
  )
}
