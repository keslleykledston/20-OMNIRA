import { beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import ContextPane from '../components/inbox/ContextPane'
import { renderAt, setSession } from './testUtils'

// A WhatsApp group's conversation has no ticket of its own (ADR-0062): the "Chamado" section opens one per occurrence, through the real pane.
vi.mock('axios')

const CONV = 'g-1'
const GROUP = {
  id: CONV, conversation_kind: 'group', wa_group_id: 'wg-1', group_name: 'InfoRR', group_account_id: 'acc-1', group_account_name: 'INFORR',
  status: 'open', message_count: 5, unread_count: 0, assigned_to_user_id: 'u-1',
}
const SESSION = {
  id: 's-1', protocol: 'AT-1', external_protocol: null, conversation_id: CONV, contact_id: null, customer_id: 'acc-1', queue_id: null, category_id: null,
  status: 'in_progress', resolution_code: null, resolution_note: '', origin_channel: 'whatsapp', opened_at: '2026-12-08T12:00:00Z', closed_at: null, reopen_count: 0, version: 2,
}
const CASE = { id: 'k-1', case_number: 'OC-1000', title: 'Link caiu', status: 'open', priority: 'normal', origin_session_id: 's-1', customer_id: 'acc-1', opened_at: '2026-12-08T12:00:00Z', version: 1 }
const INFORR = { external_id: 'co-1', source: 'group', primary: true, name: 'INFORR LTDA', active: true, in_directory: true }
const OTHER = { external_id: 'co-2', source: 'group', primary: false, name: 'Outra Telecom', active: true, in_directory: true }
const context = (over: Record<string, unknown> = {}) => ({ crm_configured: true, crm_available: true, candidates: [INFORR], open_tickets: [], local_tickets: [], ...over })
const ticket = { local_ticket_id: 'lt-1', service_case_id: 'k-1', subject: 'Link caiu', provider: 'k3g', external_ticket_id: '30123', external_status_label: 'Em atendimento' }

function serve(o: { conversation?: object; ctx?: object; cases?: object[]; session?: object | null; perms?: string[] } = {}) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith(`/inbox/conversations/${CONV}`)) return { data: o.conversation ?? GROUP }
    if (url.endsWith('/me/access')) return { data: { role_key: 'tenant_agent', permissions: o.perms ?? ['service.read', 'service.create', 'group.read', 'ticket.create'] } }
    if (url.endsWith('/service-session')) return o.session === null ? Promise.reject({ response: { status: 404 } }) : { data: o.session ?? SESSION }
    if (url.endsWith('/service-cases')) return { data: { items: o.cases ?? [CASE] } }
    if (url.endsWith('/crm/context')) return { data: o.ctx ?? context() }
    return Promise.reject({ response: { status: 404 } })
  })
}
const ticketPosts = () => vi.mocked(axios.post).mock.calls.filter((c) => (c[0] as string).endsWith(`/conversations/${CONV}/ticket`)) as [string, Record<string, string>, { headers: Record<string, string> }][]
const show = () => renderAt(<ContextPane conversationId={CONV} />)
async function fill(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: 'Abrir chamado: OC-1000' }, { timeout: 5000 })) // the first render of the file is slow
  await user.type(screen.getByLabelText('Descrição do chamado'), 'Sem sinal desde cedo')
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('GroupTicketPanel', () => {
  it('opens the ticket of the occurrence, for the group company, and shows its number', async () => {
    serve()
    vi.mocked(axios.post).mockImplementation(async () => {
      serve({ ctx: context({ local_tickets: [ticket] }) })
      return { status: 201, data: { local_ticket_id: 'lt-1', external_ticket_id: '30123', provider: 'k3g', sync_status: 'synced', replayed: false } }
    })
    const user = userEvent.setup()
    show()
    await fill(user)
    expect(screen.getByText('INFORR LTDA')).toBeInTheDocument()
    expect(screen.getByLabelText('Assunto do chamado')).toHaveValue('Link caiu')
    await user.dblClick(screen.getByRole('button', { name: 'Abrir chamado' }))
    expect(await screen.findByText('30123')).toBeInTheDocument()
    expect(ticketPosts()).toHaveLength(1)
    const [, body, cfg] = ticketPosts()[0]
    expect(body).toEqual({ selected_customer_external_id: 'co-1', subject: 'Link caiu', description: 'Sem sinal desde cedo', service_case_id: 'k-1' })
    expect(cfg.headers['Idempotency-Key']).toBeTruthy()
    expect(screen.queryByRole('button', { name: /Abrir chamado/ })).toBeNull()
    // the ticket of the conversation itself does not exist for a group: it is never asked for
    expect(vi.mocked(axios.get).mock.calls.some((c) => (c[0] as string).endsWith('/ticket'))).toBe(false)
  })

  it('an occurrence that has a ticket shows it and offers no other; a second occurrence opens its own', async () => {
    serve({ ctx: context({ local_tickets: [ticket] }), cases: [CASE, { ...CASE, id: 'k-2', case_number: 'OC-1001', title: 'Boleto' }] })
    show()
    expect(await screen.findByText('30123')).toBeInTheDocument()
    expect(screen.getByText(/Em atendimento/, { selector: 'p' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Abrir chamado: OC-1000' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Abrir chamado: OC-1001' })).toBeInTheDocument()
  })

  it('a lost answer locks the request; after a reload the very same one is resent', async () => {
    serve()
    vi.mocked(axios.post).mockRejectedValue(new Error('Network Error'))
    const user = userEvent.setup()
    show()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Abrir chamado' }))
    expect(await screen.findByText('Resposta não recebida')).toBeInTheDocument()
    expect(ticketPosts()).toHaveLength(1) // never resent by itself
    cleanup()
    show()
    await user.click(await screen.findByRole('button', { name: 'Conferir de novo' }))
    await waitFor(() => expect(ticketPosts()).toHaveLength(2))
    expect(ticketPosts()[1][1]).toEqual(ticketPosts()[0][1])
    expect(ticketPosts()[1][2].headers['Idempotency-Key']).toBe(ticketPosts()[0][2].headers['Idempotency-Key'])
  })

  it('reconciliation required blocks a new ticket', async () => {
    serve()
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 409, data: { code: 'TICKET_RECONCILIATION_REQUIRED', error: 'x' } } })
    const user = userEvent.setup()
    show()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Abrir chamado' }))
    expect(await screen.findByText('Verificação necessária')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Abrir chamado/ })).toBeNull()
  })

  it('a refusal by the CRM opens the fields again and the corrected request is a new one', async () => {
    serve()
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 422, data: { code: 'TICKET_DEFINITIVE_FAILURE', error: 'x' } } })
    const user = userEvent.setup()
    show()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Abrir chamado' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('O CRM recusou o chamado')
    await user.click(screen.getByRole('button', { name: 'Abrir chamado' }))
    await waitFor(() => expect(ticketPosts()).toHaveLength(2))
    expect(ticketPosts()[1][2].headers['Idempotency-Key']).not.toBe(ticketPosts()[0][2].headers['Idempotency-Key'])
  })

  it('a company no longer tied to the group is named as the reason', async () => {
    serve()
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 422, data: { code: 'COMPANY_NOT_LINKED_TO_GROUP', error: 'x' } } })
    const user = userEvent.setup()
    show()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Abrir chamado' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('não está mais vinculada ao grupo')
  })

  it.each([
    ['several companies', { ctx: context({ candidates: [INFORR, OTHER] }) }],
    ['an occurrence of another company', { cases: [{ ...CASE, customer_id: 'acc-9' }] }],
  ])('%s: the person says which company, none is chosen for them', async (_name, opts) => {
    serve(opts)
    const user = userEvent.setup()
    show()
    await fill(user)
    expect(screen.getByLabelText('Empresa')).toHaveValue('')
    expect(screen.getByRole('button', { name: 'Abrir chamado' })).toBeDisabled()
    await user.selectOptions(screen.getByLabelText('Empresa'), 'co-1')
    expect(screen.getByRole('button', { name: 'Abrir chamado' })).toBeEnabled()
  })

  it.each([
    ['no occurrence', { cases: [] }, /Adicionar ocorrência/],
    ['no protocol', { session: null }, /Abra o atendimento com protocolo/],
    ['client without a CRM link', { ctx: context({ candidates: [] }) }, /não está ligado ao CRM/],
    ['CRM silent', { ctx: context({ crm_available: false, candidates: [{ ...INFORR, in_directory: false }] }) }, /O CRM não respondeu/],
    ['no CRM', { ctx: context({ crm_configured: false, candidates: [] }) }, /não tem CRM\/ERP ligado/],
    ['no ticket keys', { perms: ['service.read', 'group.read'] }, /não estão liberados/],
  ])('%s: says why and offers no form', async (_name, opts, text) => {
    serve(opts)
    show()
    expect(await screen.findByText(text, { selector: 'section[aria-label="Chamados do grupo"] p' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Abrir chamado/ })).toBeNull()
  })

  it('opens a ticket in a group nobody holds', async () => {
    serve({ conversation: { ...GROUP, assigned_to_user_id: undefined } })
    show()
    expect(await screen.findByRole('button', { name: 'Abrir chamado: OC-1000' })).toBeEnabled()
    expect(screen.queryByText(/Assuma a conversa/)).toBeNull()
  })

  it('Cancelar sends nothing and closes the form', async () => {
    serve()
    const user = userEvent.setup()
    show()
    await fill(user)
    await user.click(screen.getByRole('button', { name: 'Cancelar' }))
    expect(await screen.findByRole('button', { name: 'Abrir chamado: OC-1000' })).toBeInTheDocument()
    expect(ticketPosts()).toHaveLength(0)
  })

  it('keeps showing the tickets of earlier attendances of the group', async () => {
    serve({ cases: [], ctx: context({ local_tickets: [{ ...ticket, service_case_id: 'old', external_ticket_id: '29000' }] }) })
    show()
    expect(await screen.findByText('Outros chamados do grupo')).toBeInTheDocument()
    expect(screen.getByText('29000')).toBeInTheDocument()
  })

  describe('on the ticket of an occurrence', () => {
    const PERMS = ['service.read', 'service.create', 'group.read', 'ticket.create', 'ticket.read', 'ticket.update']
    const other = { ...ticket, local_ticket_id: 'lt-2', service_case_id: 'k-2', external_ticket_id: '30124', external_status: '1', external_status_label: 'Novo' }
    const two = { ctx: context({ local_tickets: [ticket, other] }), cases: [CASE, { ...CASE, id: 'k-2', case_number: 'OC-1001', title: 'Boleto' }], perms: PERMS }
    const posts = (suffix: string) => vi.mocked(axios.post).mock.calls.filter((c) => (c[0] as string).endsWith(suffix)) as [string, Record<string, unknown>, { headers: Record<string, string> }][]
    const actions = async (id: string) => within(await screen.findByRole('group', { name: `Ações do chamado ${id}` }))
    const closed = { status: 200, data: { local_ticket_id: 'lt-2', provider: 'k3g', external_ticket_id: '30124', external_status: '6', external_status_label: 'Encerrado', sync_status: 'synced', last_synced_at: '', replayed: false, reconciled: false } }

    it('closes the ticket of that occurrence only, after confirming, with one request', async () => {
      serve(two)
      vi.mocked(axios.post).mockImplementation(async () => {
        serve({ ...two, ctx: context({ local_tickets: [ticket, { ...other, external_status: '6', external_status_label: 'Encerrado' }] }) })
        return closed
      })
      const user = userEvent.setup()
      show()
      await user.click((await actions('30124')).getByRole('button', { name: 'Encerrar chamado' }))
      expect(posts('/ticket/status')).toHaveLength(0)
      await user.dblClick(screen.getByRole('button', { name: 'Encerrar no CRM' }))
      expect(await (await actions('30124')).findByText('Situação do chamado: Encerrado.')).toBeInTheDocument()
      expect(posts('/ticket/status')).toHaveLength(1)
      expect(posts('/ticket/status')[0][1]).toEqual({ target_status: '6', service_case_id: 'k-2' })
      expect((await actions('30124')).queryByRole('button', { name: 'Encerrar chamado' })).toBeNull()
      expect((await actions('30123')).getByRole('button', { name: 'Encerrar chamado' })).toBeInTheDocument()
    })

    it('a lost answer survives a reload and checking repeats the very same change', async () => {
      serve(two)
      vi.mocked(axios.post).mockRejectedValueOnce(new Error('Network Error')).mockResolvedValue(closed)
      const user = userEvent.setup()
      show()
      const box = await actions('30124')
      await user.click(box.getByRole('button', { name: 'Alterar situação' }))
      await user.selectOptions(box.getByLabelText('Nova situação'), '4')
      await user.click(box.getByRole('button', { name: 'Alterar' }))
      await user.click(screen.getByRole('button', { name: 'Confirmar alteração' }))
      expect(await box.findByText('Mudança de situação não confirmada')).toBeInTheDocument()
      expect(box.queryByRole('button', { name: 'Encerrar chamado' })).toBeNull()
      cleanup()
      show()
      await user.click(await (await actions('30124')).findByRole('button', { name: 'Verificar alteração' }))
      await waitFor(() => expect(posts('/ticket/status')).toHaveLength(2))
      const [first, second] = posts('/ticket/status')
      expect(second[1]).toEqual(first[1])
      expect(first[1]).toEqual({ target_status: '4', service_case_id: 'k-2' })
      expect(second[2].headers['Idempotency-Key']).toBe(first[2].headers['Idempotency-Key'])
    })

    it('a refusal says why and allows a new change', async () => {
      serve(two)
      vi.mocked(axios.post).mockRejectedValue({ response: { status: 403, data: 'forbidden' } })
      const user = userEvent.setup()
      show()
      const box = await actions('30124')
      await user.click(box.getByRole('button', { name: 'Encerrar chamado' }))
      await user.click(screen.getByRole('button', { name: 'Encerrar no CRM' }))
      expect(await box.findByText(/Só quem abriu o chamado, quem está com a conversa ou um supervisor/)).toBeInTheDocument()
      expect(box.getByRole('button', { name: 'Encerrar chamado' })).toBeInTheDocument()
    })

    it('an agent the server does not name the colleague to still sees that somebody else opened the ticket', async () => {
      serve({ ...two, ctx: context({ local_tickets: [ticket, { ...other, opened_by_user_id: 'user-2' }] }) })
      show()
      expect(await screen.findByText(/Aberto por outro agente/)).toBeInTheDocument()
    })

    it.each([['nobody holds', undefined], ['a colleague holds', 'user-9']])('%s the group: anyone comments, only who opened the ticket changes its status', async (_name, holder) => {
      const mineToo = { ...two, conversation: { ...GROUP, assigned_to_user_id: holder }, ctx: context({ local_tickets: [
        { ...ticket, opened_by_user_id: 'u-1', opened_by_name: 'Eu Mesmo' }, { ...other, opened_by_user_id: 'user-2', opened_by_name: 'Ana Souza' }] }) }
      serve(mineToo)
      show()
      const own = await actions('30123')
      expect(own.getByRole('button', { name: 'Encerrar chamado' })).toBeInTheDocument()
      expect(own.getByRole('button', { name: 'Adicionar nota ao chamado' })).toBeInTheDocument()
      const colleague = await actions('30124')
      expect(colleague.getByRole('button', { name: 'Adicionar nota ao chamado' })).toBeInTheDocument()
      expect(colleague.queryByRole('button', { name: /Encerrar chamado|Alterar situação/ })).toBeNull()
      expect(screen.getByText(/Aberto por você/)).toBeInTheDocument()
      expect(screen.getByText(/Aberto por Ana Souza/)).toBeInTheDocument()
      cleanup()
      serve({ ...mineToo, perms: [...PERMS, 'conversation.manage'] })
      show()
      expect(await (await actions('30124')).findByRole('button', { name: 'Encerrar chamado' })).toBeInTheDocument()
    })

    it('a note names the occurrence', async () => {
      serve(two)
      vi.mocked(axios.post).mockResolvedValue({ status: 200, data: { outcome: 'sent', attempt_id: 'a-1', local_ticket_id: 'lt-2', provider: 'k3g', external_ticket_id: '30124', followup_id: 'f-1', private: true, content_chars: 5, replayed: false } })
      const user = userEvent.setup()
      show()
      const box = await actions('30124')
      await user.click(box.getByRole('button', { name: 'Adicionar nota ao chamado' }))
      await user.type(box.getByRole('textbox'), 'Cliente ligou')
      await user.click(box.getByRole('button', { name: 'Enviar' }))
      await waitFor(() => expect(posts('/ticket/note')).toHaveLength(1))
      expect(posts('/ticket/note')[0][1]).toEqual({ content: 'Cliente ligou', private: true, service_case_id: 'k-2' })
    })

    it.each([
      ['without ticket.update', { ...two, perms: PERMS.filter((p) => p !== 'ticket.update') }],
      ['for a ticket closed in OMNIRA', { ...two, ctx: context({ local_tickets: [{ ...ticket, status: 'closed' }, { ...other, status: 'closed' }] }) }],
    ])('%s: the tickets are shown and nothing can be done on them', async (_name, opts) => {
      serve(opts)
      show()
      expect(await screen.findByText('30124')).toBeInTheDocument()
      expect(screen.queryByRole('group', { name: /Ações do chamado/ })).toBeNull()
    })

    it('lists the open tickets of the client only when asked, and says when the CRM does not answer', async () => {
      serve(two)
      const base = vi.mocked(axios.get).getMockImplementation()!
      let state = 'crm_unavailable'
      const item = { external_id: '29000', number: '29000', title: 'Troca de roteador', status_label: 'Pendente', assignee: 'Ana', linked: false, active: true }
      vi.mocked(axios.get).mockImplementation(async (url: string, cfg) =>
        url.endsWith('/crm/tickets') ? { data: state === 'ok' ? { state, items: [item], has_more: false, page: 1 } : { state, items: [] } } : base(url, cfg))
      const lists = () => vi.mocked(axios.get).mock.calls.filter((c) => (c[0] as string).endsWith('/crm/tickets'))
      const user = userEvent.setup()
      show()
      const button = await screen.findByRole('button', { name: 'Chamados abertos do cliente' })
      expect(lists()).toHaveLength(0)
      await user.click(button)
      expect(await screen.findByText(/Não foi possível consultar os chamados/)).toBeInTheDocument()
      state = 'ok'
      await user.click(screen.getByRole('button', { name: 'Tentar de novo' }))
      expect(await screen.findByText(/Troca de roteador/)).toBeInTheDocument()
      expect(lists()[0][1]).toMatchObject({ params: { company_id: 'co-1', scope: 'active' } })
    })
  })
})
