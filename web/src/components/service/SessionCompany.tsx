import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { serviceAPI, serviceErrorMessage, type ServiceSession } from '../../lib/serviceContext'
import type { DelegatedTarget } from '../../lib/acting'
import CompanyPicker from './CompanyPicker'
import { useState } from 'react'

interface Props {
  session: ServiceSession
  can: (permission: string) => boolean
  hub?: DelegatedTarget
  scope: string
  sessionKey: readonly unknown[]
  // A WhatsApp group's attendance: with a company, that company is the group's and is not changed here. `groupCompanyName` is its name.
  group?: boolean
  groupCompanyName?: string | null
}

// "Empresa do atendimento": which customer company this attendance is about. Choosing changes only the session (the contact's and the group's own links stay).
// Several linked companies and none chosen yet: a discreet notice asks for the choice, and nothing of any company is shown.
export default function SessionCompany({ session, can, hub, scope, sessionKey, group = false, groupCompanyName }: Props) {
  const qc = useQueryClient()
  const [error, setError] = useState<string | null>(null)
  const active = session.status === 'open' || session.status === 'in_progress' || session.status === 'waiting'
  const editable = active && can('service.update')
  const locked = group && !!session.customer_id

  // shares the cache of the picker, to know whether the choice is still pending
  const ctx = useQuery({ queryKey: ['service-contact-context', scope, session.contact_id], queryFn: () => serviceAPI.contactContext(session.contact_id!, hub), enabled: !!session.contact_id, retry: false })
  const linked = ctx.data?.customers ?? []
  const effective = session.customer_id ?? (linked.length === 1 ? linked[0].id : null)
  const needsChoice = !session.customer_id && linked.length > 1

  const save = useMutation({
    mutationFn: (customerId: string | null) => serviceAPI.setCustomer(session, customerId, hub),
    onSuccess: () => {
      setError(null)
      void qc.invalidateQueries({ queryKey: sessionKey })
      void qc.invalidateQueries({ queryKey: ['service-session'] }) // the protocol tag and the other panes of the same conversation
      void qc.invalidateQueries({ queryKey: ['service-timeline', scope, session.id] })
      void qc.invalidateQueries({ queryKey: ['service-contact-context'] })
    },
    onError: (e) => { setError(serviceErrorMessage(e, 'company')); void qc.invalidateQueries({ queryKey: sessionKey }) },
  })

  // nothing to show: no company, nothing to choose, and the person cannot choose
  if (!effective && !editable && !locked) return null
  return (
    <div aria-label="Empresa do atendimento" className="space-y-1">
      <h4 className="mb-1 text-xs font-semibold uppercase text-text-tertiary">Empresa</h4>
      {needsChoice && editable && <p role="status" className="m-0 text-xs text-status-warning">Escolha a empresa deste atendimento.</p>}
      <CompanyPicker
        value={effective}
        onChange={(id) => save.mutate(id)}
        contactId={session.contact_id}
        lockedName={locked ? groupCompanyName || 'Empresa do grupo' : undefined}
        hub={hub}
        scope={scope}
        disabled={!editable || save.isPending}
        ariaLabel="Empresa do atendimento"
      />
      {error && <p role="alert" className="m-0 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">{error}</p>}
    </div>
  )
}
