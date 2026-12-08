import axios from 'axios'
import { API_BASE } from './config'
import { authHeaders } from './session'
import { ACTING_HEADER } from './acting'
import { enterDelegatedInstance, switchTenant } from './tenants'
import { goToContext } from './workspaceContext'
import type { ConversationItem } from '../types/api'

// Workspace operations panel (W3/W4, docs/product/PRODUCT-RECOVERY.md §5.1). The person's operations, grouped like communities in the "Conversas"
// screen, each read through the EXISTING tenant routes with ITS OWN acting value. There is no cross-tenant request: one operation = one request
// = one tenant session on the server (middleware + RLS). Nothing here grants anything: /me/operations only describes, every request is
// authorized again, and a stale operation is simply refused (its section shows the error).

/** GET /me/operations (contracts/openapi/omnira-v1.yaml, listMyOperations). */
export interface WorkspaceOperation {
  key: string // m:<tenant> | h:<hub>:<tenant>
  tenant_id: string
  tenant_name: string
  acting: string // member | hub:<hub_id>
  hub_id?: string
  hub_name?: string
  /** An instance reached through the Hub without the full context: only the Hub's text view of it opens (W5/W6). Never streamed nor listed here. */
  limited?: boolean
  /** What waits for an answer, counted by the server (delegated and limited operations; absent for a member operation). */
  waiting?: number
}

export const workspaceOpsAPI = {
  list: () =>
    axios
      .get<WorkspaceOperation[]>(`${API_BASE}/me/operations`, { params: { include: 'waiting,limited' }, headers: authHeaders() })
      .then((r) => r.data ?? []),
}

/**
 * What waits across the person's operations, as the server counted it (the badge of "Conversas"): the same instance reached by two Hubs counts once,
 * member operations carry no count (their list is the instance's own).
 */
export function waitingAcrossOperations(ops: WorkspaceOperation[] | undefined): number {
  const seen = new Set<string>()
  let total = 0
  for (const op of ops ?? []) {
    if (op.waiting === undefined || seen.has(op.tenant_id)) continue
    seen.add(op.tenant_id)
    total += op.waiting
  }
  return total
}

/** The count shown for an operation: the server's when it gave one, otherwise the length of the operation's own waiting list. */
export const operationCountLabel = (op: WorkspaceOperation, w: OperationWaiting | undefined): string =>
  op.waiting !== undefined ? (op.waiting > 0 ? String(op.waiting) : '') : waitingLabel(w)

export const OPS_KEY = 'workspace-operations'
/** Cache key of one operation's list: prefixed by the operation (whose key already carries the acting dimension). */
export const OPS_INBOX_KEY = 'workspace-ops-inbox'
export const opsInboxKey = (op: Pick<WorkspaceOperation, 'key'>) => [OPS_INBOX_KEY, op.key] as const
/** Conversations waiting for an answer read per operation; the count shows "50+" beyond. */
export const WAITING_LIMIT = 50
/** Operations (other than the tab's) that get a live stream; the others, and any refused stream, rely on the poll. */
export const MAX_LIVE_STREAMS = 3
export const OPS_POLL_MS = 30_000

export const isDelegated = (op: Pick<WorkspaceOperation, 'acting'>) => op.acting.startsWith('hub:')

/**
 * Headers of a request for ONE operation: its own acting value, always explicit ("member" included). The tab's acting interceptor leaves a
 * request that already carries the header alone, so an operation's request never borrows the tab's hub, and a delegated one never goes out
 * as a member request.
 */
export const operationHeaders = (op: Pick<WorkspaceOperation, 'acting'>): Record<string, string> => ({
  ...authHeaders(),
  [ACTING_HEADER]: op.acting,
})

export interface OperationWaiting {
  items: ConversationItem[]
  more: boolean
}

/**
 * What waits for an answer in one operation (server-side filter `waiting=true`, open conversations, newest first). A group conversation of a
 * delegated operation is shown exactly when the server returns it (ADR-0061 G4: group.read in the hub's grant and contract, inside the contract's
 * queue scope, decided by the database); the client adds no rule of its own.
 */
export async function fetchOperationWaiting(op: WorkspaceOperation, signal?: AbortSignal): Promise<OperationWaiting> {
  const res = await axios.get<{ items?: ConversationItem[]; has_more?: boolean }>(`${API_BASE}/tenants/${op.tenant_id}/inbox/conversations`, {
    params: { waiting: true, limit: WAITING_LIMIT },
    headers: operationHeaders(op),
    signal,
  })
  return { items: res.data?.items ?? [], more: !!res.data?.has_more }
}

export const waitingLabel = (w: OperationWaiting | undefined): string => (!w ? '' : w.more ? `${WAITING_LIMIT}+` : w.items.length ? String(w.items.length) : '')

/** The operation the tab works in now (tenant + acting hub of the tab). */
export function isCurrentOperation(op: WorkspaceOperation, tenantId: string, actingHub: string): boolean {
  if (op.limited) return false // a limited operation is never the tab's session (the Hub's text view runs outside the delegated context)
  return op.tenant_id === tenantId && op.acting === (actingHub ? `hub:${actingHub}` : 'member')
}

/** Which operations get a live stream: up to MAX_LIVE_STREAMS, never the tab's own (the InboxWorkspace already streams it). */
export function liveOperations(ops: WorkspaceOperation[], tenantId: string, actingHub: string, max = MAX_LIVE_STREAMS): WorkspaceOperation[] {
  return ops.filter((op) => !op.limited && !isCurrentOperation(op, tenantId, actingHub)).slice(0, Math.max(0, max))
}

/** Where an operation (and optionally one of its conversations) opens in "Conversas". A delegated operation names its hub. */
export function operationUrl(op: WorkspaceOperation, conversationId?: string): string {
  const q = new URLSearchParams({ instancia: op.tenant_id })
  // only a full delegated operation names its hub: a limited one opens the Hub's text view of the instance (ConversationsEntry)
  if (isDelegated(op) && op.hub_id && !op.limited) q.set('hub', op.hub_id)
  if (conversationId) q.set('conversation_id', conversationId)
  return `/inbox?${q.toString()}`
}

/**
 * Opens an operation (or one of its conversations) in this tab. The tab's operation changes through the W2 mechanism (switchTenant /
 * enterDelegatedInstance + goToContext: unsaved work asked first, requests cancelled, cache dropped, routes remounted, no reload) unless it is
 * already the tab's operation, in which case only the in-app location changes.
 */
export function openOperation(
  op: WorkspaceOperation,
  conversationId: string | undefined,
  current: { tenantId: string; actingHub: string },
  sameOperation: (path: string) => void,
): void {
  const url = operationUrl(op, conversationId)
  // a limited operation only changes the in-app location: "Conversas" then leaves any delegated context and shows the Hub's text view
  if (op.limited || isCurrentOperation(op, current.tenantId, current.actingHub)) {
    sameOperation(url)
    return
  }
  if (isDelegated(op)) {
    if (!op.hub_id) return
    enterDelegatedInstance(op.tenant_id, op.hub_id, op.tenant_name, () => goToContext(url))
    return
  }
  switchTenant(op.tenant_id, () => goToContext(url))
}
