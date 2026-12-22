import { useMemo, useState } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Card, EmptyState, ErrorState, PageHeader, PermissionState, SearchField, Skeleton, StatusBadge } from '../components/primitives'
import { GroupAccountLink } from '../components/groups/GroupAccountLink'
import { ManageGroupsModal } from '../components/groups/ManageGroupsModal'
import {
  GROUP_CATEGORY_LABEL,
  GROUP_CATEGORY_OPTIONS,
  GROUP_PURPOSE_LABEL,
  groupCategory,
  isUncategorized,
  purposeForCategory,
  type GroupCategory,
} from '../lib/groupModel'
import { groupErrorMessage, groupsAPI, type Group } from '../lib/groups'
import { getTenantId } from '../lib/session'
import { showToast } from '../lib/toast'
import { useAccess } from '../lib/useAccess'

const selectClass =
  'rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-sm text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary'

type LineFilter = 'connected' | 'all' | string
type CategoryFilter = 'all' | 'none' | GroupCategory

const isConnected = (g: Group) => !g.connection_status || g.connection_status === 'active'
const lineLabel = (g: Group) => g.connection_account || g.connection_id.slice(0, 8)

// Configuração de grupos: cada grupo guardado da empresa numa linha, com a categoria (cliente direto, cliente
// indireto, fornecedor, interno, outros) e o cliente do CRM a que ele pertence. Só para quem administra grupos
// (group.manage); o servidor recusa a lista completa a qualquer outra pessoa. A categoria é uma leitura da
// mesma classificação do grupo (purpose), e o cliente é o mesmo vínculo que abre chamado no CRM pelo grupo.
export default function GroupSettingsPage() {
  const tenantId = getTenantId()
  const queryClient = useQueryClient()
  const access = useAccess()
  const canManage = access.can('group.manage')
  const [search, setSearch] = useState('')
  const [line, setLine] = useState<LineFilter>('connected')
  const [category, setCategory] = useState<CategoryFilter>('all')
  const [onlyUnlinked, setOnlyUnlinked] = useState(false)
  const [managing, setManaging] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const groups = useQuery({
    queryKey: ['groups-list', tenantId, 'settings'],
    queryFn: groupsAPI.listAll,
    enabled: canManage,
    retry: false,
  })
  const all = groups.data ?? []

  const lines = useMemo(() => {
    const seen = new Map<string, { label: string; connected: boolean }>()
    for (const g of all) if (!seen.has(g.connection_id)) seen.set(g.connection_id, { label: lineLabel(g), connected: isConnected(g) })
    return [...seen.entries()].map(([id, v]) => ({ id, ...v }))
  }, [all])
  const hasDisconnected = lines.some((l) => !l.connected)

  const inLine = all.filter((g) => (line === 'all' ? true : line === 'connected' ? isConnected(g) : g.connection_id === line))
  const needle = search.trim().toLowerCase()
  const shown = inLine
    .filter((g) => !needle || g.name.toLowerCase().includes(needle) || (g.account_name ?? '').toLowerCase().includes(needle))
    .filter((g) => (category === 'all' ? true : category === 'none' ? isUncategorized(g) : !isUncategorized(g) && groupCategory(g.purpose) === category))
    .filter((g) => !onlyUnlinked || !g.account_id)
    .sort((a, b) => a.name.localeCompare(b.name, 'pt-BR'))
  const uncategorized = inLine.filter(isUncategorized).length
  const unlinked = inLine.filter((g) => !g.account_id).length

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ['groups-list', tenantId] })
    void queryClient.invalidateQueries({ queryKey: ['groups-accounts-summary'] })
  }
  const setCategoryOf = useMutation({
    // Choosing the category a pending group already shows ("Outros") changes no tag, so the reading is turned on
    // explicitly: picking a category is the administrator's decision about the group either way.
    mutationFn: ({ group, to }: { group: Group; to: GroupCategory }) => {
      const purpose = purposeForCategory(to, group.purpose)
      return purpose === group.purpose ? groupsAPI.setEnabled(group.id, true) : groupsAPI.setPurpose(group.id, purpose)
    },
    onMutate: () => setError(null),
    onSuccess: (saved, { to }) => {
      showToast(`${saved.name || 'Grupo'}: ${GROUP_CATEGORY_LABEL[to]}.`)
      refresh()
    },
    onError: (err) => setError(groupErrorMessage(err)),
  })
  const setReading = useMutation({
    mutationFn: ({ group, enabled }: { group: Group; enabled: boolean }) => groupsAPI.setEnabled(group.id, enabled),
    onMutate: () => setError(null),
    onSuccess: refresh,
    onError: (err) => setError(groupErrorMessage(err)),
  })

  if (!access.isLoading && !canManage) {
    return (
      <div className="px-6 py-6 lg:px-8 lg:py-8">
        <PermissionState message="Você não tem permissão para configurar os grupos." />
      </div>
    )
  }

  return (
    <div>
      <PageHeader
        title="Configuração de grupos"
        description="Diga o que cada grupo do WhatsApp é para a empresa e a qual cliente do CRM ele pertence."
        actions={
          <div className="flex flex-wrap items-center gap-2">
            <Link to="/groups" className="text-sm font-medium text-accent-primary hover:underline">
              Voltar para Grupos
            </Link>
            <Button variant="secondary" onClick={() => setManaging(true)}>
              Adicionar grupos do WhatsApp
            </Button>
          </div>
        }
      />
      <div className="space-y-4 px-4 py-6 sm:px-6 lg:px-8 lg:py-8">
        <div className="flex flex-wrap items-end gap-3">
          <div className="w-full max-w-xs">
            <SearchField placeholder="Buscar por grupo ou cliente" value={search} onChange={(e) => setSearch(e.target.value)} onClear={() => setSearch('')} aria-label="Buscar grupos" />
          </div>
          {(lines.length > 1 || hasDisconnected) && (
            <label className="flex flex-col gap-1 text-xs text-text-secondary">
              Linha
              <select aria-label="Filtrar por linha" className={selectClass} value={line} onChange={(e) => setLine(e.target.value)}>
                <option value="connected">Linhas conectadas</option>
                <option value="all">Todas as linhas</option>
                {lines.map((l) => (
                  <option key={l.id} value={l.id}>
                    {l.label}
                    {l.connected ? '' : ' (desconectada)'}
                  </option>
                ))}
              </select>
            </label>
          )}
          <label className="flex flex-col gap-1 text-xs text-text-secondary">
            Categoria
            <select aria-label="Filtrar por categoria" className={selectClass} value={category} onChange={(e) => setCategory(e.target.value as CategoryFilter)}>
              <option value="all">Todas</option>
              <option value="none">Sem categoria</option>
              {GROUP_CATEGORY_OPTIONS.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </select>
          </label>
          <label className="flex items-center gap-1.5 pb-2 text-sm text-text-secondary">
            <input type="checkbox" checked={onlyUnlinked} onChange={(e) => setOnlyUnlinked(e.target.checked)} />
            Só sem cliente vinculado
          </label>
        </div>

        {groups.isSuccess && inLine.length > 0 && (
          <p className="text-sm text-text-secondary" aria-live="polite">
            {inLine.length} {inLine.length === 1 ? 'grupo' : 'grupos'} · {uncategorized} sem categoria · {unlinked} sem cliente vinculado
          </p>
        )}
        {error && <ErrorState title="Não foi possível concluir" message={error} isDismissible onDismiss={() => setError(null)} />}
        {groups.isLoading && <Skeleton className="h-40" />}
        {groups.isError && <ErrorState message={groupErrorMessage(groups.error)} action={{ label: 'Tentar novamente', onClick: () => { void groups.refetch() } }} />}
        {groups.isSuccess && inLine.length === 0 && (
          <EmptyState
            title="Nenhum grupo nesta linha ainda"
            description='Use "Adicionar grupos do WhatsApp" para escolher os grupos que o OMNIRA deve ler.'
          />
        )}
        {groups.isSuccess && inLine.length > 0 && shown.length === 0 && <p className="text-sm text-text-secondary">Nenhum grupo corresponde aos filtros.</p>}

        {shown.length > 0 && (
          <Card padding="compact">
            <ul className="divide-y divide-border-subtle" aria-label="Grupos">
              {shown.map((g) => {
                const pending = isUncategorized(g)
                const current = groupCategory(g.purpose)
                const isClient = !pending && (current === 'direct_client' || current === 'indirect_client')
                return (
                  <li
                    key={g.id}
                    aria-label={g.name || 'Grupo sem nome'}
                    className="grid grid-cols-1 gap-3 py-3 md:grid-cols-[minmax(0,2fr)_11rem_minmax(0,2fr)_auto] md:items-start"
                  >
                    <div className="min-w-0">
                      <p className="truncate font-medium text-text-primary">{g.name || 'Grupo sem nome'}</p>
                      <p className="mt-0.5 flex flex-wrap items-center gap-1.5 text-xs text-text-tertiary">
                        <span>Linha {lineLabel(g)}</span>
                        {!isConnected(g) && <Badge size="xs" variant="warning">linha desconectada</Badge>}
                        {g.is_alert_channel && <Badge size="xs">canal de alerta</Badge>}
                      </p>
                    </div>
                    <label className="flex flex-col gap-1 text-xs text-text-secondary">
                      <span className="md:sr-only">Categoria</span>
                      <select
                        aria-label={`Categoria de ${g.name || 'grupo sem nome'}`}
                        className={selectClass}
                        value={pending ? '' : current}
                        disabled={setCategoryOf.isPending}
                        onChange={(e) => setCategoryOf.mutate({ group: g, to: e.target.value as GroupCategory })}
                      >
                        {pending && (
                          <option value="" disabled>
                            Escolher...
                          </option>
                        )}
                        {GROUP_CATEGORY_OPTIONS.map((o) => (
                          <option key={o.value} value={o.value}>
                            {o.label}
                          </option>
                        ))}
                      </select>
                      {!pending && GROUP_PURPOSE_LABEL[g.purpose] !== GROUP_CATEGORY_LABEL[current] && (
                        <span className="text-[11px] text-text-tertiary">{GROUP_PURPOSE_LABEL[g.purpose]}</span>
                      )}
                    </label>
                    <div className="min-w-0">
                      <p className="mb-1 text-xs text-text-secondary md:sr-only">Cliente do CRM</p>
                      <GroupAccountLink group={g} canManage />
                      {isClient && !g.account_id && (
                        <p className="mt-1 text-[11px] text-status-warning">
                          {current === 'indirect_client' ? 'Vincule o cliente direto por quem este grupo chega.' : 'Vincule o cliente para abrir chamado no CRM por este grupo.'}
                        </p>
                      )}
                    </div>
                    <div className="flex items-center gap-2 md:justify-end">
                      {g.enabled ? (
                        <StatusBadge status="success" size="sm">Lendo</StatusBadge>
                      ) : g.reading_state === 'excluded' ? (
                        <StatusBadge status="default" size="sm">Desligado</StatusBadge>
                      ) : (
                        <StatusBadge status="warning" size="sm">Aguardando categoria</StatusBadge>
                      )}
                      <Button
                        size="sm"
                        variant="secondary"
                        disabled={setReading.isPending}
                        onClick={() => setReading.mutate({ group: g, enabled: !g.enabled })}
                        aria-label={`${g.enabled ? 'Desligar leitura de' : 'Ligar leitura de'} ${g.name || 'grupo sem nome'}`}
                      >
                        {g.enabled ? 'Desligar' : 'Ligar'}
                      </Button>
                    </div>
                  </li>
                )
              })}
            </ul>
          </Card>
        )}
      </div>
      <ManageGroupsModal open={managing} onClose={() => { setManaging(false); refresh() }} />
    </div>
  )
}
