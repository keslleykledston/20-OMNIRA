import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import HubInboxPage from '../pages/HubInboxPage'
import { renderAtWithClient, setSession, TENANT } from './testUtils'
import { clearActing } from '../lib/acting'
import type { HubInboxItem, HubItemDetail } from '../lib/hub'

// The Hub's inbox shows the SAME Copilot panel (Contexto | Chamados | Copiloto) for the opened item's company, and only when: both browser opt-ins are on, the server says the grant
// holds copilot.use for that company, and the server admits the conversation (copilot/status answers 200). Anything else keeps the details pane as it was (reversal by flags).
vi.mock('axios')

const H1 = { id: 'hub-1', name: 'K3G Service Desk', role: 'hub_agent' }
const COMPANY = 'inst-one' // NOT the session's tenant
const BASE_KEYS = ['conversation.read', 'ticket.read']
const WITH_COPILOT = [...BASE_KEYS, 'copilot.use']

const item = (id: string, over: Partial<HubInboxItem> = {}): HubInboxItem => ({
  id, tenant_id: COMPANY, tenant_name: 'Instância Um', conversation_id: 'conv-' + id, customer_name: 'Cliente ' + id, channel: 'whatsapp', status: 'open', priority: 'normal', unread_count: 0, assignment: 'none', last_activity_at: new Date().toISOString(), ...over,
})
let keys: string[] | undefined
const detail = (it: HubInboxItem): HubItemDetail => ({
  item: it,
  tenant: { id: it.tenant_id, name: it.tenant_name },
  access: { source: 'hub', hub_id: H1.id, can_reply: true, ...(keys ? { keys } : {}) },
  conversation: { id: it.conversation_id, status: it.status, created_at: '2026-10-01T10:00:00Z', assignment: 'none' },
  messages: [{ id: 'm1', direction: 'inbound', message_type: 'text', body: 'Sem internet desde ontem', status: 'received', created_at: '2026-10-01T10:00:00Z' }],
})

let items: HubInboxItem[] = []
let statusAnswer: 'ok' | number = 'ok'
let convExtra: Record<string, unknown> = {}

function serve() {
  vi.mocked(axios.get).mockImplementation(async (url: string, config?: any) => {
    const u = String(url)
    if (u.endsWith('/hubs')) return { data: { items: [H1] } }
    let m = u.match(/\/hubs\/([^/]+)\/inbox\/([^/]+)$/)
    if (m) {
      const it = items.find((i) => i.id === m![2])
      return it ? { data: detail(it) } : Promise.reject({ response: { status: 404 } })
    }
    if (u.match(/\/hubs\/([^/]+)\/inbox$/)) {
      return { data: { items, has_more: false, count: items.length, limit: 30, companies: [{ id: COMPANY, name: 'Instância Um', full_context: false }] } }
    }
    if (u.endsWith('/copilot/status')) return statusAnswer === 'ok' ? { data: { state: 'ok', modalities: ['text'], video_on_demand: false } } : Promise.reject({ response: { status: statusAnswer, data: {} } })
    if (u.endsWith('/copilot/session')) return { data: { session_id: 's-1', company_id: '', messages: [], proposals: [] } }
    if (new RegExp(`/tenants/${COMPANY}/inbox/conversations/conv-[a-z]+$`).test(u)) return { data: { contact_name: 'Matheus', status: 'open', contact_id: 'ct-1', ...convExtra } }
    if (u.endsWith('/context-view')) return { data: { analysis_state: 'none', summary: '', stale: false, topics: [], pending_actions: [], suggestions: [] } }
    if (u.endsWith('/crm/tickets')) return { data: { state: 'ok', company: { id: 'x', name: 'E' }, items: [], page: 1, page_size: 20, has_more: false, total: 0, q_scope: 'page', fetched_at: '', stale: false } }
    if (u.endsWith('/tenants')) return { data: [] }
    return Promise.reject({ response: { status: 404 } })
  })
}
const calls = () => vi.mocked(axios.get).mock.calls.map((c) => String(c[0]))
const statusCalls = () => vi.mocked(axios.get).mock.calls.filter((c) => String(c[0]).endsWith('/copilot/status'))

function flags(on: { panel?: boolean; delegated?: boolean }) {
  if (on.panel) localStorage.setItem('omnira.copilot.panel', '1')
  if (on.delegated) localStorage.setItem('omnira.copilot.delegated', '1')
}
async function open() {
  const user = userEvent.setup()
  const view = renderAtWithClient(<HubInboxPage hubId={H1.id} onlyCompany={COMPANY} />)
  await user.click((await screen.findByText('Cliente a')).closest('button')!)
  await screen.findByText('Sem internet desde ontem')
  return { user, ...view, qc: view.queryClient }
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  sessionStorage.clear()
  clearActing()
  setSession()
  items = [item('a'), item('b')]
  keys = WITH_COPILOT
  statusAnswer = 'ok'
  convExtra = {}
  serve()
})
afterEach(() => {
  delete (window as any).matchMedia
})

describe('Hub inbox — the Copilot panel in the details of the opened item', () => {
  it('with both opt-ins, the key and the server\'s admission: the three tabs, working on the ITEM\'s company through the Hub', async () => {
    flags({ panel: true, delegated: true })
    await open()
    const tabs = await screen.findByRole('tablist', { name: 'OMNIRA Copilot' })
    expect(within(tabs).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Contexto', 'Chamados', 'Copiloto'])
    // the pane's own sections live inside Contexto, one glance away (not a third variation of the pane)
    expect(await screen.findByText('Linha do tempo')).toBeInTheDocument()
    expect(screen.getByRole('complementary', { name: 'Detalhes do atendimento' })).toBeInTheDocument()
    // the admission asked the item's company (never the session's tenant), naming the Hub
    const [url, cfg] = statusCalls()[0]!
    expect(String(url)).toContain(`/tenants/${COMPANY}/conversations/conv-a/copilot/status`)
    expect(String(url)).not.toContain(TENANT)
    expect((cfg as any).headers['X-Omnira-Acting-As']).toBe('hub:hub-1')
    // and the panel itself (conversation, session, tickets) stays on that company too
    await waitFor(() => expect(calls().some((u) => u.endsWith('/copilot/session'))).toBe(true))
    await userEvent.click(screen.getByRole('tab', { name: 'Chamados' }))
    await waitFor(() => expect(calls().some((u) => u.endsWith('/crm/tickets'))).toBe(true))
    for (const u of calls().filter((c) => /\/(copilot\/|crm\/tickets|context-view)/.test(c))) expect(u).toContain(`/tenants/${COMPANY}/`)
    expect(calls().some((u) => u.includes(`/tenants/${TENANT}/`))).toBe(false)
  })

  it('without the browser opt-ins the pane is exactly the old one and the server is never asked about the Copilot', async () => {
    for (const f of [{}, { panel: true }, { delegated: true }]) {
      vi.mocked(axios.get).mockClear()
      localStorage.clear(); setSession(); sessionStorage.clear()
      flags(f)
      const view = (await open()).unmount
      expect(await screen.findByRole('complementary', { name: 'Detalhes do atendimento' })).toBeInTheDocument()
      expect(screen.queryByRole('tablist', { name: 'OMNIRA Copilot' })).not.toBeInTheDocument()
      expect(statusCalls()).toHaveLength(0)
      view()
    }
  })

  it('the tab exists only when the server said the grant holds copilot.use', async () => {
    flags({ panel: true, delegated: true })
    keys = BASE_KEYS
    await open()
    expect(await screen.findByRole('complementary', { name: 'Detalhes do atendimento' })).toBeInTheDocument()
    expect(screen.queryByRole('tablist', { name: 'OMNIRA Copilot' })).not.toBeInTheDocument()
    expect(statusCalls()).toHaveLength(0) // no key: nothing is even asked
  })

  it('an old server that does not send the keys keeps the old pane', async () => {
    flags({ panel: true, delegated: true })
    keys = undefined
    await open()
    expect(await screen.findByRole('complementary', { name: 'Detalhes do atendimento' })).toBeInTheDocument()
    expect(screen.queryByRole('tablist', { name: 'OMNIRA Copilot' })).not.toBeInTheDocument()
  })

  it.each([403, 404, 503])('the tab does not appear when the server does not admit the conversation (status %i): the old pane stays, no raw error', async (code) => {
    flags({ panel: true, delegated: true })
    statusAnswer = code
    await open()
    await waitFor(() => expect(statusCalls().length).toBeGreaterThan(0))
    expect(await screen.findByRole('complementary', { name: 'Detalhes do atendimento' })).toBeInTheDocument()
    expect(screen.queryByRole('tablist', { name: 'OMNIRA Copilot' })).not.toBeInTheDocument()
    expect(screen.queryByText(/Request failed|not_found/)).not.toBeInTheDocument()
  })

  it('a revoked key while the panel is open closes it (old pane back) and what it loaded for that company is dropped', async () => {
    flags({ panel: true, delegated: true })
    const { qc } = await open()
    await screen.findByRole('tablist', { name: 'OMNIRA Copilot' })
    await waitFor(() => expect(qc.getQueryCache().findAll({ queryKey: ['copilot-conversation'] }).length).toBeGreaterThan(0))
    keys = BASE_KEYS // the Hub admin revoked copilot.use: the next read of the item says so
    await qc.invalidateQueries({ queryKey: ['hub-item'] })
    await waitFor(() => expect(screen.queryByRole('tablist', { name: 'OMNIRA Copilot' })).not.toBeInTheDocument())
    expect(screen.getByRole('complementary', { name: 'Detalhes do atendimento' })).toBeInTheDocument()
    await waitFor(() => expect(qc.getQueryCache().findAll({ queryKey: ['copilot-conversation'] })).toHaveLength(0))
    expect(qc.getQueryCache().findAll({ queryKey: ['crm-company-tickets'] })).toHaveLength(0)
  })

  it('a server that stops admitting the Copilot (switch turned off) closes it at the next look', async () => {
    flags({ panel: true, delegated: true })
    const { qc } = await open()
    await screen.findByRole('tablist', { name: 'OMNIRA Copilot' })
    statusAnswer = 404
    await qc.invalidateQueries({ queryKey: ['hub-copilot-admission'] })
    await waitFor(() => expect(screen.queryByRole('tablist', { name: 'OMNIRA Copilot' })).not.toBeInTheDocument())
  })

  it('opening another item starts a clean panel: its own admission, session and caches, nothing typed carries over', async () => {
    flags({ panel: true, delegated: true })
    const { user } = await open()
    const box = (await screen.findByLabelText('Assistência privada — não vai ao WhatsApp')) as HTMLTextAreaElement
    await user.type(box, 'algo digitado no item a')
    await user.click(screen.getByText('Cliente b').closest('button')!)
    await waitFor(() => expect(statusCalls().some((c) => String(c[0]).includes('/conversations/conv-b/copilot/status'))).toBe(true))
    await waitFor(() => expect((screen.getByLabelText('Assistência privada — não vai ao WhatsApp') as HTMLTextAreaElement).value).toBe(''))
    const sessions = calls().filter((u) => u.endsWith('/copilot/session'))
    expect(sessions.some((u) => u.includes('/conversations/conv-b/'))).toBe(true)
  })

  it('a group conversation of the company keeps the group\'s own context in the panel header', async () => {
    flags({ panel: true, delegated: true })
    convExtra = { conversation_kind: 'group', group_name: 'Condomínio Sol - Suporte', group_account_name: 'Condomínio Sol Ltda' }
    keys = [...WITH_COPILOT, 'group.read']
    await open()
    expect(await screen.findByText(/Condomínio Sol - Suporte · Condomínio Sol Ltda/)).toBeInTheDocument()
  })

  it('under 1440px the same panel opens in the drawer, titled OMNIRA Copilot', async () => {
    flags({ panel: true, delegated: true })
    ;(window as any).matchMedia = (q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} })
    const { user } = await open()
    await user.click(await screen.findByRole('button', { name: /detalhes/i }))
    const dialog = await screen.findByRole('dialog', { name: 'OMNIRA Copilot' })
    expect(await within(dialog).findByRole('tablist', { name: 'OMNIRA Copilot' })).toBeInTheDocument()
  })
})
