import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClientProvider } from '@tanstack/react-query'
import axios, { type AxiosAdapter } from 'axios'
import { queryClient } from '../lib/queryClient'
import { TENANT_KEY } from '../lib/session'
import { installActingInterceptor, setActing } from '../lib/acting'
import type { WorkspaceOperation } from '../lib/workspaceOps'
import {
  DEFAULT_AGGREGATE_FILTERS,
  aggregateOperations,
  aggregateOptions,
  aggregateParams,
  mergeAggregate,
  operationLabel,
  type AggregateFilters,
} from '../lib/workspaceAggregate'
import AggregateInbox from '../components/workspace/AggregateInbox'

// "Todas as operações": one list from each operation's own list (own acting value), labelled per operation; the filters are the list's own
// parameters; nothing of a limited or failing operation appears.

const A = 'aaaaaaaa-0000-0000-0000-00000000000a'
const B = 'bbbbbbbb-0000-0000-0000-00000000000b'
const L = 'cccccccc-0000-0000-0000-00000000000c'
const H = '11111111-0000-0000-0000-0000000000a1'
const opA: WorkspaceOperation = { key: `m:${A}`, tenant_id: A, tenant_name: 'ISP Alfa', acting: 'member' }
const opB: WorkspaceOperation = { key: `h:${H}:${B}`, tenant_id: B, tenant_name: 'ISP Beta', acting: `hub:${H}`, hub_id: H, hub_name: 'K3G Hub' }
const opAHub: WorkspaceOperation = { key: `h:${H}:${A}`, tenant_id: A, tenant_name: 'ISP Alfa', acting: `hub:${H}`, hub_id: H, hub_name: 'K3G Hub' }
const opL: WorkspaceOperation = { key: `h:${H}:${L}`, tenant_id: L, tenant_name: 'ISP Limitada', acting: `hub:${H}`, hub_id: H, hub_name: 'K3G Hub', limited: true, waiting: 3 }

const f = (patch: Partial<AggregateFilters> = {}): AggregateFilters => ({ ...DEFAULT_AGGREGATE_FILTERS, ...patch })
const conv = (id: string, extra: Record<string, unknown> = {}) => ({
  id,
  contact_name: `Cliente ${id}`,
  contact_phone: '',
  status: 'open',
  updated_at: '2026-12-08T10:00:00Z',
  last_message_at: '2026-12-08T10:00:00Z',
  last_message_direction: 'inbound',
  last_message_preview: `oi ${id}`,
  ...extra,
})

describe('filters are the list parameters, never authorization', () => {
  it('maps every filter to the documented query', () => {
    expect(aggregateParams(f())).toEqual({ limit: 50, waiting: true })
    expect(aggregateParams(f({ waiting: false, kind: 'group', assignee: 'none', q: '  grupo  ' }))).toEqual({ limit: 50, conversation_kind: 'group', assigned: 'none', q: 'grupo' })
    expect(aggregateParams(f({ kind: 'private', assignee: 'me' }))).toMatchObject({ conversation_kind: 'private', assigned: 'me' })
    // "mine" goes to every operation; a queue id only with its operation selected (queues belong to one operation)
    expect(aggregateParams(f({ queue: 'mine' }))).toMatchObject({ queue: 'mine' })
    expect(aggregateParams(f({ queue: 'q-1' }))).not.toHaveProperty('queue')
    expect(aggregateParams(f({ queue: 'q-1', operation: opA.key }))).toMatchObject({ queue: 'q-1' })
    expect(String(aggregateParams(f({ q: 'x'.repeat(150) })).q)).toHaveLength(100)
  })

  it('reads every non-limited operation, or only the one chosen', () => {
    expect(aggregateOperations([opA, opB, opL], f()).map((o) => o.key)).toEqual([opA.key, opB.key])
    expect(aggregateOperations([opA, opB, opL], f({ operation: opB.key })).map((o) => o.key)).toEqual([opB.key])
    expect(aggregateOperations([opA, opB, opL], f({ operation: opL.key }))).toEqual([])
  })
})

describe('merge and labels', () => {
  it('who waits longest comes first, then newest activity; a conversation reached by two operations once, under the first', () => {
    const rows = mergeAggregate([
      { op: opA, page: { items: [conv('a1', { waiting_since: '2026-12-08T09:00:00Z' }), conv('a2', { last_message_at: '2026-12-08T11:00:00Z' })] as never, more: false } },
      { op: opB, page: { items: [conv('b1', { waiting_since: '2026-12-08T08:00:00Z' }), conv('b2', { last_message_at: '2026-12-08T12:00:00Z' })] as never, more: false } },
      { op: opAHub, page: { items: [conv('a1', { waiting_since: '2026-12-08T09:00:00Z' })] as never, more: false } },
    ])
    expect(rows.map((r) => `${r.c.id}@${r.op.key}`)).toEqual([`b1@${opB.key}`, `a1@${opA.key}`, `b2@${opB.key}`, `a2@${opA.key}`])
  })

  it('a page that failed or has not answered contributes nothing', () => {
    expect(mergeAggregate([{ op: opA, page: undefined }])).toEqual([])
  })

  it('labels the operation, and the Hub when it is attended through one', () => {
    expect(operationLabel(opA)).toBe('ISP Alfa')
    expect(operationLabel(opB)).toBe('ISP Beta · via K3G Hub')
  })

  it('offers queues only of the chosen operation, agents of every one, and keeps the current choice', () => {
    const rows = mergeAggregate([
      { op: opA, page: { items: [conv('a1', { queue_id: 'qa', queue_name: 'Financeiro', assigned_to_user_id: 'u1', assigned_to_name: 'Ana' })] as never, more: false } },
      { op: opB, page: { items: [conv('b1', { queue_id: 'qb', queue_name: 'Suporte', assigned_to_user_id: 'u2', assigned_to_name: 'Bia' })] as never, more: false } },
    ])
    expect(aggregateOptions(rows, f()).queues).toEqual([])
    expect(aggregateOptions(rows, f()).assignees.map((o) => o.label)).toEqual(['Ana', 'Bia'])
    expect(aggregateOptions(rows, f({ operation: opA.key })).queues).toEqual([{ value: 'qa', label: 'Financeiro' }])
    expect(aggregateOptions([], f({ assignee: 'u9' }), { assignee: { value: 'u9', label: 'Caio' } }).assignees).toEqual([{ value: 'u9', label: 'Caio' }])
  })
})

type Sent = { tenant: string; acting: unknown; params: Record<string, unknown> }
let sent: Sent[] = []
let answer: (tenant: string, params: Record<string, unknown>) => { status: number; items?: unknown[]; more?: boolean } = () => ({ status: 200, items: [] })
const adapter: AxiosAdapter = (config) => {
  const tenant = String(config.url ?? '').split('/tenants/')[1]?.split('/')[0] ?? ''
  const params = { ...(config.params as Record<string, unknown>) }
  sent.push({ tenant, acting: config.headers.get('X-Omnira-Acting-As'), params })
  const a = answer(tenant, params)
  if (a.status !== 200) return Promise.reject(Object.assign(new Error('refused'), { response: { status: a.status }, isAxiosError: true }))
  return Promise.resolve({ data: { items: a.items ?? [], has_more: !!a.more }, status: 200, statusText: 'OK', headers: {}, config })
}

beforeEach(() => {
  sent = []
  axios.defaults.adapter = adapter
  installActingInterceptor()
  localStorage.clear()
  localStorage.setItem('token', 'tok')
  queryClient.clear()
})
afterEach(() => {
  cleanup()
  queryClient.clear()
  vi.restoreAllMocks()
})

const mount = (ops: WorkspaceOperation[], onOpen = vi.fn()) => {
  render(
    <QueryClientProvider client={queryClient}>
      <AggregateInbox operations={ops} onOpen={onOpen} />
    </QueryClientProvider>,
  )
  return onOpen
}

describe('AggregateInbox', () => {
  it('reads each operation with its own acting value (never the tab one), labels each row and opens it in its operation', async () => {
    localStorage.setItem(TENANT_KEY, A)
    setActing(H, 'ISP Alfa') // the tab acts for the hub in A: no request below may borrow it
    answer = (t) => ({ status: 200, items: t === A ? [conv('a1', { waiting_since: '2026-12-08T09:00:00Z' })] : [conv('b1', { waiting_since: '2026-12-08T08:00:00Z', queue_name: 'Suporte' })] })
    const onOpen = mount([opA, opB, opL])
    const list = await screen.findByRole('region', { name: 'Todas as operações' })
    const rowB = await within(list).findByRole('button', { name: 'Cliente b1, ISP Beta · via K3G Hub' })
    expect(within(list).getByRole('button', { name: 'Cliente a1, ISP Alfa' })).toBeTruthy()
    expect(within(rowB).getByText('Suporte')).toBeTruthy()
    expect(sent.map((s) => [s.tenant, s.acting]).sort()).toEqual([
      [A, 'member'],
      [B, `hub:${H}`],
    ])
    // the limited operation is never read here: it is offered as a way to its text view
    expect(sent.some((s) => s.tenant === L)).toBe(false)
    expect(screen.getByRole('button', { name: 'ISP Limitada (3)' })).toBeTruthy()
    fireEvent.click(rowB)
    expect(onOpen).toHaveBeenCalledWith(opB, 'b1')
  })

  it('filters go to every operation as list parameters', async () => {
    answer = () => ({ status: 200, items: [] })
    mount([opA, opB])
    await screen.findByText('Ninguém aguardando resposta.')
    fireEvent.change(screen.getByLabelText('Tipo de conversa'), { target: { value: 'group' } })
    fireEvent.change(screen.getByLabelText('Agente'), { target: { value: 'none' } })
    fireEvent.click(screen.getByRole('tab', { name: 'Em andamento' }))
    await waitFor(() => {
      const last = sent.filter((s) => s.params.conversation_kind === 'group' && s.params.assigned === 'none' && !s.params.waiting)
      expect(last.map((s) => s.tenant).sort()).toEqual([A, B].sort())
    })
    // one operation chosen: a new filter reaches only that operation
    fireEvent.change(screen.getByLabelText('Operação'), { target: { value: opB.key } })
    sent = []
    fireEvent.change(screen.getByLabelText('Tipo de conversa'), { target: { value: 'private' } })
    await waitFor(() => expect(sent.length).toBeGreaterThan(0))
    expect(new Set(sent.map((s) => s.tenant))).toEqual(new Set([B]))
  })

  it('a refused operation shows its error and none of its rows; the others still show', async () => {
    answer = (t) => (t === B ? { status: 403 } : { status: 200, items: [conv('a1', { waiting_since: '2026-12-08T09:00:00Z' })] })
    mount([opA, opB])
    expect(await screen.findByText(/Não foi possível ler: ISP Beta · via K3G Hub/)).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Cliente a1, ISP Alfa' })).toBeTruthy()
  })

  it('says which operations have more than the first page', async () => {
    answer = (t) => ({ status: 200, items: [conv(`${t[0]}1`, { waiting_since: '2026-12-08T09:00:00Z' })], more: t === B })
    const onOpen = mount([opA, opB])
    const more = await screen.findByRole('button', { name: 'ISP Beta · via K3G Hub' })
    fireEvent.click(more)
    expect(onOpen).toHaveBeenCalledWith(opB)
  })
})
