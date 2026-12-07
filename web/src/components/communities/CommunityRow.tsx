import clsx from 'clsx'
import { useQuery } from '@tanstack/react-query'
import { Badge, Icon } from '../primitives'
import { CollapsibleSection } from '../inbox/CollapsibleSection'
import { communitiesAPI, OPERATIONAL_TYPE_LABEL, type Community, type CommunityPreference } from '../../lib/communities'

interface Props {
  community: Community
  preference?: CommunityPreference
  selectedGroupId: string | null
  onSelectGroup: (groupId: string) => void
  onToggleFavorite: (communityId: string, next: boolean) => void
  onOpenChange: (communityId: string, next: boolean) => void
}

// Uma comunidade expansível/recolhível (seção 6 do pacote): conta consolidada de pendências/SLA no
// cabeçalho, grupos (e conversas, só como texto — ChatPane não é embutido aqui) dentro. Clicar um grupo
// reaproveita o MESMO GroupThread que a aba Grupos já usa — nenhuma lista nova de mensagens é criada.
export function CommunityRow({ community, preference, selectedGroupId, onSelectGroup, onToggleFavorite, onOpenChange }: Props) {
  const items = useQuery({
    queryKey: ['community-items', community.id],
    queryFn: () => communitiesAPI.listItems(community.id),
  })
  const indicators = useQuery({
    queryKey: ['community-indicators', community.id],
    queryFn: () => communitiesAPI.indicators(community.id),
    refetchInterval: 30_000,
  })

  const pending = indicators.data ? indicators.data.open + indicators.data.in_progress + indicators.data.waiting : 0
  const slaTrouble = indicators.data ? indicators.data.sla_at_risk + indicators.data.sla_breached : 0

  return (
    <CollapsibleSection
      id={`community-${community.id}`}
      title={community.name}
      defaultOpen={preference?.is_expanded ?? false}
      onOpenChange={(open) => onOpenChange(community.id, open)}
    >
      <div className="flex items-center gap-2 border-b border-border-subtle bg-surface px-3 py-1">
        <button
          type="button"
          onClick={(e) => {
            e.preventDefault()
            e.stopPropagation()
            onToggleFavorite(community.id, !preference?.is_favorite)
          }}
          title={preference?.is_favorite ? 'Desafixar dos favoritos' : 'Marcar como favorita'}
          className="flex-shrink-0 text-text-tertiary hover:text-status-warning"
        >
          <Icon name="star" size={14} className={preference?.is_favorite ? 'fill-status-warning text-status-warning' : undefined} />
        </button>
        <span className="truncate text-xs text-text-secondary">
          {OPERATIONAL_TYPE_LABEL[community.operational_type]}
          {community.primary_account_name && <span className="text-text-tertiary"> · {community.primary_account_name}</span>}
        </span>
        <span className="ml-auto flex flex-shrink-0 items-center gap-1">
          {pending > 0 && (
            <Badge variant="info" size="xs" title="Atendimentos em aberto">
              {pending}
            </Badge>
          )}
          {slaTrouble > 0 && (
            <Badge variant="danger" size="xs" title="SLA em risco ou excedido">
              {slaTrouble}
            </Badge>
          )}
        </span>
      </div>
      {items.isLoading ? (
        <div className="p-3 text-center text-xs text-text-secondary">Carregando...</div>
      ) : (items.data ?? []).length === 0 ? (
        <p className="p-3 text-center text-xs text-text-secondary">Nenhum grupo ou conversa vinculado ainda.</p>
      ) : (
        <ul>
          {(items.data ?? []).map((it) => (
            <li key={it.id}>
              {it.kind === 'group' ? (
                <button
                  type="button"
                  onClick={() => onSelectGroup(it.item_id)}
                  aria-current={selectedGroupId === it.item_id ? 'true' : undefined}
                  className={clsx(
                    'flex w-full items-center gap-2 px-3 py-1.5 text-left text-sm transition-colors',
                    selectedGroupId === it.item_id ? 'bg-accent-primary-soft' : 'hover:bg-surface-muted',
                  )}
                >
                  <Icon name="channels" size={14} className="flex-shrink-0 text-text-tertiary" />
                  <span className="min-w-0 flex-1 truncate text-text-primary">{it.name || 'Grupo sem nome'}</span>
                  {it.classification === 'secondary' && (
                    <Badge variant="default" size="xs" className="flex-shrink-0">
                      secundária
                    </Badge>
                  )}
                </button>
              ) : (
                <div className="flex items-center gap-2 px-3 py-1.5 text-sm text-text-secondary">
                  <Icon name="conversations" size={14} className="flex-shrink-0 text-text-tertiary" />
                  <span className="min-w-0 flex-1 truncate">{it.name || 'Conversa'}</span>
                  <a href="/inbox" className="flex-shrink-0 text-xs text-accent-primary hover:underline">
                    Abrir em Conversas
                  </a>
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </CollapsibleSection>
  )
}
