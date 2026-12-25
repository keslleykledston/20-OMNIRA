import clsx from 'clsx';
import { ChannelOrigin, channelLabel } from '../inbox/ChannelOrigin';
import type { HubInboxItem } from '../../lib/hub';
import { TenantBadge } from '../primitives/TenantBadge';
import { hubUnreadBadge, obligationsBadge } from '../../lib/groupOps';
import { Icon } from '../primitives';

function when(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const sameDay = d.toDateString() === new Date().toDateString();
  return sameDay ? d.toLocaleTimeString('pt-BR', { hour: '2-digit', minute: '2-digit' }) : d.toLocaleDateString('pt-BR', { day: '2-digit', month: '2-digit' });
}

const PRIORITY: Record<string, string> = { high: 'Alta', urgent: 'Urgente' };
// Who holds it, relative to the caller (the server never names anyone else). Finalized items say "Finalizado" instead.
const HOLDER: Record<string, { label: string; cls: string }> = {
  none: { label: 'Na fila', cls: 'bg-accent-primary-soft text-accent-primary' },
  me: { label: 'Com você', cls: 'bg-status-muted text-text-secondary' },
  other: { label: 'Com outro', cls: 'bg-status-muted text-text-secondary' },
};

interface Props {
  items: HubInboxItem[];
  selectedId: string;
  onSelect: (id: string) => void;
  hasMore: boolean;
  loadingMore: boolean;
  onLoadMore: () => void;
  /** F8/B2: by company (tenant id), whether its inbox_group_views switch is ON, as the server said. Absent/false = the row is what it was. */
  viewsEnabled?: Record<string, boolean>;
}

// One row per conversation, always showing WHICH company it belongs to (code + full name, never colour alone).
export default function HubInboxList({ items, selectedId, onSelect, hasMore, loadingMore, onLoadMore, viewsEnabled }: Props) {
  return (
    <div className="flex h-full flex-col overflow-y-auto">
      <ul aria-label="Conversas do Hub" className="divide-y divide-border-subtle">
        {items.map((it) => {
          const selected = it.id === selectedId;
          // with the company's views ON the number is the caller's own unread (capped at 20 here); otherwise it is the projection's count, as before
          const ownUnread = viewsEnabled?.[it.tenant_id] === true ? hubUnreadBadge(it.unread_count, it.unread_capped) : null;
          const pending = obligationsBadge(it.open_reply_obligations);
          return (
            <li key={it.id}>
              <button
                type="button"
                onClick={() => onSelect(it.id)}
                aria-pressed={selected}
                className={clsx(
                  'flex w-full flex-col gap-1 px-4 py-3 text-left transition-colors focus-visible:ring-2 focus-visible:ring-accent-primary',
                  selected ? 'bg-accent-primary-soft' : 'hover:bg-surface-muted',
                )}
              >
                <span className="flex items-baseline justify-between gap-2">
                  <span className="truncate text-sm font-semibold text-text-primary">{it.customer_name || 'Sem nome'}</span>
                  <time className="flex-shrink-0 text-xs text-text-tertiary">{when(it.last_activity_at)}</time>
                </span>
                <span className="flex items-center gap-2 text-xs">
                  <TenantBadge name={it.tenant_name || 'Instância não identificada'} />
                </span>
                <span className="flex items-center gap-2 text-xs text-text-secondary">
                  <ChannelOrigin source={it.channel} />
                  <span>{channelLabel(it.channel)}</span>
                  {it.status === 'closed' ? (
                    <span className="rounded-pill bg-status-muted px-2 py-0.5">Finalizado</span>
                  ) : (
                    it.assignment && HOLDER[it.assignment] && <span className={clsx('rounded-pill px-2 py-0.5', HOLDER[it.assignment].cls)}>{HOLDER[it.assignment].label}</span>
                  )}
                  {PRIORITY[it.priority] && <span className="rounded-pill bg-status-warning-soft px-2 py-0.5 text-status-warning-strong">{PRIORITY[it.priority]}</span>}
                  {pending && (
                    <span className="ml-auto inline-flex items-center gap-0.5 rounded-pill bg-status-warning-soft px-2 py-0.5 font-medium text-status-warning-strong" title={pending.label} aria-label={pending.label}>
                      <Icon name="clock" size={10} />
                      {pending.text}
                    </span>
                  )}
                  {ownUnread && (
                    <span className={clsx(!pending && 'ml-auto', 'rounded-pill bg-accent-primary px-2 py-0.5 font-semibold text-on-accent tabular-nums')} title={ownUnread.label} aria-label={ownUnread.label}>
                      {ownUnread.text}
                    </span>
                  )}
                  {!ownUnread && viewsEnabled?.[it.tenant_id] !== true && it.unread_count > 0 && (
                    <span className={clsx(!pending && 'ml-auto', 'rounded-pill bg-accent-primary px-2 py-0.5 font-semibold text-on-accent')} aria-label={`${it.unread_count} sem resposta`}>
                      {it.unread_count}
                    </span>
                  )}
                </span>
              </button>
            </li>
          );
        })}
      </ul>
      {hasMore && (
        <div className="p-3 text-center">
          <button type="button" onClick={onLoadMore} disabled={loadingMore} className="rounded-control px-3 py-1.5 text-sm font-medium text-accent-primary hover:bg-surface-muted disabled:opacity-60">
            {loadingMore ? 'Carregando…' : 'Carregar mais'}
          </button>
        </div>
      )}
    </div>
  );
}
