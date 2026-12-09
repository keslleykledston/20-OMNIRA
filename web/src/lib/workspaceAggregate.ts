import axios from 'axios'
import { API_BASE } from './config'
import { OPS_INBOX_KEY, WAITING_LIMIT, isDelegated, operationHeaders, type WorkspaceOperation } from './workspaceOps'
import type { ConversationItem } from '../types/api'

// Workspace "Todas as operações" (docs/product/W5-W6-PARITY.md). One list of what a person may attend across ALL their operations, built in the
// browser from the EXISTING list of each operation, read with that operation's own acting value (lib/workspaceOps.ts operationHeaders). There is no
// cross-tenant request and no new authority: each request is one tenant session on the server (middleware + RLS + the contract's queue scope),
// and the filters below are the list's own VIEW filters (never authorization). A limited operation (Hub text view only) has no list here.

export interface AggregateFilters {
  /** '' = every operation; otherwise one operation's key. */
  operation: string
  /** true = only conversations waiting for an answer (the last message is the customer's). */
  waiting: boolean
  /** '' all, 'private' (every non-group attendance), 'group' (WhatsApp groups). */
  kind: '' | 'private' | 'group'
  /** '' all, 'me', 'none' (nobody holds it), or a user id. */
  assignee: string
  /** '' all, 'mine' (my queues + what I hold), or a queue id of the selected operation (queues are per operation). */
  queue: string
  /** Contact name/phone or group name (server search). */
  q: string
}

export const DEFAULT_AGGREGATE_FILTERS: AggregateFilters = { operation: '', waiting: true, kind: '', assignee: '', queue: '', q: '' }

/** Per operation: the first page of its list, newest activity first (as the server orders it). The view says when an operation has more. */
export const AGGREGATE_LIMIT = WAITING_LIMIT

/** The operations the aggregated list reads: never a limited one; one only, when the filter names it. */
export function aggregateOperations(ops: WorkspaceOperation[], f: Pick<AggregateFilters, 'operation'>): WorkspaceOperation[] {
  return ops.filter((op) => !op.limited && (!f.operation || op.key === f.operation))
}

/** The query of one operation's list for these filters (exactly the list's documented parameters). */
export function aggregateParams(f: AggregateFilters): Record<string, string | number | boolean> {
  const p: Record<string, string | number | boolean> = { limit: AGGREGATE_LIMIT }
  if (f.waiting) p.waiting = true
  if (f.kind) p.conversation_kind = f.kind
  if (f.assignee) p.assigned = f.assignee
  // a queue id is meaningful only with its operation selected (queues belong to one operation); "mine" goes to every operation
  if (f.queue === 'mine' || (f.queue && f.operation)) p.queue = f.queue
  const q = f.q.trim()
  if (q) p.q = q.slice(0, 100)
  return p
}

/** Cache key: under the operation's own prefix, so the operations panel's stream refresh and access-loss cleanup reach it too. */
export const aggregateKey = (op: Pick<WorkspaceOperation, 'key'>, f: AggregateFilters) => [OPS_INBOX_KEY, op.key, 'all', JSON.stringify(aggregateParams(f))] as const

export interface OperationPage {
  items: ConversationItem[]
  more: boolean
}

export async function fetchOperationPage(op: WorkspaceOperation, f: AggregateFilters, signal?: AbortSignal): Promise<OperationPage> {
  const res = await axios.get<{ items?: ConversationItem[]; has_more?: boolean }>(`${API_BASE}/tenants/${op.tenant_id}/inbox/conversations`, {
    params: aggregateParams(f),
    headers: operationHeaders(op),
    signal,
  })
  return { items: res.data?.items ?? [], more: !!res.data?.has_more }
}

export interface AggregateRow {
  op: WorkspaceOperation
  c: ConversationItem
}

const time = (iso: string | undefined) => {
  const t = iso ? Date.parse(iso) : NaN
  return Number.isNaN(t) ? 0 : t
}

/**
 * One list from the operations' pages. Who waits comes first, the longest wait on top (waiting_since ascending); then the others, newest activity
 * first. The same conversation reached by two operations (member AND delegate of the same instance) is shown once, under the first operation of
 * the list (the order of GET /me/operations: the person's own operations come first).
 */
export function mergeAggregate(pages: { op: WorkspaceOperation; page: OperationPage | undefined }[]): AggregateRow[] {
  const seen = new Set<string>()
  const rows: AggregateRow[] = []
  for (const { op, page } of pages) {
    for (const c of page?.items ?? []) {
      const id = `${op.tenant_id}:${c.id}`
      if (seen.has(id)) continue
      seen.add(id)
      rows.push({ op, c })
    }
  }
  return rows.sort((a, b) => {
    const wa = a.c.waiting_since ? time(a.c.waiting_since) : 0
    const wb = b.c.waiting_since ? time(b.c.waiting_since) : 0
    if (!!wa !== !!wb) return wa ? -1 : 1
    if (wa && wb && wa !== wb) return wa - wb
    return time(b.c.last_message_at ?? b.c.updated_at) - time(a.c.last_message_at ?? a.c.updated_at)
  })
}

/** The label of a row's operation: the instance, and the Hub it is attended through. */
export function operationLabel(op: Pick<WorkspaceOperation, 'tenant_name' | 'acting' | 'hub_name'>): string {
  return isDelegated(op) ? `${op.tenant_name} · via ${op.hub_name ?? 'Hub'}` : op.tenant_name
}

export interface Option {
  value: string
  label: string
}

/**
 * Queue and agent choices offered by the filters, read from what was loaded (the list carries queue_name and assigned_to_name). A queue is
 * offered only with one operation selected; the current choice is always kept, so it can be seen and undone.
 */
export function aggregateOptions(rows: AggregateRow[], f: AggregateFilters, keep?: { queue?: Option; assignee?: Option }): { queues: Option[]; assignees: Option[] } {
  const queues = new Map<string, string>()
  const assignees = new Map<string, string>()
  for (const { op, c } of rows) {
    if (f.operation && op.key === f.operation && c.queue_id) queues.set(c.queue_id, c.queue_name || 'Fila sem nome')
    if (c.assigned_to_user_id) assignees.set(c.assigned_to_user_id, c.assigned_to_name || 'Agente')
  }
  if (keep?.queue && f.queue === keep.queue.value && !queues.has(keep.queue.value)) queues.set(keep.queue.value, keep.queue.label)
  if (keep?.assignee && f.assignee === keep.assignee.value && !assignees.has(keep.assignee.value)) assignees.set(keep.assignee.value, keep.assignee.label)
  const sorted = (m: Map<string, string>) => [...m].map(([value, label]) => ({ value, label })).sort((a, b) => a.label.localeCompare(b.label, 'pt-BR'))
  return { queues: sorted(queues), assignees: sorted(assignees) }
}

/** `/inbox?visao=todas`: the aggregated view of "Conversas". */
export const AGGREGATE_VIEW = 'todas'
