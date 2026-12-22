import { useState } from 'react'
import clsx from 'clsx'
import { Icon } from '../primitives'
import MediaViewer from '../MediaViewer'
import { groupMessageMediaUrl, type GroupMessage } from '../../lib/groups'

interface Props {
  tenantId: string
  groupId: string
  message: GroupMessage
}

// A group message's own image/PDF (ADR-0015 addendum 2) — only ever the cleared file; the server answers a
// status (pending/quarantined/infected/...) instead of bytes for anything else, surfaced here as <img>'s own
// onError (the same honest "couldn't load" the rest of the product already uses for media, nothing granular
// pulled in just for this). Both open in the viewer. The vision-derived caption, when done, shows under it as what the IA read.
export function GroupMessageMedia({ tenantId, groupId, message }: Props) {
  const [failed, setFailed] = useState(false)
  const [viewing, setViewing] = useState(false)
  if (message.message_type !== 'image' && message.message_type !== 'document') return null
  const url = groupMessageMediaUrl(tenantId, groupId, message.id)

  return (
    <div className={clsx('max-w-xs', message.body && 'mt-2')}>
      {message.message_type === 'image' && !failed && (
        <button type="button" title="Ampliar" onClick={() => setViewing(true)} className="block max-w-full cursor-zoom-in rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary">
          <img src={url} alt="Imagem do grupo" className="h-auto max-w-full rounded" loading="lazy" onError={() => setFailed(true)} />
        </button>
      )}
      {message.message_type === 'image' && failed && (
        <div role="status" className="flex items-center gap-1.5 rounded bg-surface-subtle px-2 py-1.5 text-xs text-text-secondary">
          <Icon name="info" size={14} />
          <span>Não foi possível carregar esta imagem.</span>
        </div>
      )}
      {message.message_type === 'document' && (
        <button
          type="button"
          onClick={() => setViewing(true)}
          className="flex items-center gap-2 rounded border border-border-subtle bg-surface-subtle p-2 text-xs hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
        >
          <span aria-hidden="true" className="text-lg">📎</span>
          <span className="text-text-primary">Abrir documento</span>
        </button>
      )}
      {viewing && (
        <MediaViewer
          url={url}
          kind={message.message_type === 'image' ? 'image' : 'document'}
          title={message.message_type === 'image' ? 'Imagem do grupo' : 'Documento do grupo'}
          onClose={() => setViewing(false)}
        />
      )}
      {message.image_caption && (
        <div className="mt-1.5 border-l-2 border-border-subtle pl-2">
          <div className="mb-0.5 text-[11px] font-medium uppercase tracking-wide text-text-tertiary">O que a IA leu na imagem</div>
          <p className="whitespace-pre-wrap break-words text-xs text-text-secondary">{message.image_caption}</p>
        </div>
      )}
    </div>
  )
}
