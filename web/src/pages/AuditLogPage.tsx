import { useState } from 'react'
import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { Button, EmptyState, ErrorState, Input, LoadingState, PageHeader, PermissionState, StatusBadge } from '../components/primitives'
import { SettingsTabs } from '../components/settings/SettingsTabs'
import { getTenantId } from '../lib/session'
import { teamAPI } from '../lib/team'
import { AUDIT_GROUPS, tenantAuditAPI, tenantAuditFacts, tenantAuditLabel, type TenantAuditFilter } from '../lib/tenantAudit'
import { useAccess } from '../lib/useAccess'

const statusOf = (err: unknown) => (err as { response?: { status?: number } } | null)?.response?.status

const SELECT_CLASS =
  'h-10 w-full rounded-control border border-border-light bg-surface px-3 text-sm text-text-primary focus-visible:ring-2 focus-visible:ring-accent-primary'

// Configurações > Auditoria: who changed what in this company, newest first. Read-only; the server decides who reads it (audit.read) and
// sends a short list of facts per change, never the raw record.
export default function AuditLogPage() {
  const tenantId = getTenantId()
  const access = useAccess()
  const canRead = access.can('audit.read')
  const [filter, setFilter] = useState<TenantAuditFilter>({})
  const badPeriod = !!filter.from && !!filter.to && filter.from > filter.to

  const q = useInfiniteQuery({
    queryKey: ['tenant-audit', tenantId, filter],
    enabled: canRead && !badPeriod,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) => tenantAuditAPI.list(filter, pageParam),
    getNextPageParam: (last) => last.next || undefined,
    retry: false,
  })
  // the person filter needs the team list (membership.read); without it the filter is simply not offered
  const team = useQuery({ queryKey: ['team', tenantId], queryFn: teamAPI.list, enabled: canRead && access.can('membership.read'), retry: false })

  const forbidden = (!access.isLoading && !canRead) || statusOf(q.error) === 403
  const items = (q.data?.pages ?? []).flatMap((p) => p.items)
  const set = (patch: Partial<TenantAuditFilter>) => setFilter((f) => ({ ...f, ...patch }))
  const filtered = !!(filter.from || filter.to || filter.action || filter.actor)

  return (
    <div>
      <PageHeader title="Configurações" description="Preferências da organização." />
      <SettingsTabs />
      <div className="max-w-4xl px-6 py-6 lg:px-8 lg:py-8">
        {access.isLoading && <LoadingState message="Carregando…" />}
        {forbidden && <PermissionState message="Você não tem permissão para ver a auditoria desta empresa." />}
        {!access.isLoading && !forbidden && (
          <section aria-labelledby="audit-title" className="space-y-4">
            <div>
              <h2 id="audit-title" className="text-base font-semibold text-text-primary">Auditoria</h2>
              <p className="mt-1 text-sm text-text-secondary">
                Quem mudou o quê nesta empresa: acessos, filas, horários, canais e integrações. Somente leitura; o conteúdo das mensagens não aparece aqui.
              </p>
            </div>

            <div className="grid grid-cols-2 gap-3 rounded-card border border-border-subtle bg-surface p-4 lg:grid-cols-4">
              <Input id="audit-from" type="date" label="De" value={filter.from ?? ''} max={filter.to || undefined} onChange={(e) => set({ from: e.target.value || undefined })} />
              <Input id="audit-to" type="date" label="Até" value={filter.to ?? ''} min={filter.from || undefined} onChange={(e) => set({ to: e.target.value || undefined })} />
              <label className="col-span-2 flex flex-col gap-1.5 text-sm font-medium text-text-primary sm:col-span-1" htmlFor="audit-action">
                O quê
                <select id="audit-action" className={SELECT_CLASS} value={filter.action ?? ''} onChange={(e) => set({ action: e.target.value || undefined })}>
                  <option value="">Tudo</option>
                  {AUDIT_GROUPS.map((g) => <option key={g.value} value={g.value}>{g.label}</option>)}
                </select>
              </label>
              {team.data && (
                <label className="col-span-2 flex flex-col gap-1.5 text-sm font-medium text-text-primary sm:col-span-1" htmlFor="audit-actor">
                  Pessoa
                  <select id="audit-actor" className={SELECT_CLASS} value={filter.actor ?? ''} onChange={(e) => set({ actor: e.target.value || undefined })}>
                    <option value="">Todas</option>
                    {[...team.data].sort((a, b) => (a.name || a.email).localeCompare(b.name || b.email, 'pt-BR')).map((m) => (
                      <option key={m.user_id} value={m.user_id}>{m.name || m.email}</option>
                    ))}
                  </select>
                </label>
              )}
              {filtered && (
                <div className="col-span-2 lg:col-span-4">
                  <Button variant="tertiary" size="sm" onClick={() => setFilter({})}>Limpar filtros</Button>
                </div>
              )}
            </div>

            {badPeriod && <p role="alert" className="text-sm text-status-danger">A data inicial é depois da final.</p>}
            {!badPeriod && q.isLoading && <LoadingState message="Carregando auditoria…" />}
            {q.isError && statusOf(q.error) !== 403 && (
              <ErrorState message="Não foi possível carregar a auditoria." action={{ label: 'Tentar novamente', onClick: () => void q.refetch() }} />
            )}
            {q.data && items.length === 0 && (
              <EmptyState title="Nada registrado" description={filtered ? 'Nenhuma mudança para os filtros escolhidos.' : 'Ainda não há mudanças registradas nesta empresa.'} />
            )}
            {items.length > 0 && (
              <ol aria-label="Mudanças registradas, da mais recente para a mais antiga" className="m-0 list-none divide-y divide-border-subtle overflow-hidden rounded-card border border-border-subtle bg-surface p-0">
                {items.map((e) => (
                  <li key={e.id} className="flex flex-col gap-1 px-4 py-3 sm:flex-row sm:items-start sm:gap-4">
                    <time dateTime={e.at} className="shrink-0 text-xs text-text-tertiary sm:w-36 sm:pt-0.5">
                      {new Date(e.at).toLocaleString('pt-BR', { dateStyle: 'short', timeStyle: 'short' })}
                    </time>
                    <div className="min-w-0 flex-1">
                      <p className="m-0 flex flex-wrap items-center gap-2 text-sm font-medium text-text-primary">
                        {tenantAuditLabel(e.action)}
                        {e.outcome === 'failure' && <StatusBadge status="danger" size="xs">não concluída</StatusBadge>}
                        {e.via === 'hub' && <StatusBadge status="info" size="xs">pelo Hub</StatusBadge>}
                      </p>
                      {tenantAuditFacts(e) && <p className="m-0 text-xs text-text-tertiary">{tenantAuditFacts(e)}</p>}
                    </div>
                    <p className="m-0 shrink-0 text-xs text-text-secondary sm:w-44 sm:text-right">
                      {e.actor_name || (e.via === 'hub' ? 'Pessoa do Hub' : e.actor_id ? 'Pessoa sem nome' : 'Sistema')}
                    </p>
                  </li>
                ))}
              </ol>
            )}
            {q.hasNextPage && (
              <Button variant="secondary" size="sm" isLoading={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
                Carregar mais antigas
              </Button>
            )}
          </section>
        )}
      </div>
    </div>
  )
}
