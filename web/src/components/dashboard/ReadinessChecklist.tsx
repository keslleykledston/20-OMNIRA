import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import clsx from 'clsx'
import { Icon, Skeleton, StatusBadge } from '../primitives'
import { dismissReadiness, isReadinessDismissed, readinessAPI, readinessComplete, readinessItems, type ReadinessState } from '../../lib/readiness'
import { getTenantId } from '../../lib/session'

const STATE: Record<ReadinessState, { label: string; badge: 'success' | 'warning' | 'default' }> = {
  done: { label: 'Feito', badge: 'success' },
  pending: { label: 'Pendente', badge: 'warning' },
  optional: { label: 'Opcional', badge: 'default' },
}

// "Pronto para atender?": the company administrator's setup checklist, computed by the server from what already exists. Only rendered for
// whoever the Dashboard asks it for (tenant.manage); the server refuses anyone else and the block then simply does not exist. It goes away
// when every required item is done, and can be dismissed for this browser tab.
export default function ReadinessChecklist() {
  const tenantId = getTenantId()
  const [dismissed, setDismissed] = useState(() => isReadinessDismissed(tenantId))
  const q = useQuery({ queryKey: ['dashboard-readiness', tenantId], queryFn: readinessAPI.get, enabled: !dismissed, retry: false })

  if (dismissed) return null
  const status = (q.error as { response?: { status?: number } } | null)?.response?.status
  if (q.isError && (status === 403 || status === 404)) return null
  const items = q.data ? readinessItems(q.data) : []
  if (q.data && readinessComplete(items)) return null

  const required = items.filter((i) => i.state !== 'optional')
  const done = required.filter((i) => i.state === 'done').length

  return (
    <section aria-labelledby="dash-readiness" className="mb-6 overflow-hidden rounded-card border border-border-subtle bg-surface shadow-sm">
      <div className="flex items-start justify-between gap-3 border-b border-border-subtle px-5 py-4 sm:px-6">
        <div className="min-w-0">
          <h2 id="dash-readiness" className="text-body-md font-bold text-text-primary">Pronto para atender?</h2>
          <p className="mt-0.5 text-xs text-text-tertiary">
            {q.data ? `${done} de ${required.length} etapas concluídas` : 'O mínimo para começar a receber clientes'}
          </p>
        </div>
        <button
          type="button"
          onClick={() => {
            dismissReadiness(tenantId)
            setDismissed(true)
          }}
          className="inline-flex min-h-[36px] shrink-0 items-center gap-1 rounded-control px-2 text-xs font-medium text-text-secondary hover:bg-surface-muted hover:text-text-primary focus-visible:ring-2 focus-visible:ring-accent-primary"
        >
          <Icon name="close" size={14} />
          Ocultar nesta aba
        </button>
      </div>
      {q.data && (
        <div className="h-1 w-full bg-surface-muted" aria-hidden="true">
          <div className="h-1 bg-accent-primary transition-[width] motion-reduce:transition-none" style={{ width: `${required.length ? (done / required.length) * 100 : 0}%` }} />
        </div>
      )}
      <div className="p-5 sm:p-6">
        {q.isLoading && (
          <div aria-busy="true" className="space-y-3">
            <span className="sr-only">Carregando etapas</span>
            {[1, 2, 3].map((i) => <Skeleton key={i} width="w-full" height="h-10" />)}
          </div>
        )}
        {q.isError && (
          <div role="alert" className="flex flex-wrap items-center gap-3 rounded-control bg-status-danger-soft px-3 py-2 text-sm text-status-danger">
            <span className="flex-1">Não foi possível verificar a configuração.</span>
            <button type="button" onClick={() => void q.refetch()} className="rounded-control border border-status-danger-border bg-surface px-2 py-1 text-xs font-medium text-text-primary hover:bg-surface-hover">Tentar novamente</button>
          </div>
        )}
        {q.data && (
          <ol className="m-0 list-none divide-y divide-border-subtle p-0">
            {items.map((item) => (
              <li key={item.key} data-testid={`readiness-${item.key}`} className="flex flex-wrap items-center gap-x-3 gap-y-2 py-3 first:pt-0 last:pb-0">
                <span
                  aria-hidden="true"
                  className={clsx(
                    'flex h-7 w-7 shrink-0 items-center justify-center rounded-full',
                    item.state === 'done' ? 'bg-status-success-soft text-status-success' : item.state === 'pending' ? 'border-2 border-status-warning-border' : 'border border-dashed border-border-light',
                  )}
                >
                  {item.state === 'done' && <Icon name="check" size={16} />}
                </span>
                {/* below sm the state and the link go under the text, so the label keeps the width of the card */}
                <div className="min-w-0 flex-1 basis-[calc(100%-2.5rem)] sm:basis-0">
                  <p className={clsx('m-0 text-sm font-semibold', item.state === 'done' ? 'text-text-secondary' : 'text-text-primary')}>{item.label}</p>
                  {item.state !== 'done' && <p className="m-0 text-xs text-text-tertiary">{item.hint}</p>}
                </div>
                <div className="ml-10 flex items-center gap-3 sm:ml-0">
                  <StatusBadge status={STATE[item.state].badge} size="sm">{STATE[item.state].label}</StatusBadge>
                  {item.state !== 'done' && (
                    <Link to={item.to} className="inline-flex min-h-[36px] items-center text-xs font-medium text-accent-primary hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary">
                      {item.action}
                    </Link>
                  )}
                </div>
              </li>
            ))}
          </ol>
        )}
      </div>
    </section>
  )
}
