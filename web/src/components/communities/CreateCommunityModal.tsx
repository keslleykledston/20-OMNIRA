import { useEffect, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Modal } from '../primitives'
import { accountsAPI } from '../../lib/accounts'
import { communitiesAPI, communityErrorMessage, OPERATIONAL_TYPE_LABEL, type OperationalType } from '../../lib/communities'

interface Props {
  open: boolean
  onClose: () => void
  onCreated: (communityId: string) => void
}

const TYPE_OPTIONS = Object.entries(OPERATIONAL_TYPE_LABEL) as [OperationalType, string][]

// "Criar comunidade" (seção 7 do pacote): o mínimo pedido pelo pacote — nome, tipo operacional e,
// opcionalmente, a empresa principal (customer_accounts já cadastrada). Reorganizar grupos em lote, regras
// de classificação e revisão de sugestões de IA ficam para uma fatia administrativa própria, ainda não
// construída — este modal só cobre a criação.
export function CreateCommunityModal({ open, onClose, onCreated }: Props) {
  const queryClient = useQueryClient()
  const [name, setName] = useState('')
  const [operationalType, setOperationalType] = useState<OperationalType>('unclassified')
  const [accountId, setAccountId] = useState('')
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (open) {
      setName('')
      setOperationalType('unclassified')
      setAccountId('')
      setError(null)
    }
  }, [open])

  const accounts = useQuery({
    queryKey: ['accounts-for-community-create'],
    queryFn: () => accountsAPI.list({ status: 'active' }),
    enabled: open,
  })

  const create = useMutation({
    mutationFn: () => communitiesAPI.create({ name: name.trim(), operational_type: operationalType, primary_account_id: accountId || undefined }),
    onSuccess: (community) => {
      void queryClient.invalidateQueries({ queryKey: ['communities-list'] })
      onCreated(community.id)
      onClose()
    },
    onError: (err) => setError(communityErrorMessage(err)),
  })

  return (
    <Modal
      open={open}
      title="Nova comunidade"
      description="Agrupa grupos de WhatsApp e, opcionalmente, conversas — nunca altera quem pode ler cada um."
      onClose={onClose}
      footer={
        <>
          <Button variant="tertiary" onClick={onClose}>
            Cancelar
          </Button>
          <Button variant="primary" disabled={!name.trim() || create.isPending} onClick={() => create.mutate()}>
            {create.isPending ? 'Criando...' : 'Criar'}
          </Button>
        </>
      }
    >
      <div className="space-y-3">
        {error && (
          <p role="alert" className="rounded-control bg-status-danger-soft px-3 py-2 text-xs text-status-danger">
            {error}
          </p>
        )}
        <label className="block text-sm">
          <span className="mb-1 block font-medium text-text-primary">Nome</span>
          <input
            autoFocus
            value={name}
            onChange={(e) => setName(e.target.value)}
            maxLength={200}
            placeholder="Ex.: ELETROCHIP, FUTURE DIGITAL"
            className="w-full rounded-control border border-border-subtle bg-surface px-3 py-2 text-sm text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
          />
        </label>
        <label className="block text-sm">
          <span className="mb-1 block font-medium text-text-primary">Tipo operacional</span>
          <select
            value={operationalType}
            onChange={(e) => setOperationalType(e.target.value as OperationalType)}
            className="w-full rounded-control border border-border-subtle bg-surface px-3 py-2 text-sm text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
          >
            {TYPE_OPTIONS.map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </select>
        </label>
        <label className="block text-sm">
          <span className="mb-1 block font-medium text-text-primary">Empresa principal (opcional)</span>
          <select
            value={accountId}
            onChange={(e) => setAccountId(e.target.value)}
            className="w-full rounded-control border border-border-subtle bg-surface px-3 py-2 text-sm text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
          >
            <option value="">Nenhuma</option>
            {(accounts.data ?? []).map((a) => (
              <option key={a.id} value={a.id}>
                {a.name}
              </option>
            ))}
          </select>
        </label>
      </div>
    </Modal>
  )
}
