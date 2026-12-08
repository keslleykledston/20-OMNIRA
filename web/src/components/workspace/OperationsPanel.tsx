import { useEffect, useState } from 'react';
import { useQueries, useQueryClient } from '@tanstack/react-query';
import clsx from 'clsx';
import { useRealtimeEvents } from '../../hooks/useRealtimeEvents';
import { inboxTimeLabel, previewText } from '../../lib/inboxModel';
import {
  OPS_INBOX_KEY,
  OPS_KEY,
  OPS_POLL_MS,
  fetchOperationWaiting,
  isCurrentOperation,
  isDelegated,
  liveOperations,
  opsInboxKey,
  waitingLabel,
  type WorkspaceOperation,
} from '../../lib/workspaceOps';
import { Icon, TenantBadge } from '../primitives';
import type { ConversationItem } from '../../types/api';

// Workspace operations panel (W3/W4, docs/product/PRODUCT-RECOVERY.md §5.1): the person's operations grouped like communities, each with what
// waits for an answer and an expandable list of those conversations. It is the operation selector of the existing "Conversas" screen (it takes
// the place of the instance tabs on wide screens), not a workspace of its own: the conversation opens in the InboxWorkspace beside it.
//
// Isolation: every list and every stream is ONE operation, read with that operation's own acting value (lib/workspaceOps.ts) and cached under
// that operation's key. An event of operation X refreshes only X. A failing operation shows its own error and never blocks the others.

const SHOWN = 8;

interface Props {
  operations: WorkspaceOperation[];
  /** The tab's operation now. */
  current: { tenantId: string; actingHub: string };
  onOpen: (op: WorkspaceOperation, conversationId?: string) => void;
  /** The Hub's aggregated tab ("Todas"), kept where it exists today (retired in W5/W6). */
  all?: { label: string; count?: number; active: boolean; onSelect: () => void };
}

/** One operation's live stream (the existing tenant stream, with the operation's acting value). Renders nothing. */
function OperationStream({ op, onChange }: { op: WorkspaceOperation; onChange: (op: WorkspaceOperation) => void }) {
  useRealtimeEvents({
    tenantId: op.tenant_id,
    acting: op.acting,
    onEvent: (event) => {
      if (event.type === 'sla_at_risk' || event.type === 'sla_breach') return; // toasts belong to the screen of the operation
      onChange(op);
    },
    onReconnect: () => onChange(op),
  });
  return null;
}

const conversationTitle = (c: ConversationItem) =>
  c.conversation_kind === 'group' ? c.group_name || 'Grupo' : c.contact_name || c.contact_phone || 'Contato';

export default function OperationsPanel({ operations, current, onOpen, all }: Props) {
  const queryClient = useQueryClient();
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set(operations.filter((op) => isCurrentOperation(op, current.tenantId, current.actingHub)).map((op) => op.key)));

  const lists = useQueries({
    queries: operations.map((op) => ({
      queryKey: opsInboxKey(op),
      queryFn: ({ signal }: { signal: AbortSignal }) => fetchOperationWaiting(op, signal),
      refetchInterval: OPS_POLL_MS,
      staleTime: 5_000,
      retry: false,
      retryOnMount: false,
    })),
  });

  const refresh = (op: WorkspaceOperation) => void queryClient.invalidateQueries({ queryKey: opsInboxKey(op), exact: true });

  // The tab's own operation is streamed by the InboxWorkspace: when its list is refreshed, refresh this operation's section too (no extra stream).
  const currentOp = operations.find((op) => isCurrentOperation(op, current.tenantId, current.actingHub));
  useEffect(() => {
    if (!currentOp) return;
    return queryClient.getQueryCache().subscribe((e) => {
      if (e.type !== 'updated' || e.action.type !== 'success') return;
      const k = e.query.queryKey;
      if (k[0] === 'inbox-conversations' && k[1] === currentOp.tenant_id) refresh(currentOp);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [currentOp?.key, queryClient]);

  // An operation that left the list (access revoked): nothing of it stays in the client cache.
  const keys = operations.map((op) => op.key).join('|');
  useEffect(() => {
    const live = new Set(keys.split('|'));
    queryClient.removeQueries({ predicate: (q) => q.queryKey[0] === OPS_INBOX_KEY && !live.has(String(q.queryKey[1])) });
  }, [keys, queryClient]);

  // access lost (403/404) for an operation: drop its cached list and re-read the operations, so the row itself goes away
  const denied = operations
    .filter((_, i) => [403, 404].includes((lists[i]?.error as { response?: { status?: number } } | null)?.response?.status ?? 0))
    .map((op) => op.key)
    .join('|');
  useEffect(() => {
    if (denied) void queryClient.invalidateQueries({ queryKey: [OPS_KEY] }); // the row leaves with the next list; its cache then goes (effect above)
  }, [denied, queryClient]);

  const toggle = (key: string) =>
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });

  return (
    <nav aria-label="Operações" className="flex h-full min-h-0 w-[248px] shrink-0 flex-col overflow-y-auto border-r border-border-subtle bg-surface-subtle py-2">
      {liveOperations(operations, current.tenantId, current.actingHub).map((op) => (
        <OperationStream key={op.key} op={op} onChange={refresh} />
      ))}
      <p className="px-3 pb-1 text-[11px] font-semibold uppercase tracking-wide text-text-tertiary">Operações</p>
      {all && (
        <button
          type="button"
          onClick={all.onSelect}
          aria-current={all.active ? 'true' : undefined}
          className={clsx('mx-2 mb-1 flex items-center justify-between rounded-control px-2 py-1.5 text-left text-sm', all.active ? 'bg-accent-primary-soft font-semibold' : 'hover:bg-surface-muted')}
        >
          <span>{all.label}</span>
          {!!all.count && <span className="rounded-full bg-status-warning-soft px-1.5 text-xs font-semibold text-status-warning-strong">{all.count}</span>}
        </button>
      )}
      {operations.map((op, i) => {
        const q = lists[i];
        const isOpen = expanded.has(op.key);
        const active = isCurrentOperation(op, current.tenantId, current.actingHub) && !all?.active;
        const count = waitingLabel(q?.data);
        const status = (q?.error as { response?: { status?: number } } | null)?.response?.status;
        // an operation that can no longer be read shows no cached conversation (Codex MEDIUM): the error replaces its content
        const items = q?.isError ? [] : (q?.data?.items ?? []);
        return (
          <section key={op.key} aria-label={op.tenant_name + (isDelegated(op) ? ` via ${op.hub_name ?? 'Hub'}` : '')} className="mx-2 mb-1">
            <div className={clsx('flex items-center gap-1 rounded-control', active ? 'bg-accent-primary-soft' : 'hover:bg-surface-muted')}>
              <button type="button" aria-expanded={isOpen} aria-label={`${isOpen ? 'Recolher' : 'Expandir'} ${op.tenant_name}`} onClick={() => toggle(op.key)} className="p-1 text-text-secondary">
                <Icon name="chevron-down" size={14} className={clsx('transition-transform', !isOpen && '-rotate-90')} />
              </button>
              <button
                type="button"
                onClick={() => onOpen(op)}
                aria-current={active ? 'true' : undefined}
                className="flex min-w-0 flex-1 flex-col items-start py-1.5 pr-1 text-left text-sm"
              >
                <TenantBadge name={op.tenant_name} className="max-w-full" />
                {isDelegated(op) && <span className="truncate text-[11px] text-text-tertiary">via {op.hub_name ?? 'Hub'}</span>}
              </button>
              {q?.isError ? (
                <span role="status" title="Não foi possível ler esta operação" className="mr-1 rounded-full bg-status-danger-soft px-1.5 text-[11px] font-semibold text-status-danger">
                  {status === 403 || status === 404 ? 'sem acesso' : 'erro'}
                </span>
              ) : count ? (
                <span aria-label={`${count} esperando resposta`} className="mr-1 rounded-full bg-status-warning-soft px-1.5 text-xs font-semibold text-status-warning-strong">
                  {count}
                </span>
              ) : null}
            </div>
            {isOpen && (
              <ul className="ml-5 mt-0.5 space-y-0.5">
                {q?.isLoading && <li className="px-2 py-1 text-xs text-text-tertiary">Carregando…</li>}
                {q?.isError && <li className="px-2 py-1 text-xs text-status-danger">Não foi possível ler esta operação.</li>}
                {q?.isSuccess && items.length === 0 && <li className="px-2 py-1 text-xs text-text-tertiary">Nada esperando resposta.</li>}
                {items.slice(0, SHOWN).map((c) => (
                  <li key={c.id}>
                    <button
                      type="button"
                      onClick={() => onOpen(op, c.id)}
                      className="flex w-full min-w-0 flex-col rounded-control px-2 py-1 text-left hover:bg-surface-muted"
                    >
                      <span className="flex w-full items-center gap-1 text-xs font-medium text-text-primary">
                        {c.conversation_kind === 'group' && <Icon name="users" size={12} className="shrink-0 text-text-tertiary" />}
                        <span className="truncate">{conversationTitle(c)}</span>
                        <span className="ml-auto shrink-0 text-[10px] font-normal text-text-tertiary">{inboxTimeLabel(c.last_message_at)}</span>
                      </span>
                      <span className="truncate text-[11px] text-text-secondary">{previewText(c)}</span>
                    </button>
                  </li>
                ))}
                {items.length > SHOWN && (
                  <li>
                    <button type="button" onClick={() => onOpen(op)} className="px-2 py-1 text-[11px] font-medium text-accent-primary hover:underline">
                      Ver todas ({count})
                    </button>
                  </li>
                )}
              </ul>
            )}
          </section>
        );
      })}
    </nav>
  );
}
