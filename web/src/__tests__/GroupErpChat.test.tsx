import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import axios from 'axios'
import ChatPane from '../components/inbox/ChatPane'
import ContextPane from '../components/inbox/ContextPane'
import { GroupSubjectsSection } from '../components/inbox/GroupSubjectsPanel'
import { renderAt, setSession } from './testUtils'

// Group operations F6 + F5 adjustment: "Enviar ao chamado" from the selection mode, the ERP section in the context pane, and "Novo assunto" in a group without a session.
vi.mock('axios')
vi.mock('../hooks/useRealtimeEvents', () => ({ useRealtimeEvents: () => undefined }))

const G = 'g-1'
const NO_SESSION = { can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: true, erp_enabled: true }
const conv = { id: G, conversation_kind: 'group', wa_group_id: 'wg-1', group_name: 'Suporte ACME', group_account_id: 'acc-1', group_account_name: 'ACME Telecom', status: 'open', message_count: 2, contact_name: '', contact_phone: '', capabilities: NO_SESSION }
const MSGS = [
  { id: 'm1', conversation_id: G, body: 'internet caiu', direction: 'inbound', status: 'received', created_at: '2026-12-20T10:00:00Z', author_name: 'Ana' },
  { id: 'm2', conversation_id: G, body: 'desde as 9h', direction: 'inbound', status: 'received', created_at: '2026-12-20T10:01:00Z', author_name: 'Ana' },
]
const PERMS = ['service.read', 'service.create', 'service.update', 'service.close', 'ticket.read', 'ticket.update', 'group.read']
const ON = { enabled: true }
const CAPS = (over: Record<string, unknown> = {}) => ({ enabled: true, company: { state: 'resolved' }, capabilities: { list: ON, detail: ON, create: ON, link_existing: ON, comment: ON, attach: ON, edit_status: ON, edit_fields: { enabled: false, reason: 'not_supported_by_adapter' }, open_in_erp: ON, ...over }, list_scopes: { company: ON, group: ON, subject: ON } })
const OFF = { enabled: false, company: { state: 'resolved' }, capabilities: { list: { enabled: false, reason: 'entitlement_off' }, comment: { enabled: false, reason: 'entitlement_off' } }, list_scopes: {} }

let caps: unknown = CAPS()
let session: unknown = undefined
function serve() {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith(`/inbox/conversations/${G}`)) return { data: conv }
    if (url.endsWith('/erp/capabilities')) return { data: caps }
    if (url.endsWith('/messages')) return { data: { items: MSGS, has_more: false } }
    if (url.endsWith('/me/access')) return { data: { role_key: 'tenant_agent', permissions: PERMS } }
    if (url.endsWith('/subjects')) return { data: { items: [{ id: 'A', case_number: 'OC-A', title: 'Sem internet', status: 'open', priority: 'normal', opened_at: '2026-12-20T10:00:00Z', reopen_count: 0, version: 1, evidence_count: 0, open_reply_obligations: 0, sla: { state: 'none' } }] } }
    if (url.endsWith('/erp/tickets')) return { data: { scope: 'group', state: 'ok', items: [], has_more: false, total: 0, cached: false } }
    if (url.endsWith('/service-session')) return session ? { data: session } : Promise.reject({ response: { status: 404 } })
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
  caps = CAPS()
  session = undefined
})

describe('ChatPane: Selecionar mensagens -> Enviar ao chamado', () => {
  it('offers it when the ERP says comment is allowed, and opens step 1 with the selected messages in the text', async () => {
    serve()
    renderAt(<ChatPane conversationId={G} />)
    await screen.findByText('internet caiu')
    fireEvent.click(await screen.findByRole('button', { name: 'Selecionar mensagens' }))
    const send = screen.getByRole('button', { name: 'Enviar ao chamado' })
    expect(send).toBeDisabled() // nothing selected yet
    fireEvent.click(screen.getAllByRole('checkbox', { name: /Selecionar mensagem de Ana/ })[0])
    fireEvent.click(screen.getAllByRole('checkbox', { name: /Selecionar mensagem de Ana/ })[1])
    fireEvent.click(send)
    expect(await screen.findByText('Passo 1 de 3: escolha o chamado e escreva o comentário.')).toBeInTheDocument()
    expect(screen.getByText('2 mensagens selecionadas entram no comentário com a autoria de cada uma.')).toBeInTheDocument()
    expect((screen.getByRole('textbox', { name: /Comentário/ }) as HTMLTextAreaElement).value).toMatch(/Ana: internet caiu[\s\S]*Ana: desde as 9h/)
    expect(vi.mocked(axios.post)).not.toHaveBeenCalled() // opening the dialog sends nothing
  })

  it('with the switch off there is no "Enviar ao chamado" and no selection bar for it', async () => {
    caps = OFF
    serve()
    renderAt(<ChatPane conversationId={G} />)
    await screen.findByText('internet caiu')
    await waitFor(() => expect(vi.mocked(axios.get).mock.calls.some(([u]) => String(u).endsWith('/erp/capabilities'))).toBe(true))
    fireEvent.click(await screen.findByRole('button', { name: 'Selecionar mensagens' }))
    expect(screen.queryByRole('button', { name: 'Enviar ao chamado' })).toBeNull()
    expect(screen.queryByText(/Enviar ao chamado indisponível/)).toBeNull()
  })

  it('with comment disabled the bar says why instead of showing a button that fails', async () => {
    caps = CAPS({ comment: { enabled: false, reason: 'not_supported_by_adapter' } })
    serve()
    renderAt(<ChatPane conversationId={G} />)
    await screen.findByText('internet caiu')
    fireEvent.click(await screen.findByRole('button', { name: 'Selecionar mensagens' }))
    expect(await screen.findByText(/Enviar ao chamado indisponível: O ERP desta empresa não oferece esta ação/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Enviar ao chamado' })).toBeNull()
  })
})

describe('ContextPane: the section lives in the group panel', () => {
  it('shows "Chamados no ERP" only when the capabilities are on', async () => {
    serve()
    const { unmount } = renderAt(<ContextPane conversationId={G} />)
    expect(await screen.findByText('Chamados no ERP')).toBeInTheDocument()
    unmount()
    caps = OFF
    renderAt(<ContextPane conversationId={G} />)
    await screen.findByText('Assuntos')
    await waitFor(() => expect(screen.queryByText('Chamados no ERP')).toBeNull())
  })
})

describe('F5 adjustment: Novo assunto in a group without a session', () => {
  const can = () => true
  it('opens an occurrence on the conversation\'s session (kept as history) with an idempotency key', async () => {
    session = { id: 's-1', status: 'in_progress', protocol: 'P-1' }
    serve()
    vi.mocked(axios.post).mockResolvedValue({ data: { id: 'c-9' } })
    renderAt(<GroupSubjectsSection conversationId={G} can={can} sessionless />)
    fireEvent.click(await screen.findByRole('button', { name: 'Novo assunto' }))
    fireEvent.change(screen.getByLabelText('Título do assunto'), { target: { value: 'Lentidão no link' } })
    fireEvent.click(screen.getByRole('button', { name: 'Criar assunto' }))
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1))
    const [url, body, cfg] = vi.mocked(axios.post).mock.calls[0] as [string, Record<string, unknown>, { headers: Record<string, string> }]
    expect(url).toMatch(/\/service-cases$/)
    expect(body).toEqual({ title: 'Lentidão no link', session_id: 's-1' })
    expect(cfg.headers['Idempotency-Key']).toBeTruthy()
  })

  it('without any session it says so and offers no button that would fail (backend dependency)', async () => {
    serve()
    renderAt(<GroupSubjectsSection conversationId={G} can={can} sessionless />)
    expect(await screen.findByText(/Novo assunto ainda não está disponível neste grupo/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Novo assunto' })).toBeNull()
  })

  it('a group with sessions keeps using Adicionar ocorrência: no "Novo assunto"', async () => {
    serve()
    renderAt(<GroupSubjectsSection conversationId={G} can={can} />)
    await screen.findByText('Sem internet')
    expect(screen.queryByRole('button', { name: 'Novo assunto' })).toBeNull()
  })

  it('"Enviar ao chamado" on a subject opens the dialog already on that subject', async () => {
    serve()
    renderAt(<GroupSubjectsSection conversationId={G} can={can} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enviar ao chamado do assunto OC-A' }))
    expect(await screen.findByText('Passo 1 de 3: escolha o chamado e escreva o comentário.')).toBeInTheDocument()
  })
})
