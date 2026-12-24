import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor, within, render } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import axios from 'axios'
import { GroupErpSection } from '../components/inbox/GroupErpPanel'
import GroupErpFollowupDialog from '../components/inbox/GroupErpFollowupDialog'
import { renderAt, setSession } from './testUtils'
import type { MessageItem } from '../types/api'

// Group operations F6 (ADR-0062) UI: ERP central of the group. Mocked axios only: no backend, no ERP.
vi.mock('axios')

const G1 = 'g-1'
const G2 = 'g-2'
const can = () => true
const on = { enabled: true }
const off = (reason: string) => ({ enabled: false, reason })
const ALL_ON = { list: on, detail: on, create: on, link_existing: on, comment: on, attach: on, edit_status: on, edit_fields: off('not_supported_by_adapter'), open_in_erp: on }
const caps = (over: Record<string, unknown> = {}, company: Record<string, unknown> = { state: 'resolved' }) => ({
  enabled: true, company, capabilities: { ...ALL_ON, ...over }, list_scopes: { company: on, group: on, subject: on },
})
const FLAG_OFF = {
  enabled: false, company: { state: 'resolved' },
  capabilities: Object.fromEntries(Object.keys(ALL_ON).map((k) => [k, off('entitlement_off')])), list_scopes: { company: off('entitlement_off'), group: off('entitlement_off'), subject: off('entitlement_off') },
}
const subj = (id: string, over: Record<string, unknown> = {}) => ({
  id, case_number: `OC-${id}`, title: `Assunto ${id}`, status: 'open', priority: 'normal', opened_at: '2026-12-20T10:00:00Z', reopen_count: 0, version: 1,
  evidence_count: 0, open_reply_obligations: 0, sla: { state: 'none' }, ...over,
})
const row = (id: string, over: Record<string, unknown> = {}) => ({ external_id: id, title: `Chamado ${id}`, status_code: 'open', status_label: 'Aberto', linked: false, linked_elsewhere: false, ...over })
const page = (items: unknown[], over: Record<string, unknown> = {}) => ({ scope: 'company', state: 'ok', items, has_more: false, total: items.length, last_synced_at: new Date(Date.now() - 330_000).toISOString(), cached: false, ...over })

interface World {
  caps: unknown
  subjects: unknown[]
  tickets: (params: Record<string, string>, conv: string) => { data: unknown } | { reject: unknown } | Promise<unknown>
}
let world: World
const getCalls: { url: string; params?: Record<string, string> }[] = []

function serve() {
  vi.mocked(axios.get).mockImplementation(async (url: string, config?: { params?: unknown }) => {
    const cfg = config as { params?: Record<string, string> } | undefined
    getCalls.push({ url, params: cfg?.params })
    const conv = (url.match(/conversations\/([^/]+)\//) ?? [])[1]
    if (url.endsWith('/erp/capabilities')) return { data: world.caps }
    if (url.endsWith('/subjects')) return { data: { items: world.subjects } }
    if (url.endsWith('/erp/tickets')) {
      const r = await world.tickets(cfg?.params ?? {}, conv)
      if (r && typeof r === 'object' && 'reject' in r) return Promise.reject((r as { reject: unknown }).reject)
      return r as never
    }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
  getCalls.length = 0
  world = { caps: caps(), subjects: [subj('A'), subj('B')], tickets: () => ({ data: page([row('100'), row('101')]) }) }
})

describe('Chamados no ERP', () => {
  it('does not render when the switch is off (everything disabled for entitlement_off)', async () => {
    world.caps = FLAG_OFF
    serve()
    renderAt(<GroupErpSection conversationId={G1} can={can} />)
    await waitFor(() => expect(getCalls.some((c) => c.url.endsWith('/erp/capabilities'))).toBe(true))
    await new Promise((r) => setTimeout(r, 30))
    expect(screen.queryByText('Chamados no ERP')).toBeNull()
    expect(getCalls.some((c) => c.url.endsWith('/erp/tickets'))).toBe(false)
  })

  it('says WHY an action is unavailable, in words, and never offers a button that fails', async () => {
    world.caps = caps({ link_existing: off('no_permission'), create: off('no_integration'), edit_status: off('not_supported_by_adapter'), attach: off('company_ambiguous') })
    serve()
    renderAt(<GroupErpSection conversationId={G1} can={can} />)
    await screen.findByText('Chamado 100')
    expect(screen.queryByRole('button', { name: /Vincular o chamado/ })).toBeNull()
    expect(screen.getByText(/Vincular a um assunto indisponível: Você não tem permissão para esta ação/)).toBeInTheDocument()
    const details = screen.getByText(/Ações indisponíveis \(5\)/).closest('details') as HTMLElement
    expect(within(details).getByText(/Esta empresa ainda não tem integração com o ERP/)).toBeInTheDocument()
    expect(within(details).getAllByText(/O ERP desta empresa não oferece esta ação/)).toHaveLength(2)
    expect(within(details).getByText(/mais de uma empresa possível/)).toBeInTheDocument()
    expect(within(details).getByText(/Editar campos:/)).toBeInTheDocument()
  })

  it('a group without a company: short notice, no company request, the conversation is not touched', async () => {
    world.caps = caps({ list: off('no_company'), link_existing: off('no_company') }, { state: 'unresolved', reason: 'no_company' })
    serve()
    renderAt(<GroupErpSection conversationId={G1} can={can} />)
    expect(await screen.findByText(/não tem uma empresa única vinculada ao ERP/)).toBeInTheDocument()
    expect(getCalls.some((c) => c.url.endsWith('/erp/tickets'))).toBe(false)
  })

  it('erp_company_unresolved from the list (409) shows the same notice, not an error box', async () => {
    world.tickets = () => ({ reject: { response: { status: 409, data: { code: 'erp_company_unresolved', reason: 'company_ambiguous' } } } })
    serve()
    renderAt(<GroupErpSection conversationId={G1} can={can} />)
    expect(await screen.findByText(/não tem uma empresa única vinculada ao ERP/)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('lists by cursor ("Carregar mais"), says how old the data is, and opens in the ERP only with a real address', async () => {
    world.tickets = (p) => (p.cursor === 'c2' ? { data: page([row('102', { crm_url: 'javascript:alert(1)' })]) } : { data: page([row('100', { crm_url: 'https://erp.example.test/t/100' }), row('101')], { has_more: true, next_cursor: 'c2' }) })
    serve()
    renderAt(<GroupErpSection conversationId={G1} can={can} />)
    await screen.findByText('Chamado 100')
    expect(screen.getByText('Atualizado há 5 min')).toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: /Abrir o chamado .* no ERP/ })).toHaveLength(1)
    expect(screen.getByRole('link', { name: /Abrir o chamado 100/ })).toHaveAttribute('href', 'https://erp.example.test/t/100')
    fireEvent.click(screen.getByRole('button', { name: 'Carregar mais' }))
    await screen.findByText('Chamado 102')
    expect(screen.getByText('Chamado 100')).toBeInTheDocument()
    expect(getCalls.filter((c) => c.url.endsWith('/erp/tickets')).some((c) => c.params?.cursor === 'c2')).toBe(true)
    expect(screen.queryByRole('link', { name: /chamado 102/ })).toBeNull() // javascript: is never a link
  })

  it('scopes: group and subject send scope (and subject_id); the subject scope picks the subject', async () => {
    serve()
    renderAt(<GroupErpSection conversationId={G1} can={can} />)
    await screen.findByText('Chamado 100')
    fireEvent.click(screen.getByRole('button', { name: 'Este grupo' }))
    await waitFor(() => expect(getCalls.some((c) => c.params?.scope === 'group')).toBe(true))
    fireEvent.click(screen.getByRole('button', { name: 'Assunto' }))
    await waitFor(() => expect(getCalls.some((c) => c.params?.scope === 'subject' && c.params?.subject_id === 'A')).toBe(true))
  })

  it('links a company ticket to an open subject; a refusal is worded neutrally and nothing is claimed', async () => {
    serve()
    vi.mocked(axios.post).mockRejectedValueOnce({ response: { status: 409, data: { code: 'ticket_already_linked' } } }).mockResolvedValueOnce({ data: { linked: true, replayed: false } })
    renderAt(<GroupErpSection conversationId={G1} can={can} />)
    await screen.findByText('Chamado 100')
    fireEvent.click(screen.getByRole('button', { name: 'Vincular o chamado 100 a um assunto' }))
    fireEvent.click(screen.getByRole('radio', { name: /OC-A/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Vincular' }))
    expect(await screen.findByText('Este chamado já está vinculado a outro assunto.')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Vincular' }))
    await waitFor(() => expect(screen.getByText(/vinculado ao assunto\. Nada foi criado nem alterado no ERP/)).toBeInTheDocument())
    const [url, body] = vi.mocked(axios.post).mock.calls[1] as [string, Record<string, unknown>]
    expect(url).toMatch(/\/inbox\/conversations\/g-1\/subjects\/A\/erp-ticket\/link$/)
    expect(body).toEqual({ external_ticket_id: '100' }) // never a company, never a tenant
  })

  it('switching G1 -> G2 while G1 is still answering: the data of G1 never shows in G2', async () => {
    let release: (v: unknown) => void = () => {}
    const slow = new Promise((r) => { release = r })
    world.tickets = async (_p, conv) => {
      if (conv === G1) { await slow; return { data: page([row('900', { title: 'Segredo do grupo 1' })]) } }
      return { data: page([row('200', { title: 'Chamado do grupo 2' })]) }
    }
    serve()
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const ui = (c: string) => (<QueryClientProvider client={qc}><GroupErpSection conversationId={c} can={can} /></QueryClientProvider>)
    const view = render(ui(G1))
    await screen.findByText('Carregando chamados…')
    view.rerender(ui(G2))
    await screen.findByText('Chamado do grupo 2')
    release(null)
    await new Promise((r) => setTimeout(r, 30))
    expect(screen.queryByText('Segredo do grupo 1')).toBeNull()
    expect(screen.getByText('Chamado do grupo 2')).toBeInTheDocument()
    // every read is for ONE conversation, with an abort signal
    expect(vi.mocked(axios.get).mock.calls.filter(([u]) => String(u).endsWith('/erp/tickets')).every(([, cfg]) => !!(cfg as { signal?: AbortSignal }).signal)).toBe(true)
  })
})

// ---------- "Enviar ao chamado" ----------

const msg = (id: string, over: Partial<MessageItem> = {}): MessageItem => ({ id, conversation_id: G1, body: `texto ${id}`, direction: 'inbound', status: 'received', created_at: '2026-12-20T10:00:00Z', author_name: 'Cliente Ana', ...over }) as MessageItem
const SELECTED = [msg('m1'), msg('m2'), msg('m3', { body: '', message_type: 'image', mime_type: 'image/png', size_bytes: 2048, media_status: 'clean' })]

const PREVIEW = (over: Record<string, unknown> = {}) => ({
  action: 'followup',
  destination: { company_id: 'c1', provider: 'k3g', external_ticket_id: '100', status_label: 'Aberto', service_case_id: 'A' },
  comment: { content: 'Mensagens da conversa:\n[20/12 10:00] Cliente Ana: texto m1', chars: 50, private: true, visibility: 'internal', author: { user_id: 'u-1', name: 'Operador Teste' } },
  messages: [{ message_id: 'm1', direction: 'inbound', kind: 'text', created_at: '2026-12-20T10:00:00Z', text_chars: 8 }],
  files: [{ message_id: 'm3', name: 'Imagem-1.png', mime: 'image/png', size_bytes: 2048 }],
  total_file_bytes: 2048, confirmation_token: 'tok-1', expires_at: new Date(Date.now() + 10 * 60_000).toISOString(), ...over,
})
const ATTEMPT = '11111111-1111-1111-1111-111111111111'
const FILE = (state: string, over: Record<string, unknown> = {}) => ({ id: 'f1', position: 1, message_id: 'm3', name: 'Imagem-1.png', mime: 'image/png', size_bytes: 2048, state, send_count: 1, ...over })
const SENT = (files: unknown[]) => ({ outcome: 'sent', attempt_id: ATTEMPT, external_ticket_id: '100', followup_id: 'fu-1', private: true, message_count: 2, attachment_count: 1, replayed: false, files })

function serveDialog() {
  world.tickets = () => ({ data: page([row('100', { linked: true, service_case_id: 'A' })], { scope: 'group' }) })
  serve()
}
const posts = () => vi.mocked(axios.post).mock.calls.map(([u, b, c]) => ({ url: String(u), body: b as Record<string, unknown>, headers: ((c ?? {}) as { headers?: Record<string, string> }).headers ?? {} }))
function open(selected = SELECTED) {
  const onClose = vi.fn()
  renderAt(<GroupErpFollowupDialog conversationId={G1} selected={selected} companyName="ISP Alfa" onClose={onClose} />)
  return { onClose }
}
async function toPreview() {
  await screen.findByRole('option', { name: /#100/ })
  fireEvent.click(screen.getByRole('button', { name: 'Revisar envio' }))
  await screen.findByRole('button', { name: 'Confirmar envio' })
}

describe('Enviar ao chamado', () => {
  it('nothing is sent before the preview is confirmed; the send repeats the previewed payload with the token', async () => {
    serveDialog()
    vi.mocked(axios.post).mockImplementation(async (url: string) => (String(url).endsWith('/erp/preview') ? { data: PREVIEW() } : { data: SENT([FILE('confirmed')]) }) as never)
    open()
    await screen.findByRole('option', { name: /#100/ })
    expect(screen.getByRole('button', { name: 'Revisar envio' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Confirmar envio' })).toBeNull()
    expect(posts()).toHaveLength(0)
    fireEvent.click(screen.getByRole('button', { name: 'Revisar envio' }))
    await screen.findByRole('button', { name: 'Confirmar envio' })
    // the server's preview is what is shown: destination, rendered text, files with sizes, validity
    expect(screen.getByText('ISP Alfa')).toBeInTheDocument()
    expect(screen.getByLabelText('Texto que será enviado')).toHaveTextContent('Cliente Ana: texto m1')
    expect(screen.getByText(/Imagem-1\.png · image\/png · 2 KB/)).toBeInTheDocument()
    expect(screen.getByText(/A confirmação vale por mais 09:5\d|A confirmação vale por mais 10:00/)).toBeInTheDocument()
    expect(posts().map((p) => p.url.split('/').slice(-2).join('/'))).toEqual(['erp/preview']) // still no send
    fireEvent.click(screen.getByRole('button', { name: 'Confirmar envio' }))
    await screen.findByLabelText('Resultado do envio')
    const [preview, send] = posts()
    expect(send.url).toMatch(/\/erp\/followup$/)
    const { confirmation_token, ...rest } = send.body
    expect(confirmation_token).toBe('tok-1')
    expect(rest).toEqual(preview.body) // identical payload
    expect(rest).toMatchObject({ service_case_id: 'A', private: true, message_ids: ['m1', 'm2', 'm3'], attachment_ids: ['m3'] })
    expect(send.headers['Idempotency-Key']).toBeTruthy()
    expect(screen.getByText(/enviado ao chamado/)).toBeInTheDocument()
  })

  it('uncertain outcome: explains the ERP may have it, offers "Verificar no ERP", and never offers to send again', async () => {
    serveDialog()
    vi.mocked(axios.post).mockImplementation(async (url: string) => {
      if (String(url).endsWith('/erp/preview')) return { data: PREVIEW() } as never
      if (String(url).endsWith('/reconcile')) return { data: { ...SENT([FILE('confirmed')]), read: { scope: 'followup', result: 'proven', truncated: false, candidates: 0, files: [] } } } as never
      return Promise.reject({ response: { status: 409, data: { code: 'write_outcome_uncertain', attempt_id: ATTEMPT } } })
    })
    open()
    await toPreview()
    fireEvent.click(screen.getByRole('button', { name: 'Confirmar envio' }))
    expect(await screen.findByText(/O ERP pode ter recebido este comentário/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Confirmar envio|Enviar de novo|Reenviar|Revisar envio/ })).toBeNull()
    const sendsBefore = posts().filter((p) => p.url.endsWith('/erp/followup')).length
    fireEvent.click(screen.getByRole('button', { name: 'Verificar no ERP' }))
    await screen.findByText(/Comprovado: o registro está no chamado/)
    const rec = posts().find((p) => p.url.endsWith(`/ticket/followup/${ATTEMPT}/reconcile`))!
    expect(rec.body).toMatchObject({ decision: 'auto', service_case_id: 'A' })
    expect(posts().filter((p) => p.url.endsWith('/erp/followup')).length).toBe(sendsBefore) // verifying sends nothing
    expect(screen.getByText(/enviado ao chamado/)).toBeInTheDocument()
  })

  it('a refused file: result is per part, and "Tentar de novo só este arquivo" resends ONLY that file, never the comment', async () => {
    serveDialog()
    vi.mocked(axios.post).mockImplementation(async (url: string) => {
      if (String(url).endsWith('/erp/preview')) return { data: PREVIEW() } as never
      if (String(url).endsWith('/retry-files')) return { data: SENT([FILE('confirmed', { send_count: 2 })]) } as never
      return { data: SENT([FILE('rejected', { failure_code: 'ATTACHMENT_FAILED' })]) } as never
    })
    open()
    await toPreview()
    fireEvent.click(screen.getByRole('button', { name: 'Confirmar envio' }))
    const list = await screen.findByLabelText('Resultado do envio')
    expect(within(list).getByText(/Comentário:/).parentElement).toHaveTextContent('enviado ao chamado')
    expect(within(list).getByText(/Imagem-1\.png:/).parentElement).toHaveTextContent('Recusado pelo ERP (o CRM não aceitou este arquivo)')
    fireEvent.click(screen.getByRole('button', { name: 'Tentar de novo só o arquivo Imagem-1.png' }))
    await waitFor(() => expect(within(screen.getByLabelText('Resultado do envio')).getByText(/Imagem-1\.png:/).parentElement).toHaveTextContent('Enviado'))
    const retry = posts().find((p) => p.url.endsWith(`/ticket/followup/${ATTEMPT}/retry-files`))!
    expect(retry.body).toEqual({ file_ids: ['f1'], service_case_id: 'A' })
    expect(posts().filter((p) => p.url.endsWith('/erp/followup'))).toHaveLength(1) // the comment was sent once
    expect(screen.queryByRole('button', { name: /Tentar de novo só/ })).toBeNull()
  })

  it('an expired or altered confirmation goes back to the preview: new preview, new token, nothing sent', async () => {
    serveDialog()
    let n = 0
    vi.mocked(axios.post).mockImplementation(async (url: string) => {
      if (String(url).endsWith('/erp/preview')) { n += 1; return { data: PREVIEW({ confirmation_token: `tok-${n}` }) } as never }
      return Promise.reject({ response: { status: 409, data: { code: 'confirmation_expired' } } })
    })
    open()
    await toPreview()
    fireEvent.click(screen.getByRole('button', { name: 'Confirmar envio' }))
    expect((await screen.findAllByText(/A confirmação expirou\. Atualize a prévia/)).length).toBeGreaterThan(0)
    expect(screen.queryByRole('button', { name: 'Confirmar envio' })).toBeNull() // no way to confirm the old token again
    fireEvent.click(screen.getByRole('button', { name: 'Atualizar prévia' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Confirmar envio' })).toBeInTheDocument())
    expect(n).toBe(2)
    expect(screen.queryByLabelText('Resultado do envio')).toBeNull()
  })

  it('a changed text after the preview needs a new preview ("Voltar e editar")', async () => {
    serveDialog()
    vi.mocked(axios.post).mockResolvedValue({ data: PREVIEW() })
    open()
    await toPreview()
    fireEvent.click(screen.getByRole('button', { name: 'Voltar e editar' }))
    fireEvent.change(screen.getByRole('textbox', { name: /Comentário/ }), { target: { value: 'outro texto' } })
    expect(screen.queryByRole('button', { name: 'Confirmar envio' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Revisar envio' }))
    await screen.findByRole('button', { name: 'Confirmar envio' })
    expect(posts().filter((p) => p.url.endsWith('/erp/preview'))).toHaveLength(2)
    expect(posts()[1].body.content).toBe('outro texto')
  })

  it('no linked ticket: says so and cannot review', async () => {
    world.tickets = () => ({ data: page([row('100')], { scope: 'group' }) })
    serve()
    open()
    expect(await screen.findByText(/Nenhum assunto deste grupo tem chamado vinculado/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Revisar envio' })).toBeDisabled()
  })
})
