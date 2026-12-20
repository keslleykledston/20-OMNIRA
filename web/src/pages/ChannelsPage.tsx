import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  Button,
  ConfirmDialog,
  EmptyState,
  ErrorState,
  Icon,
  PageHeader,
  Tabs,
  type MenuAction,
} from '../components/primitives'
import {
  integrationErrorMessage,
  type ChannelConnection,
  type ProviderDescriptor,
} from '../lib/integrations'
import { useChannelScope } from '../features/channels/ChannelScope'
import { CHANNEL_TABS } from '../features/channels/types'
import {
  ChannelCardSkeleton,
  ChannelConnectionCard,
} from '../features/channels/components/ChannelConnectionCard'
import { UnofficialProviderCallout } from '../features/channels/components/InfoCallout'
import { CredentialsConnectDialog } from '../features/channels/components/CredentialsConnectDialog'
import { AddChannelDialog } from '../features/channels/components/AddChannelDialog'
import { RenameChannelDialog } from '../features/channels/components/RenameChannelDialog'
import { connectionsKey, useLiveConnection } from '../features/channels/data/useChannelSession'

export default function ChannelsPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const scope = useChannelScope()
  const { api } = scope

  const [tab, setTab] = useState<string>('all')
  const [addOpen, setAddOpen] = useState(false)
  const [credProvider, setCredProvider] = useState<ProviderDescriptor | null>(null)
  const [credConnection, setCredConnection] = useState<ChannelConnection | null>(null)
  const [pendingStop, setPendingStop] = useState<ChannelConnection | null>(null)
  const [pendingRemove, setPendingRemove] = useState<ChannelConnection | null>(null)
  const [renaming, setRenaming] = useState<ChannelConnection | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)

  const providers = useQuery({
    queryKey: ['channel-providers', scope.key],
    queryFn: () => api.providers(),
    retry: false,
  })

  const connections = useQuery({
    queryKey: connectionsKey(scope.key),
    queryFn: () => api.list(),
    retry: false,
  })

  const providerById = useMemo(() => {
    const map = new Map<string, ProviderDescriptor>()
    for (const p of providers.data ?? []) map.set(p.id, p)
    return map
  }, [providers.data])

  const invalidate = () => queryClient.invalidateQueries({ queryKey: connectionsKey(scope.key) })

  const start = useMutation({
    mutationFn: (id: string) => api.start(id),
    onSuccess: () => void invalidate(),
    onError: (e) => setActionError(integrationErrorMessage(e, 'Não foi possível iniciar a sessão.')),
  })

  const stop = useMutation({
    mutationFn: (id: string) => api.stop(id),
    onSuccess: () => {
      setPendingStop(null)
      void invalidate()
    },
    onError: (e) => {
      setPendingStop(null)
      setActionError(integrationErrorMessage(e, 'Não foi possível desconectar a sessão.'))
    },
  })

  const remove = useMutation({
    mutationFn: (id: string) => api.remove(id),
    onSuccess: () => {
      setPendingRemove(null)
      void invalidate()
    },
    onError: (e) => {
      setPendingRemove(null)
      setActionError(integrationErrorMessage(e, 'Não foi possível remover o canal.'))
    },
  })

  const rename = useMutation({
    mutationFn: ({ id, label }: { id: string; label: string }) => api.rename(id, label),
    onSuccess: () => {
      setRenaming(null)
      // the list and every card's live read carry the label
      void queryClient.invalidateQueries({ queryKey: ['channel-connections'] })
      void queryClient.invalidateQueries({ queryKey: ['channel-connection'] })
    },
    onError: (e) => {
      setRenaming(null)
      setActionError(integrationErrorMessage(e, 'Não foi possível renomear o canal.'))
    },
  })

  const test = useMutation({
    mutationFn: (id: string) => api.test(id),
    onSuccess: () => void invalidate(),
    onError: (e) => setActionError(integrationErrorMessage(e, 'Não foi possível testar a conexão.')),
  })

  const visible = (connections.data ?? []).filter((c) => {
    if (tab === 'all') return true
    const channel = providerById.get(c.provider)?.channel
    return channel === tab
  })

  const onPickProvider = (p: ProviderDescriptor) => {
    setAddOpen(false)
    if (p.connect_method === 'qr_session') {
      navigate(`${scope.basePath}/whatsapp/new?provider=${p.id}`)
    } else if (p.connect_method === 'credentials') {
      setCredConnection(null)
      setCredProvider(p)
    }
  }

  return (
    <div className="px-6 py-6 lg:px-8 lg:py-8">
      <PageHeader
        title={scope.instanceName ? `Canais e integrações — ${scope.instanceName}` : 'Canais'}
        description={scope.instanceName ? 'Conecte e gerencie os canais e integrações desta instância, delegados ao Hub pelo contrato.' : 'Conecte e gerencie seus canais de atendimento.'}
        className="mb-4 border-b-0 bg-transparent p-0"
        actions={
          <Button variant="primary" size="md" onClick={() => setAddOpen(true)}>
            <Icon name="plus" size={18} />
            Adicionar canal
          </Button>
        }
      />

      <Tabs items={CHANNEL_TABS} value={tab} onChange={setTab} aria-label="Filtrar por canal" className="mb-6" />

      {actionError && (
        <div className="mb-4">
          <ErrorState message={actionError} isDismissible onDismiss={() => setActionError(null)} />
        </div>
      )}

      {connections.isError ? (
        <ErrorState
          message={integrationErrorMessage(connections.error, 'Não foi possível carregar os canais.')}
          action={{ label: 'Tentar novamente', onClick: () => void connections.refetch() }}
        />
      ) : (
        <div className="space-y-4">
          {connections.isLoading ? (
            <>
              <ChannelCardSkeleton />
              <ChannelCardSkeleton />
            </>
          ) : visible.length === 0 ? (
            <EmptyState
              title="Nenhum canal conectado"
              description={
                tab === 'all'
                  ? 'Conecte um canal para começar a receber conversas.'
                  : 'Nenhuma conexão para este canal.'
              }
              action={{ label: 'Adicionar canal', onClick: () => setAddOpen(true) }}
            />
          ) : (
            visible.map((c) => (
              <LiveChannelConnectionCard
                key={c.id}
                connection={c}
                provider={providerById.get(c.provider)}
                onTest={(id) => test.mutate(id)}
                onStart={(id) => start.mutate(id)}
                onRequestStop={setPendingStop}
                onRequestRemove={setPendingRemove}
                onRequestRename={setRenaming}
                onOpenCredentials={(c, p) => {
                  setCredConnection(c)
                  setCredProvider(p)
                }}
                testPending={test.isPending}
                startPending={start.isPending}
              />
            ))
          )}

          <UnofficialProviderCallout />
        </div>
      )}

      <AddChannelDialog
        open={addOpen}
        providers={providers.data ?? []}
        onSelect={onPickProvider}
        onClose={() => setAddOpen(false)}
      />

      <CredentialsConnectDialog
        open={!!credProvider}
        provider={credProvider}
        connection={credConnection}
        onClose={() => {
          setCredProvider(null)
          setCredConnection(null)
        }}
        onChanged={() => void invalidate()}
      />

      <ConfirmDialog
        open={!!pendingStop}
        title="Desconectar canal"
        message="A sessão será encerrada e o canal para de receber mensagens até ser reconectado."
        confirmLabel="Desconectar"
        destructive
        isPending={stop.isPending}
        onConfirm={() => pendingStop && stop.mutate(pendingStop.id)}
        onCancel={() => setPendingStop(null)}
      />

      <RenameChannelDialog
        connection={renaming}
        isPending={rename.isPending}
        onSave={(label) => renaming && rename.mutate({ id: renaming.id, label })}
        onClose={() => setRenaming(null)}
      />

      <ConfirmDialog
        open={!!pendingRemove}
        title="Remover canal"
        message="O número é desvinculado e o canal sai da lista de vez. As conversas já registradas continuam no histórico, mas não será mais possível enviar por ele. Para usar outro número, adicione um novo canal."
        confirmLabel="Remover canal"
        destructive
        isPending={remove.isPending}
        onConfirm={() => pendingRemove && remove.mutate(pendingRemove.id)}
        onCancel={() => setPendingRemove(null)}
      />
    </div>
  )
}

/**
 * List() (backend) never reconciles live WAHA session state — only Get(id) does. This
 * wrapper reconciles each row against the server the same way the wizard already does
 * (useLiveConnection, existing polling contract), so a card correctly reflects
 * qr_required/connected/disconnected instead of staying stuck on whatever List()
 * returned when the page loaded. The base list query remains the source of which
 * connections exist; this only refines their live state — status authority stays
 * server-side (toConnectionState never runs on a frontend timer/assumption).
 */
function LiveChannelConnectionCard({
  connection,
  provider,
  onTest,
  onStart,
  onRequestStop,
  onRequestRemove,
  onRequestRename,
  onOpenCredentials,
  testPending,
  startPending,
}: {
  connection: ChannelConnection
  provider?: ProviderDescriptor
  onTest: (id: string) => void
  onStart: (id: string) => void
  onRequestStop: (c: ChannelConnection) => void
  onRequestRemove: (c: ChannelConnection) => void
  onRequestRename: (c: ChannelConnection) => void
  onOpenCredentials: (c: ChannelConnection, p: ProviderDescriptor) => void
  testPending: boolean
  startPending: boolean
}) {
  const navigate = useNavigate()
  const { basePath } = useChannelScope()
  const { connection: live, state } = useLiveConnection(connection)
  const isLive = state === 'connected' || state === 'degraded'

  const credentialsBased = provider?.connect_method === 'credentials'
  const credentialActions: MenuAction[] = provider
    ? [
        { label: 'Configurar webhook', onSelect: () => onOpenCredentials(live, provider) },
        { label: 'Testar conexão', onSelect: () => onTest(live.id), disabled: testPending },
      ]
    : []
  const actions: MenuAction[] = credentialsBased ? credentialActions : [
    { label: 'Testar conexão', onSelect: () => onTest(live.id), disabled: testPending },
    {
      label: state === 'connected' ? 'Reiniciar sessão' : 'Reconectar',
      onSelect: () => onStart(live.id),
      disabled: startPending,
    },
    {
      label: 'Desconectar',
      onSelect: () => onRequestStop(live),
      destructive: true,
      disabled: !isLive && state !== 'qr_required' && state !== 'connecting',
    },
    { label: 'Renomear', onSelect: () => onRequestRename(live) },
    { label: 'Remover canal', onSelect: () => onRequestRemove(live), destructive: true },
  ]

  return (
    <ChannelConnectionCard
      connection={live}
      provider={provider}
      actions={actions}
      onOpenDetails={state === 'qr_required' ? () => navigate(`${basePath}/whatsapp/new?connection=${live.id}`) : undefined}
    />
  )
}
