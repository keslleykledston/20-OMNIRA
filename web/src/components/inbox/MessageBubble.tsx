import React from 'react';
import clsx from 'clsx';
import { MessageItem } from '../../types/api';
import { Icon } from '../primitives';
import MessageMedia from './MessageMedia';
import { getTenantId } from '../../lib/session';
import { explainFailure } from '../../lib/providerErrors';

// Content the customer sent that is neither text nor media (the server turned it into readable plain text). The label says
// what it is, so a location or a shared contact is never mistaken for something the customer typed.
const SPECIAL_LABEL: Record<string, string> = {
  location: 'O cliente enviou uma localização',
  contact: 'O cliente enviou um contato',
  poll: 'O cliente enviou uma enquete',
};

// Only the map link the server itself writes becomes a link; any other line stays text.
const MAP_PREFIX = 'https://www.google.com/maps/search/?api=1&query=';
const isMapLink = (line: string) => line.startsWith(MAP_PREFIX) && /^[-0-9.%A-Fa-f,]+$/.test(line.slice(MAP_PREFIX.length));

interface MessageBubbleProps {
  message: MessageItem;
  /** Who is speaking, shown small above the text (the contact's name, or "Equipe" for our side). */
  sender?: string;
}

export default function MessageBubble({ message, sender }: MessageBubbleProps) {
  const tenantId = getTenantId();
  const isOutbound = message.direction === 'outbound';
  const specialLabel = !isOutbound ? SPECIAL_LABEL[message.message_type ?? ''] : undefined;
  const unsupported = !isOutbound && message.message_type === 'unsupported';

  // Delivery status visual symbol
  const deliverySymbol =
    message.status === 'failed' ? '⚠' :
    message.status === 'uncertain' ? '?' :
    message.status === 'pending' || message.status === 'queued' ? '◷' :
    message.status === 'sent' ? '✓' :
    message.status === 'delivered' ? '✓✓' :
    message.status === 'read' ? '✓✓' :
    '';

  const statusColor =
    message.status === 'read' ? 'text-accent-primary' :
    message.status === 'failed' ? 'text-status-danger' :
    message.status === 'uncertain' ? 'text-text-secondary' :
    'text-text-tertiary';

  // PILOT.4A2: 'uncertain' means OMNIRA could not prove the provider outcome
  // — never say "failed" for it, and never suggest an automatic resend.
  const explained = explainFailure(message.failure_reason);
  const reason = explained ? `${explained.text}${explained.code ? ` (código ${explained.code})` : ''}` : '';
  const statusTitle =
    message.status === 'uncertain' ? 'A entrega não pôde ser confirmada' :
    message.status === 'failed' && reason ? `Falha: ${reason}` :
    undefined;

  // Time (and delivery mark) sit at the end of the text, WhatsApp style, so a one-line message is one line tall. With text
  // they are positioned in the bubble's bottom-right corner over an empty spacer that ends the last line; without text
  // they take their own line under the attachment.
  const timeMark = (extra: string) => (
    <span className={clsx('inline-flex items-center gap-0.5 text-[11px] leading-none text-text-tertiary', extra)}>
      <time>{new Date(message.created_at).toLocaleTimeString('pt-BR', {
        hour: '2-digit',
        minute: '2-digit'
      })}</time>
      {isOutbound && <span className={statusColor} title={statusTitle}>{deliverySymbol}</span>}
    </span>
  );

  return (
    <div id={`message-${message.id}`} className={clsx('flex', isOutbound ? 'flex-row-reverse' : 'flex-row')}>
      {/* Message Bubble */}
      <div className={clsx(
        'relative max-w-[85%] rounded-lg border px-2.5 py-1 text-[13.5px] leading-[1.35] sm:max-w-[75%]',
        isOutbound
          ? 'border-accent-primary/10 bg-accent-primary-soft text-text-primary'
          : 'border-border-subtle bg-surface text-text-primary'
      )}>
        {sender && (
          <p className={clsx('mb-0.5 flex items-center gap-1 text-[11px] font-medium leading-tight', message.sender_kind === 'automation' ? 'text-accent-primary' : 'text-text-tertiary')}>
            {message.sender_kind === 'automation' && <Icon name="sparkles" size={11} />}
            {sender}
          </p>
        )}
        {message.body && (
          <>
            {specialLabel && <p className="mb-0.5 text-[11px] font-medium leading-tight text-text-secondary">{specialLabel}</p>}
            {unsupported ? (
              <p role="note" className="whitespace-pre-wrap break-words italic text-text-secondary">
                {message.body}
                <span aria-hidden="true" className="inline-block w-10" />
              </p>
            ) : (
              <p className="whitespace-pre-wrap break-words">
                {message.message_type === 'location'
                  ? message.body.split('\n').map((line, i, all) => (
                      <React.Fragment key={i}>
                        {isMapLink(line)
                          ? <a href={line} target="_blank" rel="noopener noreferrer" className="text-accent-primary underline">Abrir no mapa</a>
                          : line}
                        {i < all.length - 1 && '\n'}
                      </React.Fragment>
                    ))
                  : message.body}
                <span aria-hidden="true" className={clsx('inline-block', isOutbound ? 'w-14' : 'w-10')} />
              </p>
            )}
            {timeMark('absolute bottom-1 right-2')}
          </>
        )}

        {/* Media content */}
        {tenantId && <MessageMedia message={message} tenantId={tenantId} />}

        {/* Without text (media only) the time goes on its own line under the attachment */}
        {!message.body && <div className="flex justify-end">{timeMark('')}</div>}

        {isOutbound && message.status === 'failed' && (
          <p role="status" className="mt-0.5 pr-14 text-[11px] font-medium leading-tight text-status-danger">
            Não foi entregue{reason ? `: ${reason}` : '.'}
          </p>
        )}
      </div>
    </div>
  );
}
