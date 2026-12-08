import { useMemo, useRef, useState } from 'react';
import { useQueries } from '@tanstack/react-query';
import clsx from 'clsx';
import { inboxTimeLabel, previewText, waitInfo } from '../../lib/inboxModel';
import { tenantCode } from '../../lib/tenants';
import { OPS_POLL_MS, type WorkspaceOperation } from '../../lib/workspaceOps';
import {
  DEFAULT_AGGREGATE_FILTERS,
  aggregateKey,
  aggregateOperations,
  aggregateOptions,
  fetchOperationPage,
  mergeAggregate,
  operationLabel,
  type AggregateFilters,
  type Option,
} from '../../lib/workspaceAggregate';
import { useDebounced } from '../../hooks/useDebounced';
import { Icon } from '../primitives';
import type { ConversationItem } from '../../types/api';

// "Todas as operações" (docs/product/W5-W6-PARITY.md): what a person may attend in every operation, in one list, each row labelled with its
// operation. Each operation's list is read on its own (lib/workspaceAggregate.ts: own acting value, own cache key); opening a row hands the
// conversation to that operation's Workspace (openOperation: the W2 switch, no reload). This screen reads only; it decides nothing about access.

interface Props {
  operations: WorkspaceOperation[];
  onOpen: (op: WorkspaceOperation, conversationId?: string) => void;
}

const title = (c: ConversationItem) => (c.conversation_kind === 'group' ? c.group_name || 'Grupo' : c.contact_name || c.contact_phone || 'Contato');

const TONE: Record<string, string> = {
  muted: 'text-text-tertiary',
  warning: 'text-status-warning-strong',
  danger: 'text-status-danger',
};

const selectClass =
  'h-8 min-w-0 rounded-full border border-transparent bg-surface-muted px-3 text-xs text-text-secondary focus:outline-none focus:ring-2 focus:ring-accent-primary';
const selectActive = 'border-accent-primary bg-accent-primary-soft text-accent-primary';

/** The operation's label on a row: a neutral chip (code + name), never the colour of the tab's own operation. */
function OperationChip({ op }: { op: WorkspaceOperation }) {
  return (
    <span className="inline-flex min-w-0 items-center gap-1 rounded-full bg-surface-muted px-1.5 py-0.5 text-[11px] text-text-secondary" title={operationLabel(op)}>
      <span aria-hidden="true" className="font-bold tracking-wide">{tenantCode(op.tenant_name)}</span>
      <span className="truncate">{operationLabel(op)}</span>
    </span>
  );
}

export default function AggregateInbox({ operations, onOpen }: Props) {
  const [filters, setFilters] = useState<AggregateFilters>(DEFAULT_AGGREGATE_FILTERS);
  const [search, setSearch] = useState('');
  const q = useDebounced(search.trim(), 300);
  const effective = useMemo(() => ({ ...filters, q }), [filters, q]);
  const set = (patch: Partial<AggregateFilters>) => setFilters((f) => ({ ...f, ...patch }));

  const reading = aggregateOperations(operations, effective);
  const limited = operations.filter((op) => op.limited);
  const lists = useQueries({
    queries: reading.map((op) => ({
      queryKey: aggregateKey(op, effective),
      queryFn: ({ signal }: { signal: AbortSignal }) => fetchOperationPage(op, effective, signal),
      refetchInterval: OPS_POLL_MS,
      staleTime: 5_000,
      retry: false,
      retryOnMount: false,
    })),
  });
  // a failing operation shows nothing of its cached rows (as the panel): only its error
  const rows = mergeAggregate(reading.map((op, i) => ({ op, page: lists[i]?.isError ? undefined : lists[i]?.data })));
  const loading = lists.some((l) => l.isLoading);
  const failed = reading.filter((_, i) => lists[i]?.isError);
  const truncated = reading.filter((_, i) => !lists[i]?.isError && lists[i]?.data?.more);

  // the labels of the current choices survive a reload of the rows that no longer contain them
  const known = useRef<{ queue?: Option; assignee?: Option }>({});
  const options = aggregateOptions(rows, effective, known.current);
  const remember = (kind: 'queue' | 'assignee', value: string, list: Option[]) => {
    known.current[kind] = list.find((o) => o.value === value);
  };

  return (
    <section aria-label="Todas as operações" className="flex h-full min-h-0 flex-col bg-surface">
      <header className="flex flex-col gap-3 border-b border-border-subtle px-4 pb-3 pt-4">
        <div className="flex items-start justify-between gap-2">
          <div className="min-w-0">
            <h1 className="text-lg font-semibold leading-tight text-text-primary">Todas as operações</h1>
            <p className="mt-0.5 text-[11px] text-text-tertiary" aria-live="polite">
              {loading ? 'Carregando…' : `${rows.length}${truncated.length ? '+' : ''} ${effective.waiting ? 'aguardando resposta' : 'em andamento'} · ${reading.length} ${reading.length === 1 ? 'operação' : 'operações'}`}
            </p>
          </div>
          <Icon name="conversations" size={20} className="mt-1 shrink-0 text-text-tertiary" />
        </div>
        <div className="grid grid-cols-2 rounded-control bg-surface-muted p-1" role="tablist" aria-label="Pendências">
          {[
            { id: true, label: 'Aguardando' },
            { id: false, label: 'Em andamento' },
          ].map((x) => (
            <button
              key={x.label}
              type="button"
              role="tab"
              aria-selected={effective.waiting === x.id}
              onClick={() => set({ waiting: x.id })}
              className={clsx(
                'h-7 rounded-control text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary',
                effective.waiting === x.id ? 'bg-surface text-text-primary shadow-sm' : 'text-text-secondary hover:text-text-primary',
              )}
            >
              {x.label}
            </button>
          ))}
        </div>
        <label className="relative block">
          <span className="sr-only">Buscar contato ou grupo</span>
          <Icon name="search" size={14} className="absolute left-2.5 top-1/2 -translate-y-1/2 text-text-tertiary" />
          <input
            type="search"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Buscar contato ou grupo..."
            className="w-full rounded-control border border-transparent bg-surface-muted py-1.5 pl-8 pr-3 text-sm text-text-primary placeholder:text-text-tertiary focus:outline-none focus:ring-2 focus:ring-accent-primary"
          />
        </label>
        <div className="-mx-1 flex gap-1.5 overflow-x-auto px-1 pb-0.5" role="group" aria-label="Filtros">
          <select
            aria-label="Operação"
            value={effective.operation}
            onChange={(e) => set({ operation: e.target.value, queue: effective.queue === 'mine' ? 'mine' : '' })}
            className={clsx(selectClass, effective.operation && selectActive)}
          >
            <option value="">Todas as operações</option>
            {operations
              .filter((op) => !op.limited)
              .map((op) => (
                <option key={op.key} value={op.key}>
                  {operationLabel(op)}
                </option>
              ))}
          </select>
          <select
            aria-label="Fila"
            value={effective.queue}
            onChange={(e) => {
              remember('queue', e.target.value, options.queues);
              set({ queue: e.target.value });
            }}
            className={clsx(selectClass, effective.queue && selectActive)}
          >
            <option value="">Todas as filas</option>
            <option value="mine">Minhas filas</option>
            {options.queues.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
            {!effective.operation && <option disabled>Escolha uma operação para ver as filas</option>}
          </select>
          <select
            aria-label="Agente"
            value={effective.assignee}
            onChange={(e) => {
              remember('assignee', e.target.value, options.assignees);
              set({ assignee: e.target.value });
            }}
            className={clsx(selectClass, effective.assignee && selectActive)}
          >
            <option value="">Qualquer agente</option>
            <option value="me">Comigo</option>
            <option value="none">Sem responsável</option>
            {options.assignees.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </select>
          <select
            aria-label="Tipo de conversa"
            value={effective.kind}
            onChange={(e) => set({ kind: e.target.value as AggregateFilters['kind'] })}
            className={clsx(selectClass, effective.kind && selectActive)}
          >
            <option value="">Privadas e grupos</option>
            <option value="private">Só privadas</option>
            <option value="group">Só grupos</option>
          </select>
        </div>
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        {failed.length > 0 && (
          <p role="status" className="mx-3 mt-2 rounded-control bg-status-danger-soft px-3 py-2 text-xs text-status-danger">
            Não foi possível ler: {failed.map((op) => operationLabel(op)).join(', ')}.
          </p>
        )}
        {!loading && rows.length === 0 && failed.length === 0 && (
          <p className="p-6 text-center text-sm text-text-secondary">{effective.waiting ? 'Ninguém aguardando resposta.' : 'Nenhuma conversa com esses filtros.'}</p>
        )}
        <ul className="divide-y divide-border-subtle">
          {rows.map(({ op, c }) => {
            const wait = waitInfo(c.waiting_since);
            const group = c.conversation_kind === 'group';
            return (
              <li key={`${op.key}:${c.id}`}>
                <button
                  type="button"
                  onClick={() => onOpen(op, c.id)}
                  aria-label={`${title(c)}, ${operationLabel(op)}`}
                  className="flex w-full min-w-0 items-start gap-3 px-4 py-3 text-left hover:bg-surface-muted focus-visible:bg-surface-muted focus-visible:outline-none"
                >
                  <span
                    aria-hidden="true"
                    className="flex h-10 w-10 shrink-0 items-center justify-center rounded-full bg-accent-primary-soft text-sm font-semibold text-accent-primary"
                  >
                    {group ? <Icon name="users" size={18} /> : (title(c).trim()[0] ?? '?').toUpperCase()}
                  </span>
                  <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                    <span className="flex min-w-0 items-baseline gap-2">
                      <span className="truncate text-sm font-semibold text-text-primary">{title(c)}</span>
                      <span className={clsx('ml-auto shrink-0 text-[11px]', wait ? TONE[wait.tone] : 'text-text-tertiary')}>
                        {wait ? wait.label : inboxTimeLabel(c.last_message_at)}
                      </span>
                    </span>
                    <span className="truncate text-xs text-text-secondary">{previewText(c)}</span>
                    <span className="mt-0.5 flex min-w-0 flex-wrap items-center gap-1.5 text-[11px] text-text-tertiary">
                      <OperationChip op={op} />
                      {c.queue_name && <span className="truncate">{c.queue_name}</span>}
                      <span className="truncate">{c.assigned_to_user_id ? (c.assigned_to_name || 'Com um agente') : 'Sem responsável'}</span>
                    </span>
                  </span>
                </button>
              </li>
            );
          })}
        </ul>
        {truncated.length > 0 && (
          <div className="px-4 py-3 text-xs text-text-tertiary">
            Há mais conversas em:{' '}
            {truncated.map((op, i) => (
              <span key={op.key}>
                {i > 0 && ', '}
                <button type="button" onClick={() => onOpen(op)} className="font-medium text-accent-primary hover:underline">
                  {operationLabel(op)}
                </button>
              </span>
            ))}
            . Abra a operação para ver todas.
          </div>
        )}
        {limited.length > 0 && (
          <div className="px-4 py-3 text-xs text-text-tertiary">
            Pelo Hub só com texto (fora desta lista):{' '}
            {limited.map((op, i) => (
              <span key={op.key}>
                {i > 0 && ', '}
                <button type="button" onClick={() => onOpen(op)} className="font-medium text-accent-primary hover:underline">
                  {op.tenant_name}
                  {op.waiting ? ` (${op.waiting})` : ''}
                </button>
              </span>
            ))}
          </div>
        )}
      </div>
    </section>
  );
}

