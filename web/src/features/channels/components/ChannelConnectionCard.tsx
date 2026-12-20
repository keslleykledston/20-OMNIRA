import { useState } from 'react'
import clsx from 'clsx'
import { Badge, Button, Card, DropdownMenu, Icon, Skeleton, type MenuAction } from '../../../components/primitives'
import type { ChannelConnection, ProviderDescriptor } from '../../../lib/integrations'
import {
  PROVIDER_KIND_LABEL,
  STATE_LABEL,
  STATE_VARIANT,
  formatAccount,
  toConnectionState,
} from '../types'

interface Props {
  connection: ChannelConnection
  provider?: ProviderDescriptor
  actions: MenuAction[]
  onOpenDetails?: () => void
}

const EXPANDED_STORE = 'omnira.channels.card.expanded.'

/** Per-instance, remembered per viewer — same idiom as CollapsibleSection in the inbox context pane. */
function rememberedExpanded(id: string): boolean {
  try {
    const v = localStorage.getItem(EXPANDED_STORE + id)
    return v === null ? true : v === '1'
  } catch {
    return true
  }
}

/** Derived from the descriptor's connect method so it works for any provider. */
function connectionSummary(provider?: ProviderDescriptor): string {
  switch (provider?.connect_method) {
    case 'qr_session':
      return 'Conexão por sessão vinculada (QR Code)'
    case 'credentials':
      return 'Conexão pela API oficial do provider'
    case 'oauth_redirect':
      return 'Conexão autorizada pelo provider'
    default:
      return 'Conexão de canal'
  }
}

/**
 * One card for every provider. WAHA and Meta differ by props (kind, labels,
 * available metadata), not by a separate markup tree.
 */
export function ChannelConnectionCard({ connection, provider, actions, onOpenDetails }: Props) {
  const state = toConnectionState(connection)
  const kind = connection.provider_kind
  const account = formatAccount(connection.external_account_id)
  const providerName = provider?.name ?? connection.provider
  // the company's own name comes first; the provider's stays visible next to it
  const name = connection.label || providerName
  // only a WhatsApp line has a number: a CRM/ERP connection shows the server it talks to
  const isLine = !provider || provider.channel === 'whatsapp'
  const [expanded, setExpanded] = useState(() => rememberedExpanded(connection.id))

  const toggleExpanded = () => {
    setExpanded((prev) => {
      const next = !prev
      try {
        localStorage.setItem(EXPANDED_STORE + connection.id, next ? '1' : '0')
      } catch {
        /* the choice just is not remembered */
      }
      return next
    })
  }

  return (
    <Card padding="compact" className="flex items-start gap-4">
      {/* channel hue lives on the icon only; the app accent stays blue */}
      <span className="flex h-11 w-11 flex-shrink-0 items-center justify-center rounded-card bg-status-success-soft text-status-success">
        <Icon name="whatsapp" size={24} />
      </span>

      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="text-body-lg font-semibold text-text-primary">{name}</h3>
          <Badge variant={kind === 'official' ? 'info' : 'default'} size="sm">
            {PROVIDER_KIND_LABEL[kind]}
          </Badge>
          <Badge variant={STATE_VARIANT[state]} size="sm">
            <span aria-hidden="true" className="h-1.5 w-1.5 rounded-full bg-current" />
            {STATE_LABEL[state]}
          </Badge>
          <button
            type="button"
            onClick={toggleExpanded}
            aria-expanded={expanded}
            aria-label={expanded ? `Recolher dados de ${name}` : `Expandir dados de ${name}`}
            className="ml-auto flex h-6 w-6 flex-shrink-0 items-center justify-center rounded-full text-text-tertiary hover:bg-surface-muted hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
          >
            <Icon
              name="chevron-down"
              size={14}
              className={clsx('transition-transform motion-reduce:transition-none', expanded && 'rotate-180')}
            />
          </button>
        </div>

        <p className="mt-0.5 text-body-sm text-text-secondary">
          {connection.label ? `${providerName} · ` : ''}
          {connectionSummary(provider)}
        </p>

        {connection.notice === 'number_mismatch' && (
          <p role="alert" className="mt-2 rounded-card bg-status-warning-soft px-3 py-2 text-body-sm text-text-primary">
            Outro número foi pareado neste canal e a sessão foi parada. Este canal pertence ao número {account ?? 'original'}: reconecte
            com ele, ou adicione um novo canal para o outro número e remova este.
          </p>
        )}

        {expanded && (
          <dl className="mt-3 space-y-1 text-body-sm">
            <div className="flex gap-2">
              <dt className="text-text-secondary">{isLine ? 'Número:' : 'Servidor:'}</dt>
              <dd className="truncate text-text-primary">{account ?? 'não configurado'}</dd>
            </div>
            <div className="flex gap-2">
              <dt className="text-text-secondary">Sessão:</dt>
              {/* short connection id only — never a session token or credential reference */}
              <dd className="truncate font-mono text-text-primary">{connection.id.slice(0, 8)}…</dd>
            </div>
            <div className="flex gap-2">
              <dt className="text-text-secondary">Criada em:</dt>
              <dd className="truncate text-text-primary">
                {new Date(connection.created_at).toLocaleDateString('pt-BR')}
              </dd>
            </div>
          </dl>
        )}
      </div>

      <div className="flex flex-shrink-0 items-center gap-2">
        {/* Only rendered for qr_required: this is the one state that needs the
            operator's action right now, so it gets primary emphasis instead of
            sitting at the same visual weight as the secondary menu actions. */}
        {onOpenDetails && (
          <Button variant="primary" size="sm" onClick={onOpenDetails}>
            Detalhes
          </Button>
        )}
        <DropdownMenu actions={actions} label={`Ações de ${name}`} />
      </div>
    </Card>
  )
}

export function ChannelCardSkeleton() {
  return (
    <Card padding="compact" className="flex items-start gap-4">
      <div className="h-11 w-11 flex-shrink-0 animate-pulse rounded-card bg-surface-muted" />
      <div className="flex-1">
        <Skeleton width="w-48" height="h-5" />
        <div className="mt-3">
          <Skeleton width="w-full" height="h-4" count={2} />
        </div>
      </div>
    </Card>
  )
}
