import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import HubInboxPage from '../HubInboxPage'
import { renderAt, setSession } from '../../__tests__/testUtils'
import type { HubInboxItem, HubItemDetail } from '../../lib/hub'

// Group operations F8-UI (UNIT/MOCK VERIFIED): the Hub row and item follow views_enabled, capabilities, unread and pending counts the server sends. Mocked axios only.
vi.mock('axios')
vi.mock('../../hooks/useHubEvents', () => ({ useHubEvents: () => undefined }))

const ONLY = 'inst-one'
const H1 = { id: 'hub-1', name: 'K3G Service Desk', role: 'hub_agent' }
const NO_SESSION = { can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: true, erp_enabled: true }
const WITH_SESSION = { can_claim: true, can_transfer: true, can_finalize: true, session_lifecycle: true, can_triage: false, erp_enabled: true }
const item = (id: string, over: Partial<HubInboxItem> = {}): HubInboxItem => ({
  id, tenant_id: ONLY, tenant_name: 'Instância Um', conversation_id: 'conv-' + id, customer_name: 'Cliente ' + id, channel: 'whatsapp', status: 'open', priority: 'normal',
  unread_count: 0, last_activity_at: new Date().toISOString(), ...over,
})
const detail = (it: HubInboxItem, assignment: 'none' | 'me', group = false): HubItemDetail => ({
  item: it, tenant: { id: it.tenant_id, name: it.tenant_name }, access: { source: 'hub', can_reply: true, can_finalize: true },
  conversation: { id: it.conversation_id, status: 'open', created_at: new Date().toISOString(), assignment, group },
  messages: [{ id: 'm1', direction: 'inbound', message_type: 'text', body: 'Oi pessoal', status: 'received', created_at: new Date().toISOString() }],
})

let rows: HubInboxItem[] = []
let viewsEnabled: Record<string, boolean> | undefined
let detailOf: Record<string, HubItemDetail> = {}
function serve() {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/hubs')) return { data: { items: [H1] } }
    const m = url.match(/\/hubs\/([^/]+)\/inbox\/([^/]+)$/)
    if (m) return detailOf[m[2]] ? { data: detailOf[m[2]] } : Promise.reject({ response: { status: 404 } })
    if (/\/hubs\/[^/]+\/inbox$/.test(url)) return { data: { items: rows, has_more: false, count: rows.length, limit: 30, ...(viewsEnabled ? { views_enabled: viewsEnabled } : {}) } }
    if (url.endsWith('/tenants')) return { data: [] }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  sessionStorage.clear()
  setSession()
  rows = []
  viewsEnabled = undefined
  detailOf = {}
})

async function openRow(name: string) {
  serve()
  const user = userEvent.setup()
  renderAt(<HubInboxPage hubId={H1.id} onlyCompany={ONLY} />)
  await user.click((await screen.findByText(name)).closest('button')!)
  await screen.findByText('Oi pessoal')
}

describe('Hub: linhas com não lidas e pendências', () => {
  it('with views_enabled for the row\'s company shows the caller\'s unread ("20+" when capped) and the pending marker', async () => {
    rows = [item('a', { unread_count: 20, unread_capped: true, open_reply_obligations: 4 }), item('b', { unread_count: 2, open_reply_obligations: 99 }), item('c', { unread_count: 0, open_reply_obligations: 0 })]
    viewsEnabled = { [ONLY]: true }
    serve()
    renderAt(<HubInboxPage hubId={H1.id} onlyCompany={ONLY} />)
    const list = await screen.findByRole('list', { name: 'Conversas do Hub' })
    expect(within(list).getByLabelText('Mais de 20 mensagens não lidas')).toHaveTextContent('20+')
    expect(within(list).getByLabelText('2 mensagens não lidas')).toHaveTextContent('2')
    expect(within(list).getByLabelText('4 respostas pendentes')).toBeInTheDocument()
    expect(within(list).getByLabelText('99+ respostas pendentes')).toHaveTextContent('99+')
    expect(within(list).queryByLabelText(/sem resposta/)).toBeNull()
    expect(within(list).getAllByLabelText(/respostas? pendentes?/)).toHaveLength(2) // zero: nothing
  })

  it('without views_enabled (older server or company off) the row is what it was', async () => {
    rows = [item('a', { unread_count: 3 })]
    serve()
    renderAt(<HubInboxPage hubId={H1.id} onlyCompany={ONLY} />)
    const list = await screen.findByRole('list', { name: 'Conversas do Hub' })
    expect(within(list).getByLabelText('3 sem resposta')).toBeInTheDocument()
    expect(within(list).queryByLabelText(/não lidas/)).toBeNull()
  })

  it('views_enabled false for the company keeps the projection\'s old label', async () => {
    rows = [item('a', { unread_count: 5 })]
    viewsEnabled = { [ONLY]: false }
    serve()
    renderAt(<HubInboxPage hubId={H1.id} onlyCompany={ONLY} />)
    expect(await screen.findByLabelText('5 sem resposta')).toBeInTheDocument()
  })
})

describe('Hub: ações de sessão seguem as capabilities do item', () => {
  it('a group with the lifecycle policy on: no Assumir, no Finalizar, no Transferir', async () => {
    const a = item('a', { capabilities: NO_SESSION })
    rows = [a]
    detailOf = { a: detail(a, 'me', true) }
    await openRow('Cliente a')
    expect(screen.queryByRole('button', { name: 'Finalizar atendimento' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Transferir conversa' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Assumir' })).toBeNull()
  })

  it('capabilities that deny claim hide "Assumir" and say so instead', async () => {
    const a = item('a', { capabilities: NO_SESSION })
    rows = [a]
    detailOf = { a: detail(a, 'none', false) }
    await openRow('Cliente a')
    expect(screen.queryByRole('button', { name: 'Assumir' })).toBeNull()
    expect(screen.getByText('Esta conversa não é assumida por atendente.')).toBeInTheDocument()
  })

  it('capabilities all true keep every action', async () => {
    const a = item('a', { capabilities: WITH_SESSION })
    rows = [a]
    detailOf = { a: detail(a, 'me') }
    await openRow('Cliente a')
    expect(screen.getByRole('button', { name: 'Finalizar atendimento' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Transferir conversa' })).toBeInTheDocument()
  })

  it('capabilities absent: the previous behaviour (assume, finalize, transfer)', async () => {
    const a = item('a')
    const b = item('b')
    rows = [a, b]
    detailOf = { a: detail(a, 'me'), b: detail(b, 'none') }
    await openRow('Cliente a')
    expect(screen.getByRole('button', { name: 'Finalizar atendimento' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Transferir conversa' })).toBeInTheDocument()
    await userEvent.setup().click(screen.getByText('Cliente b').closest('button')!)
    expect(await screen.findByRole('button', { name: 'Assumir' })).toBeInTheDocument()
  })
})
