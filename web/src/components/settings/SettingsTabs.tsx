import { Link, useLocation } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import clsx from 'clsx'
import { getTenantId } from '../../lib/session'
import { tenantAuditAPI } from '../../lib/tenantAudit'
import { useAccess } from '../../lib/useAccess'

/** The Auditoria tab exists for whoever the server lets read it: audit.read in the effective access AND the API answering (a 403 or any failure keeps it hidden)
 *  (attending through a Hub, for instance, the server refuses it whatever the keys say). */
export function useAuditTabVisible(): boolean {
  const tenantId = getTenantId()
  const access = useAccess()
  const canRead = access.can('audit.read')
  const probe = useQuery({
    queryKey: ['tenant-audit-access', tenantId],
    queryFn: () => tenantAuditAPI.list({}, undefined, 1),
    enabled: canRead,
    retry: false,
    staleTime: 5 * 60_000,
  })
  // shown only once the server has answered yes: no tab that flashes and then vanishes on a 403
  return canRead && probe.isSuccess
}

const TAB_CLASS = 'shrink-0 whitespace-nowrap border-b-2 px-3 py-2 text-sm font-medium no-underline transition-colors focus-visible:ring-2 focus-visible:ring-accent-primary'

/** Tabs of Configurações: Geral (organisation preferences), Respostas rápidas and, when allowed, Auditoria (read-only). */
export function SettingsTabs() {
  const { pathname } = useLocation()
  const showAudit = useAuditTabVisible()
  const tabs = [
    { to: '/settings/general', label: 'Geral' },
    { to: '/settings/quick-replies', label: 'Respostas rápidas' },
    ...(showAudit ? [{ to: '/settings/audit', label: 'Auditoria' }] : []),
  ]
  if (tabs.length < 2) return null
  return (
    <nav aria-label="Seções de configurações" className="flex gap-1 overflow-x-auto border-b border-border-subtle px-6 lg:px-8">
      {tabs.map((t) => {
        const active = pathname === t.to
        return (
          <Link
            key={t.to}
            to={t.to}
            aria-current={active ? 'page' : undefined}
            className={clsx(TAB_CLASS, active ? 'border-accent-primary text-accent-primary' : 'border-transparent text-text-secondary hover:text-text-primary')}
          >
            {t.label}
          </Link>
        )
      })}
    </nav>
  )
}
