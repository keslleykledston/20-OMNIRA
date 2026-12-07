import { useMemo, useState } from 'react'
import clsx from 'clsx'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Icon, IconButton, PermissionState } from '../components/primitives'
import { GroupThread } from '../components/groups/GroupThread'
import { CommunityRow } from '../components/communities/CommunityRow'
import { CreateCommunityModal } from '../components/communities/CreateCommunityModal'
import { communitiesAPI, type OperationalType, OPERATIONAL_TYPE_LABEL } from '../lib/communities'
import { groupsAPI } from '../lib/groups'
import { getTenantId } from '../lib/session'
import { useAccess } from '../lib/useAccess'
import { useDebounced } from '../hooks/useDebounced'

// ADR-0061: a navegação do agente por Comunidade — um agrupador organizacional sobre grupos/conversas
// já existentes (nunca uma caixa de entrada paralela). Selecionar um grupo abre o MESMO GroupThread que a
// aba Grupos usa; Comunidades só decide ONDE ele aparece na lista, nunca reimplementa a leitura.
export default function CommunitiesPage() {
  const tenantId = getTenantId()
  const access = useAccess()
  const canRead = access.can('community.read')
  const canManage = access.can('community.manage')
  const queryClient = useQueryClient()

  const [search, setSearch] = useState('')
  const debouncedSearch = useDebounced(search.trim(), 300)
  const [typeFilter, setTypeFilter] = useState<OperationalType | 'all'>('all')
  const [onlyFavorites, setOnlyFavorites] = useState(false)
  const [selectedGroupId, setSelectedGroupId] = useState<string | null>(null)
  const [creating, setCreating] = useState(false)

  const communities = useQuery({
    queryKey: ['communities-list', tenantId, debouncedSearch],
    queryFn: () => communitiesAPI.list('active', debouncedSearch || undefined),
    enabled: canRead,
  })
  const preferences = useQuery({
    queryKey: ['community-preferences', tenantId],
    queryFn: () => communitiesAPI.listPreferences(),
    enabled: canRead,
  })
  const unclassified = useQuery({
    queryKey: ['communities-unclassified', tenantId],
    queryFn: () => communitiesAPI.listUnclassified(),
    enabled: canRead,
  })
  // Para resolver o item selecionado (um grupo) ao objeto Group completo que o GroupThread (o mesmo da aba
  // Grupos) espera — mesma chamada e mesma chave de cache que GroupsPage já usa, sem leitura duplicada.
  const groups = useQuery({
    queryKey: ['groups-list', tenantId, false],
    queryFn: () => groupsAPI.list(),
    enabled: canRead,
  })

  const preferenceByCommunity = useMemo(() => {
    const m = new Map(preferences.data?.map((p) => [p.community_id, p]))
    return m
  }, [preferences.data])

  const setPreference = useMutation({
    mutationFn: ({ communityId, input }: { communityId: string; input: Partial<{ is_favorite: boolean; is_expanded: boolean }> }) =>
      communitiesAPI.setPreference(communityId, input),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ['community-preferences', tenantId] }),
  })

  if (!access.isLoading && !canRead) {
    return (
      <div className="px-6 py-6 lg:px-8 lg:py-8">
        <PermissionState message="Você não tem permissão para ver as comunidades." />
      </div>
    )
  }

  const selectedGroup = (groups.data ?? []).find((g) => g.id === selectedGroupId) ?? null
  const allCommunities = communities.data ?? []
  const visibleCommunities = allCommunities
    .filter((c) => typeFilter === 'all' || c.operational_type === typeFilter)
    .filter((c) => !onlyFavorites || preferenceByCommunity.get(c.id)?.is_favorite)

  return (
    <div className="h-[calc(100vh-theme(spacing.16))]">
      <div className="grid h-full grid-cols-1 lg:grid-cols-4">
        <div className={clsx('flex-col overflow-hidden lg:flex lg:border-r lg:border-border-subtle', selectedGroup ? 'hidden' : 'flex')}>
          <div className="flex items-center justify-between gap-2 border-b border-border-subtle px-4 py-3">
            <div>
              <h2 className="text-base font-semibold text-text-primary">Comunidades</h2>
              <p className="text-xs text-text-secondary">Quem atende o quê, por operação</p>
            </div>
            {canManage && (
              <IconButton size="sm" variant="secondary" onClick={() => setCreating(true)} title="Nova comunidade" aria-label="Nova comunidade">
                <Icon name="plus" size={16} />
              </IconButton>
            )}
          </div>
          <div className="space-y-1.5 border-b border-border-subtle px-4 py-2">
            <label className="flex items-center gap-1.5 rounded-control border border-border-subtle bg-surface px-2 py-1">
              <Icon name="search" size={14} className="text-text-tertiary" />
              <input
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                placeholder="Buscar comunidade..."
                aria-label="Buscar comunidade"
                className="flex-1 bg-transparent text-xs text-text-primary focus:outline-none"
              />
            </label>
            <div className="flex items-center gap-2">
              <select
                aria-label="Filtrar por tipo operacional"
                value={typeFilter}
                onChange={(e) => setTypeFilter(e.target.value as OperationalType | 'all')}
                className="flex-1 rounded-control border border-border-subtle bg-surface px-1.5 py-1 text-xs text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
              >
                <option value="all">Todos os tipos</option>
                {Object.entries(OPERATIONAL_TYPE_LABEL).map(([value, label]) => (
                  <option key={value} value={value}>
                    {label}
                  </option>
                ))}
              </select>
              <label className="flex flex-shrink-0 items-center gap-1 text-xs text-text-secondary">
                <input type="checkbox" checked={onlyFavorites} onChange={(e) => setOnlyFavorites(e.target.checked)} />
                Favoritas
              </label>
            </div>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto">
            {communities.isError ? (
              <p role="alert" className="p-4 text-sm text-status-danger">
                Não foi possível carregar as comunidades.
              </p>
            ) : !communities.isLoading && visibleCommunities.length === 0 && (unclassified.data ?? []).length === 0 ? (
              <div className="p-6 text-center">
                <Icon name="layers" size={28} className="mx-auto text-text-tertiary" />
                <p className="mt-3 text-sm font-medium text-text-primary">Nenhuma comunidade ainda</p>
                {canManage && <p className="mt-1 text-xs text-text-secondary">Crie uma comunidade para organizar os grupos por operação.</p>}
              </div>
            ) : communities.isLoading ? (
              <div className="p-4 text-center text-sm text-text-secondary">Carregando...</div>
            ) : (
              <>
                {visibleCommunities.map((c) => (
                  <CommunityRow
                    key={c.id}
                    community={c}
                    preference={preferenceByCommunity.get(c.id)}
                    selectedGroupId={selectedGroupId}
                    onSelectGroup={setSelectedGroupId}
                    onToggleFavorite={(communityId, next) => setPreference.mutate({ communityId, input: { is_favorite: next } })}
                    onOpenChange={(communityId, next) => setPreference.mutate({ communityId, input: { is_expanded: next } })}
                  />
                ))}
                {!onlyFavorites && typeFilter === 'all' && (unclassified.data ?? []).length > 0 && (
                  <div className="border-t border-border-subtle">
                    <div className="flex items-center gap-2 px-4 py-2 text-[11px] font-semibold uppercase text-text-tertiary">
                      <Icon name="info" size={14} />
                      Não classificados
                    </div>
                    <ul>
                      {(unclassified.data ?? []).map((g) => (
                        <li key={g.group_id}>
                          <button
                            type="button"
                            onClick={() => setSelectedGroupId(g.group_id)}
                            aria-current={selectedGroupId === g.group_id ? 'true' : undefined}
                            className={clsx(
                              'flex w-full items-center gap-2 px-4 py-1.5 text-left text-sm transition-colors',
                              selectedGroupId === g.group_id ? 'bg-accent-primary-soft' : 'hover:bg-surface-muted',
                            )}
                          >
                            <Icon name="channels" size={14} className="flex-shrink-0 text-text-tertiary" />
                            <span className="min-w-0 flex-1 truncate text-text-primary">{g.name || 'Grupo sem nome'}</span>
                          </button>
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
              </>
            )}
          </div>
        </div>

        <div className={clsx('min-h-0 lg:col-span-3 lg:block', selectedGroup ? 'block' : 'hidden')}>
          {selectedGroup ? (
            <GroupThread key={selectedGroup.id} group={selectedGroup} canManage={access.can('group.manage')} onBack={() => setSelectedGroupId(null)} />
          ) : (
            <div className="flex h-full items-center justify-center text-sm text-text-secondary">Selecione um grupo</div>
          )}
        </div>
      </div>

      {canManage && <CreateCommunityModal open={creating} onClose={() => setCreating(false)} onCreated={() => setCreating(false)} />}
    </div>
  )
}
