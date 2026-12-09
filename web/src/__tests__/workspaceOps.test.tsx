import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor, fireEvent, cleanup } from '@testing-library/react'
import { QueryClientProvider } from '@tanstack/react-query'
import axios, { type AxiosAdapter, type InternalAxiosRequestConfig } from 'axios'
import { queryClient } from '../lib/queryClient'
import { TENANT_KEY, getTenantId } from '../lib/session'
import { ACTING_KEY, getActingHub, installActingInterceptor, setActing } from '../lib/acting'
import { registerNavigator, setSoftSwitch } from '../lib/workspaceContext'
import {
  fetchOperationWaiting,
  isCurrentOperation,
  liveOperations,
  OPS_KEY,
  opsInboxKey,
  openOperation,
  operationUrl,
  waitingLabel,
  type WorkspaceOperation,
} from '../lib/workspaceOps'
import OperationsPanel from '../components/workspace/OperationsPanel'

// W3/W4: the operations panel reads every operation through the existing tenant routes with ITS OWN acting value, keeps each operation's data
// under its own key, and switches the tab's operation with the W2 mechanism. The races the owner asked for: switching while lists load, and a
// stream event of the old operation arriving after the switch.

const A = 'aaaaaaaa-0000-0000-0000-00000000000a'
const B = 'bbbbbbbb-0000-0000-0000-00000000000b'
const C = 'cccccccc-0000-0000-0000-00000000000c'
const H = '11111111-0000-0000-0000-0000000000a1'
const opA: WorkspaceOperation = { key: `m:${A}`, tenant_id: A, tenant_name: 'ISP Alfa', acting: 'member' }
const opB: WorkspaceOperation = { key: `h:${H}:${B}`, tenant_id: B, tenant_name: 'ISP Beta', acting: `hub:${H}`, hub_id: H, hub_name: 'K3G Hub' }
const opC: WorkspaceOperation = { key: `m:${C}`, tenant_id: C, tenant_name: 'ISP Gama', acting: 'member' }
// the same tenant as A, delegated: member and delegate are two operations
const opAHub: WorkspaceOperation = { key: `h:${H}:${A}`, tenant_id: A, tenant_name: 'ISP Alfa', acting: `hub:${H}`, hub_id: H, hub_name: 'K3G Hub' }

type Sent = { url: string; acting: unknown; signal?: AbortSignal }
type Pending = { config: InternalAxiosRequestConfig; resolve: (items: unknown[]) => void }

let sent: Sent[] = []
let pending: Pending[] = []
let autoAnswer: ((url: string) => unknown[] | undefined) | null = null

const adapter: AxiosAdapter = (config) => {
  const url = String(config.url ?? '')
  sent.push({ url, acting: config.headers.get('X-Omnira-Acting-As'), signal: config.signal as AbortSignal | undefined })
  const respond = (items: unknown[]) => ({ data: { items, has_more: false }, status: 200, statusText: 'OK', headers: {}, config })
  const auto = autoAnswer?.(url)
  if (auto) return Promise.resolve(respond(auto))
  return new Promise((resolve, reject) => {
    const signal = config.signal as AbortSignal | undefined
    signal?.addEventListener?.('abort', () => reject(new axios.CanceledError('aborted')))
    pending.push({ config, resolve: (items) => resolve(respond(items)) })
  })
}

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

// SSE: every fetch is a stream the test controls
type Stream = { url: string; acting: string; push: (data: unknown) => void }
let streams: Stream[] = []
function stubStreams() {
  streams = []
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init: { headers: Record<string, string>; signal: AbortSignal }) => {
      let ctrl!: ReadableStreamDefaultController<Uint8Array>
      const body = new ReadableStream<Uint8Array>({ start: (c) => void (ctrl = c) })
      init.signal.addEventListener('abort', () => {
        try {
          ctrl.error(new DOMException('aborted', 'AbortError'))
        } catch {
          /* already closed */
        }
      })
      streams.push({
        url,
        acting: init.headers['X-Omnira-Acting-As'],
        push: (d) => {
          try {
            ctrl.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(d)}\n\n`))
          } catch {
            /* stream ended */
          }
        },
      })
      return Promise.resolve({ ok: true, status: 200, body })
    }),
  )
}

const listCalls = (tenant: string) => sent.filter((s) => s.url.includes(`/tenants/${tenant}/inbox/conversations`)).length

beforeEach(() => {
  sent = []
  pending = []
  autoAnswer = null
  axios.defaults.adapter = adapter
  installActingInterceptor()
  localStorage.clear()
  localStorage.setItem('token', 'tok')
  queryClient.clear()
  setSoftSwitch(false)
  registerNavigator(null)
})
afterEach(() => {
  cleanup()
  queryClient.clear()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('one request per operation, with its own acting value', () => {
  it('sends the operation acting value, never the tab one (member included)', async () => {
    autoAnswer = () => []
    // the tab acts for the hub in A
    localStorage.setItem(TENANT_KEY, A)
    setActing(H, 'ISP Alfa')
    await fetchOperationWaiting(opA)
    await fetchOperationWaiting(opB)
    await fetchOperationWaiting(opAHub)
    expect(sent.map((s) => [s.url.split('/tenants/')[1].split('/')[0], s.acting])).toEqual([
      [A, 'member'],
      [B, `hub:${H}`],
      [A, `hub:${H}`],
    ])
  })

  it('a group conversation is shown exactly when the server returns it, member or delegated (ADR-0062 G4: the database decides)', async () => {
    autoAnswer = () => [conv('c1'), conv('g1', { conversation_kind: 'group', wa_group_id: 'wg', group_name: 'Grupo' })]
    expect((await fetchOperationWaiting(opA)).items.map((c) => c.id)).toEqual(['c1', 'g1'])
    expect((await fetchOperationWaiting(opB)).items.map((c) => c.id)).toEqual(['c1', 'g1'])
    autoAnswer = () => [conv('c1')] // a grant without group.read: the server returns no group, and none appears
    expect((await fetchOperationWaiting(opB)).items.map((c) => c.id)).toEqual(['c1'])
  })

  it('knows the tab operation, streams at most 3 others, and builds the URL of each operation', () => {
    expect(isCurrentOperation(opA, A, '')).toBe(true)
    expect(isCurrentOperation(opAHub, A, '')).toBe(false)
    expect(isCurrentOperation(opAHub, A, H)).toBe(true)
    const many = [opA, opB, opC, opAHub, { ...opC, key: 'm:x', tenant_id: 'x' }]
    expect(liveOperations(many, A, '').map((o) => o.key)).toEqual([opB.key, opC.key, opAHub.key])
    expect(operationUrl(opA, 'c1')).toBe(`/inbox?instancia=${A}&conversation_id=c1`)
    expect(operationUrl(opB, 'c2')).toBe(`/inbox?instancia=${B}&hub=${H}&conversation_id=c2`)
    expect(waitingLabel({ items: [], more: true })).toBe('50+')
    expect(waitingLabel({ items: [], more: false })).toBe('')
  })
})

function renderPanel(ops: WorkspaceOperation[], current: { tenantId: string; actingHub: string }, onOpen: (op: WorkspaceOperation, id?: string) => void = vi.fn()) {
  return render(
    <QueryClientProvider client={queryClient}>
      <OperationsPanel operations={ops} current={current} onOpen={onOpen} />
    </QueryClientProvider>,
  )
}

describe('switching operation', () => {
  it('while lists are loading: the old requests are cancelled, nothing late is kept, and the next requests carry the new operation', async () => {
    stubStreams()
    localStorage.setItem(TENANT_KEY, A)
    setSoftSwitch(true)
    const nav = vi.fn()
    registerNavigator(nav)
    const here = { tenantId: A, actingHub: '' }
    renderPanel([opA, opB], here, (op: WorkspaceOperation, id?: string) => openOperation(op, id, { tenantId: getTenantId(), actingHub: getActingHub() }, nav))
    await waitFor(() => expect(pending.length).toBe(2))
    // B answers, A is still loading
    const pa = pending.find((p) => String(p.config.url).includes(`/tenants/${A}/`))!
    const pb = pending.find((p) => String(p.config.url).includes(`/tenants/${B}/`))!
    await act(async () => pb.resolve([conv('b1')]))
    fireEvent.click(screen.getByRole('button', { name: 'Expandir ISP Beta' }))
    fireEvent.click(await screen.findByText('Cliente b1'))

    // the tab is now in B acting for the hub, without a reload, at the conversation
    expect(getTenantId()).toBe(B)
    expect(getActingHub()).toBe(H)
    expect(nav).toHaveBeenCalledWith(`/inbox?instancia=${B}&hub=${H}&conversation_id=b1`)
    // A's request in flight was cancelled and its late answer lands nowhere
    expect(pa.config.signal?.aborted).toBe(true)
    await act(async () => pa.resolve([conv('a-late')]))
    expect(queryClient.getQueryData(opsInboxKey(opA))).toBeUndefined()

    // the next requests: a screen request for B gets the hub (tab interceptor); a request for operation A still says member
    autoAnswer = () => []
    sent = []
    await axios.get(`/api/v1/tenants/${B}/inbox/conversations`)
    await axios.get(`/api/v1/tenants/${A}/inbox/conversations`)
    await fetchOperationWaiting(opA)
    expect(sent.map((s) => s.acting)).toEqual([`hub:${H}`, undefined, 'member'])
  })

  it('a stream event refreshes only its own operation, and an event of the old operation after the switch is ignored', async () => {
    stubStreams()
    autoAnswer = () => []
    localStorage.setItem(TENANT_KEY, A)
    const view = renderPanel([opA, opB, opC], { tenantId: A, actingHub: '' })
    await waitFor(() => expect(listCalls(A) + listCalls(B) + listCalls(C)).toBe(3))
    // streams for the other operations only, each with its own acting value; the tab operation is streamed by the InboxWorkspace
    await waitFor(() => expect(streams.length).toBe(2))
    expect(streams.map((s) => [s.url.split('/tenants/')[1].split('/')[0], s.acting])).toEqual([
      [B, `hub:${H}`],
      [C, 'member'],
    ])
    const [sB, sC] = streams
    await act(async () => sB.push({ type: 'message_received', id: 'x' }))
    await waitFor(() => expect(listCalls(B)).toBe(2))
    expect(listCalls(A)).toBe(1)
    expect(listCalls(C)).toBe(1)

    // switch (the route tree remounts) in the same tick a frame of C arrives: the frame is already read but never delivered
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    act(() => {
      sC.push({ type: 'message_received', id: 'late' })
      view.unmount()
    })
    await new Promise((r) => setTimeout(r, 20))
    expect(invalidate.mock.calls.filter((c) => JSON.stringify(c[0]).includes(opC.key))).toEqual([])
    expect(listCalls(C)).toBe(1)
  })

  it('one failing operation shows its own error and the others keep their counts', async () => {
    stubStreams()
    axios.defaults.adapter = (config) => {
      const url = String(config.url)
      if (url.includes(`/tenants/${B}/`)) return Promise.reject(Object.assign(new Error('denied'), { response: { status: 404 }, config }))
      return Promise.resolve({ data: { items: [conv('a1'), conv('a2')], has_more: false }, status: 200, statusText: 'OK', headers: {}, config })
    }
    renderPanel([opA, opB], { tenantId: A, actingHub: '' })
    expect(await screen.findByText('sem acesso')).toBeInTheDocument()
    expect(screen.getByLabelText('2 esperando resposta')).toBeInTheDocument()
  })

  it('an operation whose access is revoked stops showing its cached conversations and re-reads the operations (Codex MEDIUM)', async () => {
    stubStreams()
    let revoked = false
    axios.defaults.adapter = (config) => {
      const url = String(config.url)
      if (url.includes(`/tenants/${B}/`) && revoked) return Promise.reject(Object.assign(new Error('denied'), { response: { status: 403 }, config }))
      const items = url.includes(`/tenants/${B}/`) ? [conv('b-secret')] : [conv('a1')]
      return Promise.resolve({ data: { items, has_more: false }, status: 200, statusText: 'OK', headers: {}, config })
    }
    const invalidate = vi.spyOn(queryClient, 'invalidateQueries')
    renderPanel([opA, opB], { tenantId: A, actingHub: '' })
    fireEvent.click(await screen.findByLabelText('Expandir ISP Beta'))
    expect(await screen.findByText('Cliente b-secret')).toBeInTheDocument()
    revoked = true
    await queryClient.invalidateQueries({ queryKey: opsInboxKey(opB), exact: true })
    expect(await screen.findByText('sem acesso')).toBeInTheDocument()
    expect(screen.queryByText('Cliente b-secret')).not.toBeInTheDocument()
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: [OPS_KEY] }))
  })

  it('an operation that leaves the list is dropped from the cache', async () => {
    stubStreams()
    autoAnswer = () => [conv('c1')]
    const view = renderPanel([opA, opB], { tenantId: A, actingHub: '' })
    await waitFor(() => expect(queryClient.getQueryData(opsInboxKey(opB))).toBeDefined())
    view.rerender(
      <QueryClientProvider client={queryClient}>
        <OperationsPanel operations={[opA]} current={{ tenantId: A, actingHub: '' }} onOpen={vi.fn()} />
      </QueryClientProvider>,
    )
    await waitFor(() => expect(queryClient.getQueryData(opsInboxKey(opB))).toBeUndefined())
    expect(localStorage.getItem(ACTING_KEY)).toBeNull()
  })
})

// W5/W6: the server's counts, the limited operations (instances reached through the Hub without the full context) and the collapsible panel.
describe('W5/W6 — server counts, limited operations, collapsible panel', () => {
  const opLimited: WorkspaceOperation = { key: `h:${H}:${C}`, tenant_id: C, tenant_name: 'ISP Gama', acting: `hub:${H}`, hub_id: H, hub_name: 'K3G Hub', limited: true, waiting: 4 }

  it('a limited operation is never the tab operation, never streamed, opens without naming its hub and only changes the in-app location', () => {
    expect(isCurrentOperation(opLimited, C, H)).toBe(false)
    expect(liveOperations([opA, opLimited], A, '').map((o) => o.key)).toEqual([])
    expect(operationUrl(opLimited)).toBe(`/inbox?instancia=${C}`)
    const same = vi.fn()
    openOperation(opLimited, undefined, { tenantId: A, actingHub: '' }, same)
    expect(same).toHaveBeenCalledWith(`/inbox?instancia=${C}`)
    expect(localStorage.getItem(ACTING_KEY)).toBeNull()
  })

  it('shows the server count where it gave one (a member operation keeps its own list length) and never lists a limited operation', async () => {
    stubStreams()
    autoAnswer = () => [conv('a1'), conv('a2')]
    renderPanel([opA, { ...opB, waiting: 7 }, opLimited], { tenantId: A, actingHub: '' })
    expect(await screen.findByLabelText('7 esperando resposta')).toBeInTheDocument() // B: the server's number, not its list of 2
    expect(await screen.findByLabelText('2 esperando resposta')).toBeInTheDocument() // A (member): its list
    expect(screen.getByLabelText('4 esperando resposta')).toBeInTheDocument() // the limited operation: the server's number
    fireEvent.click(screen.getByLabelText('Expandir ISP Gama'))
    expect(screen.getByText(/conversas e resposta por texto/)).toBeInTheDocument()
    expect(listCalls(C)).toBe(0)
    expect(streams.some((s) => s.url.includes(`/tenants/${C}/`))).toBe(false)
  })

  it('folds to a narrow strip that keeps the total, and the choice is remembered for the browser tab', async () => {
    stubStreams()
    sessionStorage.clear()
    autoAnswer = () => []
    const view = renderPanel([opA, { ...opB, waiting: 3 }, opLimited], { tenantId: A, actingHub: '' })
    fireEvent.click(screen.getByRole('button', { name: 'Recolher o painel de operações' }))
    expect(screen.queryByText('Operações')).toBeNull()
    expect(await screen.findByLabelText('7 esperando resposta')).toBeInTheDocument()
    expect(sessionStorage.getItem('omnira.ops.panel.collapsed')).toBe('1')
    view.unmount()
    renderPanel([opA], { tenantId: A, actingHub: '' })
    fireEvent.click(screen.getByRole('button', { name: 'Expandir o painel de operações' }))
    expect(screen.getByText('Operações')).toBeInTheDocument()
    expect(sessionStorage.getItem('omnira.ops.panel.collapsed')).toBe('0')
  })
})
