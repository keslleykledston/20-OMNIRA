import { useEffect, useState } from 'react'
import { Button, Input, Modal } from '../../../components/primitives'
import type { ChannelConnection } from '../../../lib/integrations'

export const MAX_CHANNEL_LABEL = 60

interface Props {
  connection: ChannelConnection | null
  isPending: boolean
  onSave: (label: string) => void
  onClose: () => void
}

/** The company's own name for a channel (ADR-0063). Empty clears it; the server normalizes and has the last word. */
export function RenameChannelDialog({ connection, isPending, onSave, onClose }: Props) {
  const [label, setLabel] = useState('')
  useEffect(() => {
    setLabel(connection?.label ?? '')
  }, [connection])

  return (
    <Modal
      open={!!connection}
      title="Nome do canal"
      description="Um nome para a sua equipe distinguir este canal dos outros, como Suporte ou Comercial. Os clientes não veem."
      onClose={onClose}
      size="sm"
      footer={
        <>
          <Button variant="secondary" size="sm" onClick={onClose} disabled={isPending}>
            Cancelar
          </Button>
          <Button variant="primary" size="sm" onClick={() => onSave(label)} disabled={isPending}>
            Salvar
          </Button>
        </>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault()
          if (!isPending) onSave(label)
        }}
      >
        <Input
          label="Nome"
          value={label}
          maxLength={MAX_CHANNEL_LABEL}
          placeholder="Ex.: Suporte"
          autoFocus
          onChange={(e) => setLabel(e.target.value)}
        />
      </form>
    </Modal>
  )
}
