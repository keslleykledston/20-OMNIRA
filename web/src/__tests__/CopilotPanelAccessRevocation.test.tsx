import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import axios from 'axios'
import CopilotPanel from '../components/copilot/CopilotPanel'
import { dropCopilotStateOfHub } from '../lib/accessRevocation'
import { setSession } from './testUtils'

// HML.04 / CJ27: when the Hub says the person's access changed, the open Copilot panel forgets what it holds IN ITS STATE (session, answers, proposals, the open ticket) and
// discards the answer that is still on its way; the server then decides again what comes back. Before, only the query cache was dropped and a late answer was still rendered.
vi.mock('axios')
vi.mock('../components/inbox/ContextPane', () => ({ default: () => <div>Detalhes do membro</div> }))
vi.mock('../components/inbox/DelegatedContextPane', () => ({ default: () => <div>Cartão delegado</div> }))
vi.mock('../components/service/ServiceSessionPanel', () => ({ default: () => <div>Protocolo</div> }))

const HUB = 'hub-1'
const OTHER_HUB = 'hub-2'
const KEYS = ['conversation.read', 'service.read', 'ticket.read', 'copilot.use']
const answerOf = (text: string) => ({ id: `a-${text}`, role: 'assistant', text, created_at: '2026-01-01T00:00:00Z', sources: [], uncertainty: 'none' })
const proposalOf = (summary: string) => ({ id: `p-${summary}`, kind: 'new_ticket', state: 'proposed', company_id: '', summary, payload: {}, payload_hash: 'hash-1234567890', expires_at: '' })

let statusAnswer: () => { status: number } | undefined = () => undefined

function serve() {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    const u = String(url)
    if (u.includes('/inbox/conversations/') && !u.includes('/context-view')) return { data: { contact_name: 'Contato', status: 'open' } }
    if (u.endsWith('/context-view')) return { data: { analysis_state: 'none', summary: '', stale: false, topics: [], pending_actions: [], suggestions: [] } }
    if (u.endsWith('/copilot/status')) {
      const refused = statusAnswer()
      if (refused) return Promise.reject({ response: { status: refused.status, data: { code: 'not_found' } } })
      return { data: { state: 'ok', modalities: ['text'], video_on_demand: false } }
    }
    if (u.endsWith('/copilot/session')) return { data: { session_id: 's-1', company_id: '', messages: [answerOf('HISTORICO ANTERIOR')], proposals: [proposalOf('PROPOSTA PENDENTE')] } }
    if (u.endsWith('/crm/tickets')) return { data: { state: 'ok', company: { id: 'x', name: 'Empresa' }, items: [], page: 1, page_size: 20, has_more: false, total: 0, q_scope: 'page', fetched_at: '', stale: false } }
    return Promise.reject({ response: { status: 404, data: { code: 'not_found' } } })
  })
}

function mount() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={qc}>
      <CopilotPanel conversationId="c1" draftKey="hub:company-a:c1" target={{ hubId: HUB, tenantId: 'company-a' }} can={(k) => KEYS.includes(k)} />
    </QueryClientProvider>,
  )
  return { ...view, qc }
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
  statusAnswer = () => undefined
  serve()
})

describe('CopilotPanel — the Hub says the access changed', () => {
  it('forgets the session, the answers and the pending proposals it holds, and discards the answer still on its way', async () => {
    let resolveSend!: (v: unknown) => void
    vi.mocked(axios.post).mockImplementation((url: string) => (String(url).endsWith('/copilot/messages') ? new Promise((r) => { resolveSend = r }) : Promise.resolve({ data: {} })))
    const { qc } = mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    expect(await screen.findByText('HISTORICO ANTERIOR')).toBeInTheDocument()
    expect(screen.getByText('PROPOSTA PENDENTE')).toBeInTheDocument()
    ask('pergunta em voo')
    expect(await screen.findByText('Consultando fontes autorizadas…')).toBeInTheDocument()

    statusAnswer = () => ({ status: 404 }) // the server no longer admits the Copilot for this person
    await act(async () => { await dropCopilotStateOfHub(qc, HUB) })
    await act(async () => { resolveSend({ data: { message: answerOf('RESPOSTA TARDIA'), proposals: [proposalOf('PROPOSTA TARDIA')], state: 'ok' } }) })
    await waitFor(() => expect(screen.queryByText('HISTORICO ANTERIOR')).not.toBeInTheDocument())
    await new Promise((r) => setTimeout(r, 30))
    expect(screen.queryByText('PROPOSTA PENDENTE')).not.toBeInTheDocument()
    expect(screen.queryByText('RESPOSTA TARDIA')).not.toBeInTheDocument()
    expect(screen.queryByText('PROPOSTA TARDIA')).not.toBeInTheDocument()
    expect(screen.queryByText('Consultando fontes autorizadas…')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Perguntar ao Copiloto' })).toBeDisabled() // not admitted: nothing can be asked
  })

  it('asks the server again and shows what it now allows (a change that did not end the access)', async () => {
    vi.mocked(axios.post).mockResolvedValue({ data: {} })
    const { qc } = mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    await screen.findByText('HISTORICO ANTERIOR')
    const before = vi.mocked(axios.get).mock.calls.filter((c) => String(c[0]).endsWith('/copilot/session')).length
    await act(async () => { await dropCopilotStateOfHub(qc, HUB) })
    await waitFor(() => expect(vi.mocked(axios.get).mock.calls.filter((c) => String(c[0]).endsWith('/copilot/session')).length).toBe(before + 1))
    expect(await screen.findByText('HISTORICO ANTERIOR')).toBeInTheDocument() // the server still admits: it comes back from the server, not from memory
  })

  it('does not touch a panel of another Hub', async () => {
    vi.mocked(axios.post).mockResolvedValue({ data: {} })
    const { qc } = mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    await screen.findByText('HISTORICO ANTERIOR')
    const before = vi.mocked(axios.get).mock.calls.filter((c) => String(c[0]).endsWith('/copilot/status')).length
    await act(async () => { await dropCopilotStateOfHub(qc, OTHER_HUB) })
    await new Promise((r) => setTimeout(r, 30))
    expect(vi.mocked(axios.get).mock.calls.filter((c) => String(c[0]).endsWith('/copilot/status')).length).toBe(before)
    expect(screen.getByText('HISTORICO ANTERIOR')).toBeInTheDocument()
  })
  // HML.04: the question on its way is aborted (the server then cancels its own calls); it is not aborted for another Hub, nor without a revocation signal
  it('aborts the question that is on its way when the Hub says the access changed, and only then', async () => {
    vi.mocked(axios.post).mockImplementation(() => new Promise(() => {}))
    const { qc } = mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    await screen.findByText('HISTORICO ANTERIOR')
    ask('pergunta em voo')
    await screen.findByText('Consultando fontes autorizadas…')
    const signal = (vi.mocked(axios.post).mock.calls.find((c) => String(c[0]).endsWith('/copilot/messages'))![2] as { signal?: AbortSignal }).signal
    expect(signal).toBeDefined()
    expect(signal!.aborted).toBe(false)
    await act(async () => { await dropCopilotStateOfHub(qc, OTHER_HUB) })
    expect(signal!.aborted).toBe(false) // another Hub's revocation does not cut this question
    await act(async () => { await dropCopilotStateOfHub(qc, HUB) })
    expect(signal!.aborted).toBe(true)
  })

  it('an aborted question shows no error and leaves the panel usable (the abort is the screen\'s own decision)', async () => {
    vi.mocked(axios.post).mockImplementation((_url: string, _body?: unknown, config?: any) => new Promise((_res, rej) => {
      (config?.signal as AbortSignal | undefined)?.addEventListener('abort', () => rej(Object.assign(new Error('canceled'), { code: 'ERR_CANCELED' })))
    }))
    const { qc } = mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    await screen.findByText('HISTORICO ANTERIOR')
    ask('pergunta em voo')
    await screen.findByText('Consultando fontes autorizadas…')
    await act(async () => { await dropCopilotStateOfHub(qc, HUB) })
    await waitFor(() => expect(screen.queryByText('Consultando fontes autorizadas…')).not.toBeInTheDocument())
    expect(screen.queryByText(/Assistência de IA indisponível/)).not.toBeInTheDocument()
    expect(await screen.findByText('HISTORICO ANTERIOR')).toBeInTheDocument() // reloaded from the server, which still admits
  })
  // Real-Gemini G19: the access is lost while the answer is being prepared; the server refuses it like a stranger (404) and the panel must show no answer and no proposal from that question.
  it('a question refused with 404 because the access was lost shows no answer and keeps no new proposal', async () => {
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 404, data: 'not found' } })
    mount()
    fireEvent.click(await screen.findByRole('tab', { name: 'Copiloto' }))
    await screen.findByText('HISTORICO ANTERIOR')
    ask('pergunta que perde o acesso')
    await waitFor(() => expect(screen.queryByText('Consultando fontes autorizadas…')).not.toBeInTheDocument())
    expect(screen.queryByText('RESPOSTA QUE NÃO DEVE APARECER')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Confirmar' })).not.toBeInTheDocument()
  })
})
