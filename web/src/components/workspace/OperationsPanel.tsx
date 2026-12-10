import { useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import clsx from 'clsx';
import { useRealtimeEvents } from '../../hooks/useRealtimeEvents';
import { OPS_KEY, isCurrentOperation, isDelegated, liveOperations, type WorkspaceOperation } from '../../lib/workspaceOps';
import { Icon, TenantBadge } from '../primitives';

interface Props {
  operations: WorkspaceOperation[];
  current: { tenantId: string; actingHub: string };
  onOpen: (op: WorkspaceOperation, conversationId?: string) => void;
  activeLimited?: string;
  onOpenAll?: () => void;
  allActive?: boolean;
}

function OperationStream({ op }: { op: WorkspaceOperation }) {
  const queryClient = useQueryClient();
  useRealtimeEvents({
    tenantId: op.tenant_id,
    acting: op.acting,
    onEvent: () => { void queryClient.invalidateQueries({ queryKey: [OPS_KEY], exact: true }); },
    onReconnect: () => { void queryClient.invalidateQueries({ queryKey: [OPS_KEY], exact: true }); },
  });
  return null;
}

export default function OperationsPanel({ operations, current, onOpen, activeLimited, onOpenAll, allActive }: Props) {
  const [collapsed, setCollapsed] = useState(true);
  const queryClient = useQueryClient();
  const refresh = () => { void queryClient.invalidateQueries({ queryKey: [OPS_KEY], exact: true }); };
  const streams = liveOperations(operations, current.tenantId, current.actingHub).map((op) => <OperationStream key={op.key} op={op} />);
  return (
    <nav aria-label="Operações" className={clsx('flex h-full min-h-0 shrink-0 flex-col bg-surface-subtle', collapsed ? 'w-14 items-center py-2' : 'w-[248px] overflow-y-auto py-2')}>
      {streams}
      <div className={clsx('flex items-center', collapsed ? 'flex-col gap-2' : 'justify-between pl-3 pr-2 pb-1')}>
        {!collapsed && <p className="text-xs font-semibold uppercase tracking-wide text-text-tertiary">Operações</p>}
        <button type="button" aria-label={collapsed ? 'Expandir operações' : 'Recolher operações'} aria-expanded={!collapsed} title={collapsed ? 'Expandir operações' : 'Recolher operações'} onClick={() => setCollapsed(!collapsed)} className="flex h-8 w-8 items-center justify-center rounded-control text-text-secondary hover:bg-surface-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"><Icon name="chevron-down" size={16} className={collapsed ? '-rotate-90' : 'rotate-90'} /></button>
      </div>
      {onOpenAll && <button type="button" onClick={onOpenAll} aria-label="Todas as operações" title="Todas as operações" aria-current={allActive ? 'true' : undefined} className={clsx('mb-1 flex items-center rounded-control font-medium hover:bg-surface-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary', collapsed ? 'h-10 w-10 justify-center' : 'mx-2 gap-2 px-2 py-2 text-left text-sm', allActive ? 'bg-accent-primary-soft text-accent-primary' : 'text-text-primary')}><Icon name="conversations" size={16} className="shrink-0" />{!collapsed && <span className="truncate">Todas as operações</span>}</button>}
      <div className="min-h-0 flex-1 overflow-y-auto">
        {operations.map((op) => {
          const active = !allActive && (op.limited ? activeLimited === op.tenant_id : isCurrentOperation(op, current.tenantId, current.actingHub) && !activeLimited);
          const count = op.waiting === undefined || op.waiting <= 0 ? '' : op.waiting > 99 ? '99+' : String(op.waiting);
          const label = op.tenant_name || 'Operação';
          const mode = isDelegated(op) ? 'delegado pelo Hub' : 'atendimento próprio';
          const tooltip = `${label}, ${mode}${count ? `, ${op.waiting} aguardando` : ', sem atendimentos aguardando'}`;
          return <button key={op.key} type="button" onClick={() => { refresh(); onOpen(op); }} aria-current={active ? 'true' : undefined} aria-label={tooltip} title={collapsed ? tooltip : undefined} className={clsx('group relative mx-1 mb-1 flex min-w-0 items-center rounded-control text-left hover:bg-surface-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary', collapsed ? 'h-11 w-11 justify-center' : 'w-[calc(100%-0.5rem)] gap-2 px-2 py-2', active && 'bg-accent-primary-soft text-accent-primary')}>
            <span className="min-w-0 flex-1">{collapsed ? <Icon name="supervisor" size={18} /> : <><TenantBadge name={label} className="max-w-full" /><span className="mt-0.5 block truncate text-xs text-text-secondary">{mode}{op.limited ? ' · só texto' : ''}</span></>}</span>
            {count && <span aria-label={`${op.waiting} esperando resposta`} className={clsx('shrink-0 rounded-full bg-status-warning-soft px-1.5 text-xs font-semibold text-status-warning-strong', collapsed && 'absolute -right-0.5 -top-0.5 min-w-5 text-center')}>{count}</span>}
          </button>;
        })}
      </div>
    </nav>
  );
}
