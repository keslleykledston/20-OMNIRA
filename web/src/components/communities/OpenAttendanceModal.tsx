import { useEffect, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Button, Modal } from '../primitives'
import { communitiesAPI, communityErrorMessage } from '../../lib/communities'

interface Props {
  groupId: string
  groupName: string
  open: boolean
  onClose: () => void
}

// ADR-0061 Decisão 2 (aprovada pelo dono, 2026-12-07): a ÚNICA forma de um grupo ganhar um atendimento
// real (fila, SLA) — clique explícito, nomeando uma pessoa real. Nada aqui é inferido do grupo: quem está
// sendo atendido é sempre uma escolha do agente, nunca sintetizado do JID do grupo (ADR-0015).
export function OpenAttendanceModal({ groupId, groupName, open, onClose }: Props) {
  const queryClient = useQueryClient()
  const [phone, setPhone] = useState('')
  const [displayName, setDisplayName] = useState('')
  const [subject, setSubject] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [result, setResult] = useState<{ conversationId: string; created: boolean } | null>(null)

  useEffect(() => {
    if (open) {
      setPhone('')
      setDisplayName('')
      setSubject('')
      setError(null)
      setResult(null)
    }
  }, [open])

  const open_ = useMutation({
    mutationFn: () => communitiesAPI.openAttendanceFromGroup(groupId, { phone_e164: phone.trim(), display_name: displayName.trim(), subject: subject.trim() }),
    onSuccess: (res) => {
      setResult({ conversationId: res.conversation_id, created: res.conversation_created })
      void queryClient.invalidateQueries({ queryKey: ['community-indicators'] })
    },
    onError: (err) => setError(communityErrorMessage(err)),
  })

  return (
    <Modal
      open={open}
      title="Abrir atendimento a partir do grupo"
      description={`"${groupName}" continua só leitura — isto cria uma conversa e um chamado de verdade com a pessoa que você indicar.`}
      onClose={onClose}
      footer={
        result ? (
          <Button variant="primary" onClick={onClose}>
            Fechar
          </Button>
        ) : (
          <>
            <Button variant="tertiary" onClick={onClose}>
              Cancelar
            </Button>
            <Button variant="primary" disabled={!phone.trim() || !subject.trim() || open_.isPending} onClick={() => open_.mutate()}>
              {open_.isPending ? 'Abrindo...' : 'Abrir atendimento'}
            </Button>
          </>
        )
      }
    >
      {result ? (
        <p className="text-sm text-text-primary">
          {result.created ? 'Atendimento aberto.' : 'Já havia um atendimento em aberto com esta pessoa — reaproveitado.'} Veja em Conversas.
        </p>
      ) : (
        <div className="space-y-3">
          {error && (
            <p role="alert" className="rounded-control bg-status-danger-soft px-3 py-2 text-xs text-status-danger">
              {error}
            </p>
          )}
          <label className="block text-sm">
            <span className="mb-1 block font-medium text-text-primary">Telefone (quem está pedindo)</span>
            <input
              autoFocus
              value={phone}
              onChange={(e) => setPhone(e.target.value)}
              placeholder="+5511999999999"
              className="w-full rounded-control border border-border-subtle bg-surface px-3 py-2 text-sm text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
            />
          </label>
          <label className="block text-sm">
            <span className="mb-1 block font-medium text-text-primary">Nome (opcional)</span>
            <input
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              className="w-full rounded-control border border-border-subtle bg-surface px-3 py-2 text-sm text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
            />
          </label>
          <label className="block text-sm">
            <span className="mb-1 block font-medium text-text-primary">Assunto</span>
            <input
              value={subject}
              onChange={(e) => setSubject(e.target.value)}
              maxLength={200}
              placeholder="Ex.: Pedido de anúncio BGP visto no grupo"
              className="w-full rounded-control border border-border-subtle bg-surface px-3 py-2 text-sm text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
            />
          </label>
        </div>
      )}
    </Modal>
  )
}
