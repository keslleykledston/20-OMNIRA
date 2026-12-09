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
  operationCountLabel,
  opsInboxKey,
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
// The number of each operation is the server's (GET /me/operations?include=waiting) when it gave one; a member operation's is its own list's.
// A LIMITED operation (W5/W6: an instance reached through the Hub without the full context) has no list nor stream here: it opens the Hub's text
// view of that instance in "Conversas".

const SHOWN = 8;
/** Collapsed or not, remembered per browser tab (sessionStorage: another tab of the browser keeps its own choice). */
export const OPS_PANEL_COLLAPSED = 'omnira.ops.panel.collapsed';
const readCollapsed = () => {
  try {
    return sessionStorage.getItem(OPS_PANEL_COLLAPSED) === '1';
  } catch {
    return false;
  }
};
/** The server's counts are re-read on a stream event at most this often. */
const OPS_COUNT_MIN_MS = 5_000;

interface Props {
  operations: WorkspaceOperation[];
  /** The tab's operation now. */
  current: { tenantId: string; actingHub: string };
  onOpen: (op: WorkspaceOperation, conversationId?: string) => void;
  /** The instance whose limited (Hub text view) operation is on screen, if any. */
  activeLimited?: string;
  /** Opens "Todas as operações" (one list of every operation); allActive = it is on screen. */
  onOpenAll?: () => void;
  allActive?: boolean;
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

export default function OperationsPanel({ operations, current, onOpen, activeLimited, onOpenAll, allActive }: Props) {
  const queryClient = useQueryClient();
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const toggleCollapsed = () => {
    const next = !collapsed;
    setCollapsed(next);
    try {
      sessionStorage.setItem(OPS_PANEL_COLLAPSED, next ? '1' : '0');
    } catch {
      /* the choice just is not remembered */
    }
  };
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set(operations.filter((op) => isCurrentOperation(op, current.tenantId, current.actingHub)).map((op) => op.key)));

  const lists = useQueries({
    queries: operations.map((op) => ({
      queryKey: opsInboxKey(op),
      queryFn: ({ signal }: { signal: AbortSignal }) => fetchOperationWaiting(op, signal),
      enabled: !op.limited,
      refetchInterval: OPS_POLL_MS,
      staleTime: 5_000,
      retry: false,
      retryOnMount: false,
    })),
  });

  const refresh = (op: WorkspaceOperation) => {
    // the operation's waiting list AND its lists in "Todas as operações" (same key prefix, lib/workspaceAggregate.ts)
    void queryClient.invalidateQueries({ queryKey: opsInboxKey(op) });
    // the server's counts follow, at most once every few seconds however busy the streams are
    if (Date.now() - (queryClient.getQueryState([OPS_KEY])?.dataUpdatedAt ?? 0) > OPS_COUNT_MIN_MS) void queryClient.invalidateQueries({ queryKey: [OPS_KEY], exact: true });
  };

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

  const streams = liveOperations(operations, current.tenantId, current.actingHub).map((op) => <OperationStream key={op.key} op={op} onChange={refresh} />);
  const collapseButton = (
    <button
      type="button"
      onClick={toggleCollapsed}
      aria-label={collapsed ? 'Expandir o painel de operações' : 'Recolher o painel de operações'}
      aria-expanded={!collapsed}
      title={collapsed ? 'Expandir o painel de operações' : 'Recolher o painel de operações'}
      className="flex h-7 w-7 shrink-0 items-center justify-center rounded-control text-text-tertiary hover:bg-surface-muted hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
    >
      <Icon name="chevron-down" size={16} className={collapsed ? '-rotate-90' : 'rotate-90'} />
    </button>
  );
  if (collapsed) {
    // collapsed: a narrow strip that keeps the streams and says, in one number, whether anything waits anywhere
    const total = operations.reduce((sum, op, i) => sum + (Number.parseInt(operationCountLabel(op, lists[i]?.data), 10) || 0), 0);
    return (
      <nav aria-label="Operações" className="flex h-full min-h-0 w-10 shrink-0 flex-col items-center gap-2 border-r border-border-subtle bg-surface-subtle py-2">
        {streams}
        {collapseButton}
        {total > 0 && (
          <span aria-label={`${total} esperando resposta`} className="rounded-full bg-status-warning-soft px-1.5 text-[11px] font-semibold text-status-warning-strong">
            {total > 99 ? '99+' : total}
          </span>
        )}
      </nav>
    );
  }

  return (
    <nav aria-label="Operações" className="flex h-full min-h-0 w-[248px] shrink-0 flex-col overflow-y-auto border-r border-border-subtle bg-surface-subtle py-2">
      {streams}
      <div className="flex items-center justify-between pl-3 pr-2 pb-1">
        <p className="text-[11px] font-semibold uppercase tracking-wide text-text-tertiary">Operações</p>
        {collapseButton}
      </div>
      {onOpenAll && (
        <button
          type="button"
          onClick={onOpenAll}
          aria-current={allActive ? 'true' : undefined}
          className={clsx(
            'mx-2 mb-1 flex items-center gap-2 rounded-control px-2 py-1.5 text-left text-sm font-medium',
            allActive ? 'bg-accent-primary-soft text-accent-primary' : 'text-text-primary hover:bg-surface-muted',
          )}
        >
          <Icon name="conversations" size={16} className="shrink-0" />
          <span className="truncate">Todas as operações</span>
        </button>
      )}
      {operations.map((op, i) => {
        const q = lists[i];
        const isOpen = expanded.has(op.key);
        const active = !allActive && (op.limited ? activeLimited === op.tenant_id : isCurrentOperation(op, current.tenantId, current.actingHub) && !activeLimited);
        const count = operationCountLabel(op, q?.data);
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
                {isDelegated(op) && <span className="truncate text-[11px] text-text-tertiary">via {op.hub_name ?? 'Hub'}{op.limited ? ' · só texto' : ''}</span>}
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
            {isOpen && op.limited && (
              <p className="ml-5 mt-0.5 px-2 py-1 text-xs text-text-tertiary">Acesso pelo Hub: conversas e resposta por texto. Abra a operação para atender.</p>
            )}
            {isOpen && !op.limited && (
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
