import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import axios from 'axios'
import CopilotPanel from '../components/copilot/CopilotPanel'
import { copilotAPI } from '../lib/copilot'
import { crmTicketsAPI } from '../lib/crmTickets'
import { contextViewAPI } from '../lib/contextView'
import { setSession, TENANT } from './testUtils'
import { clearActing, setActing } from '../lib/acting'

// The Copilot panel for a Hub's attendance: the instance and the Hub are NAMED by the caller (the session's own tenant is another company). Every request carries both,
// every cache is keyed by both, and nothing that arrives late is shown for another attendance, company or operation.
vi.mock('axios')
vi.mock('../components/inbox/ContextPane', () => ({ default: () => <div>Detalhes do membro</div> }))
vi.mock('../components/inbox/DelegatedContextPane', () => ({ default: () => <div>Cartão delegado</div> }))
vi.mock('../components/service/ServiceSessionPanel', () => ({ default: (p: { hub?: { tenantId: string } }) => <div>Protocolo de {p.hub?.tenantId ?? 'sessão'}</div> }))

const HUB = 'hub-1'
const CO_A = 'company-a'
const CO_B = 'company-b'
const ACTING = { 'X-Omnira-Acting-As': `hub:${HUB}` }
const KEYS = ['conversation.read', 'service.read', 'ticket.read', 'copilot.use']
const canOf = (keys: string[]) => (k: string) => keys.includes(k)
const answerOf = (text: string) => ({ id: `a-${text}`, role: 'assistant', text, created_at: '2026-01-01T00:00:00Z', sources: [], uncertainty: 'none' })
const ticketList = { state: 'ok', company: { id: 'x', name: 'Empresa' }, items: [], page: 1, page_size: 20, has_more: false, total: 0, q_scope: 'page', fetched_at: '', stale: false }

type Reply = (url: string) => unknown
let sessions: Record<string, { messages?: unknown[] }> = {}
let statusReply: (url: string) => { status: number; code?: string } | undefined = () => undefined

function serve(overrides: Record<string, Reply> = {}) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    const u = String(url)
    for (const [suffix, fn] of Object.entries(overrides)) if (u.endsWith(suffix)) return { data: fn(u) }
    const company = (u.match(/\/tenants\/([^/]+)\//) ?? [])[1] ?? ''
    if (u.includes('/inbox/conversations/') && !u.includes('/context-view') && !u.includes('/topics')) return { data: { contact_name: `Contato de ${company}`, status: 'open' } }
    if (u.endsWith('/service-session')) return Promise.reject({ response: { status: 404 } })
    if (u.endsWith('/context-view')) return { data: { analysis_state: 'none', summary: '', stale: false, topics: [], pending_actions: [], suggestions: [] } }
    if (u.endsWith('/copilot/status')) {
      const refused = statusReply(u)
      if (refused) return Promise.reject({ response: { status: refused.status, data: { code: refused.code } } })
      return { data: { state: 'ok', modalities: ['text'], video_on_demand: false } }
    }
    if (u.endsWith('/copilot/session')) return { data: { session_id: `s-${company}`, company_id: '', messages: sessions[company]?.messages ?? [], proposals: [] } }
    if (u.endsWith('/crm/tickets')) return { data: ticketList }
    return Promise.reject({ response: { status: 404, data: { code: 'not_found' } } })
  })
}
const getUrls = () => vi.mocked(axios.get).mock.calls.map((c) => String(c[0]))
const configOf = (suffix: string) => vi.mocked(axios.get).mock.calls.find((c) => String(c[0]).endsWith(suffix))?.[1] as { headers: Record<string, string> } | undefined

const client = () => new QueryClient({ defaultOptions: { queries: { retry: false } } })
type PanelProps = Partial<React.ComponentProps<typeof CopilotPanel>>
const panel = (p: PanelProps = {}) => (
  <CopilotPanel conversationId="c1" draftKey="hub:company-a:c1" target={{ hubId: HUB, tenantId: CO_A }} can={canOf(KEYS)} {...p} />
)
function mount(p: PanelProps = {}) {
  const qc = client()
  const wrap = (props: PanelProps) => <QueryClientProvider client={qc}>{panel(props)}</QueryClientProvider>
  const view = render(wrap(p))
  return { ...view, qc, rerenderWith: (next: PanelProps) => view.rerender(wrap(next)) }
}
const ask = (text: string) => {
  fireEvent.click(screen.getByRole('tab', { name: 'Copiloto' }))
  fireEvent.change(screen.getByLabelText('Assistência privada — não vai ao WhatsApp'), { target: { value: text } })
  fireEvent.click(screen.getByRole('button', { name: 'Perguntar ao Copiloto' }))
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
  sessions = {}
  statusReply = () => undefined
  serve()
  vi.mocked(axios.post).mockImplementation(async (url: string) => ({ data: String(url).endsWith('/copilot/messages') ? { message: answerOf('resposta'), proposals: [], state: 'ok' } : {} }))
})

describe('copilotAPI / crmTicketsAPI / contextViewAPI with a delegated target', () => {
  const target = { hubId: HUB, tenantId: CO_A }
  it('names the target company in the URL and the Hub in the acting header, never the session tenant', async () => {
    vi.mocked(axios.get).mockResolvedValue({ data: {} })
    vi.mocked(axios.post).mockResolvedValue({ data: { proposal: {} } })
    vi.mocked(axios.delete).mockResolvedValue({ data: {} })
    await copilotAPI.status('c1', target)
    await copilotAPI.session('c1', 'co-1', target)
    await copilotAPI.send('c1', { text: 'oi', client_request_id: 'r-12345678' }, target)
    await copilotAPI.edit('c1', 'p1', {}, 'co-1', target)
    await copilotAPI.confirm('c1', 'p1', 'h', 'r-12345678', 'co-1', target)
    await copilotAPI.cancel('c1', 'p1', 'co-1', target)
    await copilotAPI.clearSession('c1', target)
    await crmTicketsAPI.list('c1', { page: 1 }, target)
    await crmTicketsAPI.detail('c1', '77', 'co-1', target)
    await crmTicketsAPI.link('c1', '77', 'r-12345678', target)
    await contextViewAPI.get('c1', target)
    await contextViewAPI.refresh('c1', target)
    const all = [...vi.mocked(axios.get).mock.calls, ...vi.mocked(axios.post).mock.calls, ...vi.mocked(axios.delete).mock.calls]
    expect(all).toHaveLength(12)
    for (const call of all) {
      expect(String(call[0])).toContain(`/tenants/${CO_A}/`)
      expect(String(call[0])).not.toContain(TENANT)
      const cfg = (call.length === 3 && 'headers' in (call[2] as object) ? call[2] : call[1]) as { headers: Record<string, string> }
      expect(cfg.headers['X-Omnira-Acting-As']).toBe(`hub:${HUB}`)
    }
  })

  it('without a target nothing changes: the session tenant and no acting header of its own', async () => {
    vi.mocked(axios.get).mockResolvedValue({ data: {} })
    await copilotAPI.status('c1')
    await crmTicketsAPI.list('c1', {})
    await contextViewAPI.get('c1')
    for (const call of vi.mocked(axios.get).mock.calls) {
      expect(String(call[0])).toContain(`/tenants/${TENANT}/`)
      expect((call[1] as { headers: Record<string, string> }).headers['X-Omnira-Acting-As']).toBeUndefined()
    }
  })
})

describe('CopilotPanel for a Hub item', () => {
  it('asks the item\'s company through the Hub for everything, and never the session\'s own /me/access', async () => {
    mount()
    await screen.findAllByText(/Contato de company-a/)
    expect(screen.getByText('Operação: delegada pelo Hub')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: 'Chamados' }))
    await waitFor(() => expect(getUrls().some((u) => u.endsWith('/crm/tickets'))).toBe(true))
    ask('O que o cliente pede?')
    await waitFor(() => expect(vi.mocked(axios.post)).toHaveBeenCalled())
    const urls = [...getUrls(), ...vi.mocked(axios.post).mock.calls.map((c) => String(c[0]))]
    expect(urls.some((u) => u.endsWith('/copilot/status'))).toBe(true)
    expect(urls.some((u) => u.endsWith('/copilot/session'))).toBe(true)
    expect(urls.some((u) => u.endsWith('/copilot/messages'))).toBe(true)
    for (const u of urls) {
      expect(u).toContain(`/tenants/${CO_A}/`)
      expect(u).not.toContain(TENANT)
    }
    expect(urls.some((u) => u.endsWith('/me/access'))).toBe(false)
    for (const suffix of ['/copilot/status', '/copilot/session', '/crm/tickets', '/context-view']) expect(configOf(suffix)?.headers).toMatchObject(ACTING)
    expect((vi.mocked(axios.post).mock.calls.find((c) => String(c[0]).endsWith('/copilot/messages'))![2] as { headers: Record<string, string> }).headers).toMatchObject(ACTING)
    // the topics routes are the member's own (not delegable): a Hub context never asks for them
    expect(urls.some((u) => u.endsWith('/topics'))).toBe(false)
  })

  it('shows the "Detalhes" the caller gives (the Hub item\'s own sections), open, and not the member\'s pane', async () => {
    mount({ renderDetails: () => <div>Seções do item do Hub</div>, detailsOpen: true })
    expect(await screen.findByText('Seções do item do Hub')).toBeInTheDocument()
    expect(screen.queryByText('Detalhes do membro')).not.toBeInTheDocument()
  })

  it('the Chamados tab follows ticket.read OR ticket.create of the grant, and asks nothing without either', async () => {
    const view = mount({ can: canOf(['conversation.read', 'ticket.create']) })
    await screen.findAllByText(/Contato de company-a/)
    fireEvent.click(screen.getByRole('tab', { name: 'Chamados' }))
    expect(await screen.findByText('Nenhum chamado ligado a este atendimento')).toBeInTheDocument()
    view.unmount()
    vi.mocked(axios.get).mockClear()
    mount({ can: canOf(['conversation.read']) })
    await screen.findAllByText(/Contato de company-a/)
    fireEvent.click(screen.getByRole('tab', { name: 'Chamados' }))
    expect(await screen.findByText('Sem autorização para consultar chamados.')).toBeInTheDocument()
    expect(getUrls().some((u) => u.endsWith('/crm/tickets'))).toBe(false)
  })

  it('asks no company data the grant does not hold (no conversation.read: no conversation, no summary)', async () => {
    mount({ can: canOf(['copilot.use']) })
    await waitFor(() => expect(getUrls().some((u) => u.endsWith('/copilot/status'))).toBe(true))
    expect(getUrls().some((u) => u.includes('/inbox/conversations/'))).toBe(false)
    expect(getUrls().some((u) => u.endsWith('/context-view'))).toBe(false)
    expect(getUrls().some((u) => u.endsWith('/service-session'))).toBe(false)
  })

  it('says "sem permissão" when the server refuses the key, and "desabilitado" when the delegated switch is off — never a raw error', async () => {
    statusReply = () => ({ status: 403 })
    const first = mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    expect(await screen.findByText('Você não tem autorização para usar o Copiloto.')).toBeInTheDocument()
    first.unmount()
    statusReply = () => ({ status: 404 }) // DelegationGate: the same answer an unmarked route gives
    mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    expect(await screen.findByText('Assistência de IA desabilitada para esta operação.')).toBeInTheDocument()
    expect(screen.queryByText(/404|not_found|Request failed/)).not.toBeInTheDocument()
    // the rest of the panel keeps working
    fireEvent.click(screen.getByRole('tab', { name: 'Contexto' }))
    expect(await screen.findByText('Resumo operacional')).toBeInTheDocument()
  })

  it('a group conversation uses the group\'s own context (name, kind, company of the group)', async () => {
    serve({ '/inbox/conversations/c1': () => ({ conversation_kind: 'group', group_name: 'Condomínio Sol - Suporte', group_account_name: 'Condomínio Sol Ltda', status: 'open' }) })
    mount()
    expect(await screen.findByText(/Condomínio Sol - Suporte · Condomínio Sol Ltda/)).toBeInTheDocument()
    expect(screen.getByText('Grupo')).toBeInTheDocument()
  })
})

describe('CopilotPanel inside an instance entered as a Hub agent (no target prop: the whole tab acts for the Hub)', () => {
  afterEach(() => clearActing())
  it('shows the delegated card in Detalhes (not the member\'s pane), asks no member-only route, and keys its caches by the Hub', async () => {
    setActing(HUB, 'Instância A')
    const qc = client()
    render(<QueryClientProvider client={qc}><CopilotPanel conversationId="c1" draftKey="k" can={canOf(KEYS)} /></QueryClientProvider>)
    await screen.findAllByText(new RegExp(`Contato de ${TENANT}`))
    fireEvent.click(screen.getByRole('button', { name: /Detalhes/ }))
    expect(await screen.findByText('Cartão delegado')).toBeInTheDocument()
    expect(screen.queryByText('Detalhes do membro')).not.toBeInTheDocument()
    expect(getUrls().some((u) => u.endsWith('/topics'))).toBe(false)
    expect(qc.getQueryData(['copilot-conversation', TENANT, 'c1', HUB])).toBeTruthy()
    expect(qc.getQueryData(['copilot-conversation', TENANT, 'c1'])).toBeUndefined() // never shared with the member operation of the same instance
  })
  it('a member (not acting) keeps the member keys, pane and topics exactly as before', async () => {
    const qc = client()
    render(<QueryClientProvider client={qc}><CopilotPanel conversationId="c1" draftKey="k" can={canOf(KEYS)} /></QueryClientProvider>)
    await screen.findAllByText(new RegExp(`Contato de ${TENANT}`))
    fireEvent.click(screen.getByRole('button', { name: /Detalhes/ }))
    expect(await screen.findByText('Detalhes do membro')).toBeInTheDocument()
    expect(getUrls().some((u) => u.endsWith('/topics'))).toBe(true)
    expect(qc.getQueryData(['copilot-conversation', TENANT, 'c1'])).toBeTruthy()
  })
})

describe('CopilotPanel — nothing crosses attendances, companies or operations', () => {
  it('discards an answer that arrives after another ITEM of the same company was opened, and clears the sending state and the typed draft', async () => {
    let resolveSend!: (v: unknown) => void
    vi.mocked(axios.post).mockImplementation((url: string) => (String(url).endsWith('/copilot/messages') ? new Promise((r) => { resolveSend = r }) : Promise.resolve({ data: {} })))
    const view = mount()
    await screen.findAllByText(/Contato de company-a/)
    ask('Pergunta do item 1')
    expect(await screen.findByText('Consultando fontes autorizadas…')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Assistência privada — não vai ao WhatsApp'), { target: { value: 'rascunho do item 1' } })
    view.rerenderWith({ conversationId: 'c2' })
    resolveSend({ data: { message: answerOf('RESPOSTA DO ITEM 1'), proposals: [{ id: 'p-leak', kind: 'new_ticket', state: 'proposed', summary: 'PROPOSTA DO ITEM 1', payload: {}, payload_hash: 'hash-leak-1234', expires_at: '' }], state: 'ok' } })
    await waitFor(() => expect(screen.queryByText('Consultando fontes autorizadas…')).not.toBeInTheDocument())
    expect(screen.queryByText('RESPOSTA DO ITEM 1')).not.toBeInTheDocument()
    expect(screen.queryByText('PROPOSTA DO ITEM 1')).not.toBeInTheDocument()
    expect((screen.getByLabelText('Assistência privada — não vai ao WhatsApp') as HTMLTextAreaElement).value).toBe('')
    expect(screen.getByRole('button', { name: 'Perguntar ao Copiloto' })).toBeDisabled() // nothing typed yet: a clean state, not a stuck "sending"
  })

  it('discards an answer that arrives after the OPERATION changed (same conversation id, another company), and the next question goes to the new company only', async () => {
    let resolveSend!: (v: unknown) => void
    vi.mocked(axios.post).mockImplementation((url: string) => (String(url).endsWith('/copilot/messages') ? new Promise((r) => { resolveSend = r }) : Promise.resolve({ data: {} })))
    const view = mount()
    await screen.findAllByText(/Contato de company-a/)
    ask('Pergunta para A')
    await screen.findByText('Consultando fontes autorizadas…')
    view.rerenderWith({ target: { hubId: HUB, tenantId: CO_B } })
    await screen.findAllByText(/Contato de company-b/)
    resolveSend({ data: { message: answerOf('RESPOSTA DA EMPRESA A'), proposals: [], state: 'ok' } })
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByText('RESPOSTA DA EMPRESA A')).not.toBeInTheDocument()
    vi.mocked(axios.post).mockImplementation(async () => ({ data: { message: answerOf('RESPOSTA DA EMPRESA B'), proposals: [], state: 'ok' } }))
    await waitFor(() => expect(screen.getByRole('tab', { name: 'Copiloto' })).toBeInTheDocument())
    ask('Pergunta para B')
    expect(await screen.findByText('RESPOSTA DA EMPRESA B')).toBeInTheDocument()
    const sends = vi.mocked(axios.post).mock.calls.filter((c) => String(c[0]).endsWith('/copilot/messages')).map((c) => String(c[0]))
    expect(sends[0]).toContain(`/tenants/${CO_A}/`)
    expect(sends[1]).toContain(`/tenants/${CO_B}/`)
  })

  it('does not show what was loaded for company A while company B loads (same conversation id, separate caches)', async () => {
    sessions = { 'company-a': { messages: [answerOf('CONVERSA PRIVADA DA EMPRESA A')] } }
    let releaseB!: () => void
    const gateB = new Promise<void>((r) => { releaseB = r })
    const base = vi.mocked(axios.get).getMockImplementation()!
    vi.mocked(axios.get).mockImplementation(async (url: string, ...rest: unknown[]) => {
      if (String(url).includes(`/tenants/${CO_B}/`)) await gateB
      return (base as (u: string, ...r: unknown[]) => Promise<unknown>)(url, ...rest)
    })
    const view = mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    expect(await screen.findByText('CONVERSA PRIVADA DA EMPRESA A')).toBeInTheDocument()
    expect((await screen.findAllByText(/Contato de company-a/)).length).toBeGreaterThan(0)
    view.rerenderWith({ target: { hubId: HUB, tenantId: CO_B } })
    // B has not answered yet: nothing of A is on screen (not its private chat, not its contact)
    await waitFor(() => expect(screen.queryByText('CONVERSA PRIVADA DA EMPRESA A')).not.toBeInTheDocument())
    expect(screen.queryAllByText(/Contato de company-a/)).toHaveLength(0)
    releaseB()
    expect((await screen.findAllByText(/Contato de company-b/)).length).toBeGreaterThan(0)
    expect(screen.queryByText('CONVERSA PRIVADA DA EMPRESA A')).not.toBeInTheDocument()
    // the caches are per Hub + company: A's conversation is still held under A's own key and under no other
    expect(view.qc.getQueryData(['copilot-conversation', CO_A, 'c1', HUB])).toBeTruthy()
    expect(view.qc.getQueryData(['copilot-conversation', CO_B, 'c1', HUB])).toBeTruthy()
  })

  it('a confirmation that answers after the switch changes nothing in the new attendance', async () => {
    const proposal = { id: 'p-1', kind: 'new_ticket', state: 'proposed', company_id: '', summary: 'Abrir chamado', payload: { title: 'x' }, payload_hash: 'hash-1234567890', expires_at: '' }
    vi.mocked(axios.post).mockImplementation(async (url: string) => (String(url).endsWith('/copilot/messages') ? { data: { message: answerOf('ok'), proposals: [proposal], state: 'ok' } } : { data: {} }))
    let resolveConfirm!: (v: unknown) => void
    const view = mount()
    await screen.findAllByText(/Contato de company-a/)
    ask('prepare')
    await screen.findByRole('region', { name: 'Proposta de ação' })
    vi.mocked(axios.post).mockImplementation((url: string) => (String(url).endsWith('/confirm') ? new Promise((r) => { resolveConfirm = r }) : Promise.resolve({ data: {} })))
    vi.stubGlobal('confirm', vi.fn(() => true))
    fireEvent.click(screen.getByRole('button', { name: 'Confirmar' }))
    await waitFor(() => expect(resolveConfirm).toBeDefined())
    view.rerenderWith({ conversationId: 'c2' })
    resolveConfirm({ data: { proposal: { ...proposal, state: 'done' } } })
    await new Promise((r) => setTimeout(r, 20))
    expect(screen.queryByText('Alteração registrada.')).not.toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Proposta de ação' })).not.toBeInTheDocument()
    vi.unstubAllGlobals()
  })
})
