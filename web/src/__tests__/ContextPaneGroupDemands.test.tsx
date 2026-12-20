import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import ContextPane from '../components/inbox/ContextPane'
import { renderAt, setSession } from './testUtils'

// ADR-0062 "Demandas no grupo": a WhatsApp group's conversation has no contact. The pane names the group and its company instead of a contact,
// and "Protocolo e tarefas" carries the group's several demands (one task each), each with its state and a way to conclude it.
vi.mock('axios')

const CONV = 'g-1'
const GROUP = {
  id: CONV, conversation_kind: 'group', wa_group_id: 'wg-1', group_name: 'Suporte ACME', group_account_id: 'acc-1', group_account_name: 'ACME Telecom',
  status: 'open', message_count: 5, unread_count: 0, assigned_to_user_id: 'user-1',
}
const SESSION = {
  id: 's-1', protocol: 'AT-2001', external_protocol: null, conversation_id: CONV, contact_id: null, customer_id: 'acc-1', queue_id: null, category_id: null,
  status: 'in_progress', resolution_code: null, resolution_note: '', origin_channel: 'whatsapp', opened_at: '2026-12-08T12:00:00Z', closed_at: null, reopen_count: 0, version: 2,
}
const task = (id: string, title: string, status: string) => ({
  id, title, description: '', status, priority: 'normal', assigned_user_id: null, due_at: null, overdue: false, session_id: 's-1', case_id: null, version: 1,
})
const TASKS = [task('t-1', 'Link da filial caiu', 'open'), task('t-2', 'Trocar senha do Wi-Fi', 'done'), task('t-3', 'Segunda via do boleto', 'in_progress')]

function serve(conversation: Record<string, unknown>, opts: { session?: unknown } = {}) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith(`/inbox/conversations/${CONV}`)) return { data: conversation }
    if (url.endsWith('/me/access')) return { data: { role_key: 'tenant_agent', permissions: ['service.read', 'service.create', 'service.update', 'service.close', 'conversation.claim', 'group.read'] } }
    if (url.endsWith(`/conversations/${CONV}/service-session`)) return opts.session ? { data: opts.session } : Promise.reject({ response: { status: 404 } })
    if (url.endsWith('/service-tasks')) return { data: { items: TASKS } }
    if (url.endsWith('/service-cases')) return { data: { items: [] } }
    if (url.endsWith('/crm/companies')) return { data: { items: [] } }
    if (url.endsWith('/ticket')) return { data: { local_ticket_id: null, linked: false } }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('ContextPane — group conversation (ADR-0062)', () => {
  it('names the group and its company, never a contact', async () => {
    serve(GROUP, { session: SESSION })
    renderAt(<ContextPane conversationId={CONV} />)
    const section = await screen.findByText('Suporte ACME')
    expect(screen.getByText('Empresa: ACME Telecom')).toBeInTheDocument()
    expect(section).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Copiar telefone/ })).toBeNull()
    expect(screen.queryByText('Contato')).toBeNull()
    // no contact-only call is made for a group
    const urls = vi.mocked(axios.get).mock.calls.map((c) => c[0] as string)
    expect(urls.some((u) => /\/contacts\//.test(u))).toBe(false)
  })

  it('has no Temas section: a theme hangs on a contact, a group has occurrences', async () => {
    serve(GROUP, { session: SESSION })
    renderAt(<ContextPane conversationId={CONV} />)
    await screen.findByText('Suporte ACME')
    expect(screen.queryByText('Temas')).toBeNull()
    const urls = vi.mocked(axios.get).mock.calls.map((c) => c[0] as string)
    expect(urls.filter((u) => /\/topics/.test(u))).toEqual([])
  })

  it('keeps the Temas section on a conversation with a contact', async () => {
    serve({ ...GROUP, conversation_kind: 'customer_service', wa_group_id: undefined, group_name: undefined, contact_id: 'c-1', contact_name: 'Fulano' })
    renderAt(<ContextPane conversationId={CONV} />)
    expect(await screen.findByText('Temas')).toBeInTheDocument()
  })

  it('says when the group has no company linked', async () => {
    serve({ ...GROUP, group_account_id: undefined, group_account_name: undefined })
    renderAt(<ContextPane conversationId={CONV} />)
    expect(await screen.findByText('Sem empresa vinculada')).toBeInTheDocument()
  })

  it('lists the group demands with their state and concludes one', async () => {
    serve(GROUP, { session: SESSION })
    vi.mocked(axios.post).mockResolvedValue({ data: { ...TASKS[0], status: 'done', version: 2 } })
    const user = userEvent.setup()
    renderAt(<ContextPane conversationId={CONV} />)
    expect(await screen.findByTestId('service-protocol')).toHaveTextContent('AT-2001')
    expect(await screen.findByText('Link da filial caiu')).toBeInTheDocument()
    expect(screen.getByText(/Demandas do grupo · 2 pendentes/)).toBeInTheDocument()
    expect(screen.getByText('Segunda via do boleto')).toBeInTheDocument()
    expect(screen.getByText(/Trocar senha do Wi-Fi · /)).toBeInTheDocument() // concluded: shown with its state, no conclude button
    expect(screen.queryByRole('button', { name: 'Concluir tarefa: Trocar senha do Wi-Fi' })).toBeNull()
    await user.click(screen.getByRole('button', { name: 'Concluir tarefa: Link da filial caiu' }))
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1))
    const [url, , cfg] = vi.mocked(axios.post).mock.calls[0] as [string, unknown, { headers: Record<string, string> }]
    expect(url).toMatch(/\/service-tasks\/t-1\/complete$/)
    expect(cfg.headers['If-Match']).toBe('"1"')
  })

  it('offers to open the protocol for the group demands when there is none', async () => {
    serve(GROUP)
    vi.mocked(axios.post).mockResolvedValue({ data: SESSION })
    const user = userEvent.setup()
    renderAt(<ContextPane conversationId={CONV} />)
    expect(await screen.findByText(/registrar as demandas do grupo/)).toBeInTheDocument()
    const panel = screen.getByRole('region', { name: 'Atendimento com protocolo' })
    await user.click(within(panel).getByRole('button', { name: /Abrir atendimento com protocolo/ }))
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1))
    const [url, body] = vi.mocked(axios.post).mock.calls[0] as [string, unknown]
    expect(url).toMatch(/\/service-sessions$/)
    expect(body).toEqual({ conversation_id: CONV })
  })
})
