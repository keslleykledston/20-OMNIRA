import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import axios from 'axios'
import CopilotPanel from '../components/copilot/CopilotPanel'
import { requestCopilotFocus } from '../lib/copilotFocus'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')
vi.mock('../lib/useAccess', () => ({ useAccess: () => ({ can: (permission: string) => permission === 'ticket.read' || permission === 'ticket.create', isLoading: false }) }))
vi.mock('../components/inbox/ContextPane', () => ({ default: () => <div>Detalhes existentes</div> }))
vi.mock('../components/service/ServiceSessionPanel', () => ({ default: () => <div>Protocolo existente</div> }))

const A = 'conversation-a'
const B = 'conversation-b'
const promptMessage = { id: 'answer-1', role: 'assistant', text: 'Resposta [SINTÉTICA]', created_at: '2026-01-01T00:00:00Z', sources: [{ kind: 'message', ref: 'm-1', label: 'Mensagem [SINTÉTICA]', consulted_at: '', trust: 'reported' }], uncertainty: 'none' }
const proposal = { id: 'p-1', kind: 'new_ticket', state: 'proposed', company_id: 'company-1', summary: 'Abrir chamado [SINTÉTICO]', payload: { title: 'Falha [SINTÉTICA]' }, payload_hash: 'hash-1234567890', attachments: [], visibility: null, expires_at: '2026-01-01T01:00:00Z' }

function mockBase() {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith(`/inbox/conversations/${A}`) || url.endsWith(`/inbox/conversations/${B}`)) return { data: { contact_name: `[SINTÉTICO] ${url.endsWith(A) ? 'Ana' : 'Bia'}`, status: 'open' } }
    if (url.endsWith('/service-session')) return { data: { protocol: 'AT-1', status: 'in_progress', customer_id: null } }
    if (url.endsWith('/context-view')) return { data: { analysis_state: 'none', summary: '', stale: false, topics: [], pending_actions: [], suggestions: [] } }
    if (url.endsWith('/topics')) return { data: { items: [] } }
    if (url.endsWith('/copilot/status')) return { data: { state: 'ok', modalities: ['text'], video_on_demand: false } }
    if (url.endsWith('/copilot/session')) return { data: { session_id: 'session-1', company_id: '', messages: [], proposals: [] } }
    if (url.endsWith('/crm/tickets')) return { data: { state: 'ok', company: { id: 'company-1', name: '[SINTÉTICO] Empresa A' }, items: [], page: 1, page_size: 20, has_more: false, total: 0, q_scope: 'page', fetched_at: '', stale: false } }
    return Promise.reject({ response: { status: 404, data: { code: 'not_found' } } })
  })
  vi.mocked(axios.post).mockImplementation(async (url: string) => {
    if (url.endsWith('/copilot/messages')) return { data: { message: promptMessage, proposals: [proposal], state: 'ok' } }
    if (url.endsWith('/proposals/p-1/confirm')) return { data: { proposal: { ...proposal, state: 'done' } } }
    return { data: {} }
  })
}
function renderPanel(conversationId = A, draftKey = 'tenant:member:conversation-a') { return renderAt(<CopilotPanel conversationId={conversationId} draftKey={draftKey} />, '/') }

beforeEach(() => { vi.resetAllMocks(); localStorage.clear(); setSession(); mockBase() })

describe('CopilotPanel', () => {
  it('offers exactly the three contracted tabs and loads context by default', async () => {
    renderPanel()
    await screen.findByText('[SINTÉTICO] Ana · Empresa não selecionada')
    expect(screen.getByText('Operação: membro do Tenant')).toBeInTheDocument()
    expect(screen.getByRole('tablist', { name: 'OMNIRA Copilot' }).querySelectorAll('[role="tab"]')).toHaveLength(3)
    expect(screen.getByRole('tab', { name: 'Contexto' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('Resumo operacional')).toBeInTheDocument()
    expect(screen.getByText('Assistência privada — não vai ao WhatsApp')).toBeInTheDocument()
  })

  it('changes to Copiloto on send, renders sources and requires confirmation for a proposal', async () => {
    renderPanel()
    await screen.findByText('[SINTÉTICO] Ana · Empresa não selecionada')
    fireEvent.click(screen.getByRole('tab', { name: 'Copiloto' }))
    fireEvent.change(screen.getByLabelText('Assistência privada — não vai ao WhatsApp'), { target: { value: 'O que aconteceu?' } })
    fireEvent.click(screen.getByRole('button', { name: 'Perguntar ao Copiloto' }))
    expect(await screen.findByText('Resposta [SINTÉTICA]')).toBeInTheDocument()
    expect(screen.getByText('Mensagem [SINTÉTICA] · Relatado')).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Proposta de ação' })).toBeInTheDocument()
    expect(screen.getByText('Ver detalhes')).toBeInTheDocument()
    expect(screen.queryByText(/hash-[\da-z]+/i)).not.toBeInTheDocument()
    vi.stubGlobal('confirm', vi.fn(() => true))
    fireEvent.click(screen.getByRole('button', { name: 'Confirmar' }))
    await waitFor(() => expect(axios.post).toHaveBeenCalledWith(expect.stringContaining('/proposals/p-1/confirm'), { payload_hash: 'hash-1234567890', client_request_id: expect.any(String), company_id: expect.any(String) }, expect.anything()))
  })

  it('discards a Copilot response that arrives after switching conversation', async () => {
    let resolveSend!: (value: any) => void
    vi.mocked(axios.post).mockImplementationOnce(() => new Promise((resolve) => { resolveSend = resolve }))
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const view = render(<QueryClientProvider client={queryClient}><CopilotPanel conversationId={A} draftKey="tenant:member:conversation-a" /></QueryClientProvider>)
    await screen.findByText('[SINTÉTICO] Ana · Empresa não selecionada')
    fireEvent.click(screen.getByRole('tab', { name: 'Copiloto' }))
    fireEvent.change(screen.getByLabelText('Assistência privada — não vai ao WhatsApp'), { target: { value: 'Pergunta antiga' } })
    fireEvent.click(screen.getByRole('button', { name: 'Perguntar ao Copiloto' }))
    view.rerender(<QueryClientProvider client={queryClient}><CopilotPanel conversationId={B} draftKey="tenant:member:conversation-b" /></QueryClientProvider>)
    await screen.findByText(/\[SINTÉTICO\] Bia/)
    resolveSend({ data: { message: { ...promptMessage, text: 'RESPOSTA ATRASADA' }, proposals: [], state: 'ok' } })
    await waitFor(() => expect(screen.queryByText('RESPOSTA ATRASADA')).not.toBeInTheDocument())
  })

  it('renders explicit CRM failure state without blocking Contexto', async () => {
    vi.mocked(axios.get).mockImplementation(async (url: string) => {
      if (url.endsWith(`/inbox/conversations/${A}`)) return { data: { contact_name: '[SINTÉTICO] Ana' } }
      if (url.endsWith('/service-session')) return Promise.reject({ response: { status: 404 } })
      if (url.endsWith('/context-view')) return { data: { summary: '', topics: [], stale: false } }
      if (url.endsWith('/topics')) return { data: { items: [] } }
      if (url.endsWith('/crm/tickets')) return Promise.reject({ response: { status: 503, data: { code: 'crm_unavailable' } } })
      if (url.endsWith('/copilot/status')) return { data: { state: 'disabled', modalities: [], video_on_demand: false } }
      if (url.endsWith('/copilot/session')) return { data: { session_id: '', company_id: '', messages: [], proposals: [] } }
      return Promise.reject({ response: { status: 404 } })
    })
    renderPanel()
    await screen.findByText('[SINTÉTICO] Ana · Empresa não selecionada')
    fireEvent.click(screen.getByRole('tab', { name: 'Chamados' }))
    expect(await screen.findByText(/CRM indisponível/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: 'Copiloto' }))
    expect(await screen.findByText(/IA desabilitada/)).toBeInTheDocument()
  })

  it('"Analisar com o Copiloto": the file is put in focus (not sent), named on the next question and cleared after it; another attendance is not touched', async () => {
    renderPanel()
    await screen.findByText('[SINTÉTICO] Ana · Empresa não selecionada')
    // an event for ANOTHER attendance is not taken
    expect(requestCopilotFocus(B, 'media-other')).toBe(false)
    expect(screen.queryByLabelText('Arquivos em foco')).not.toBeInTheDocument()
    let handled = false
    act(() => { handled = requestCopilotFocus(A, 'media-1') })
    expect(handled).toBe(true)
    expect(screen.getByRole('tab', { name: 'Copiloto' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByLabelText('Arquivos em foco')).toBeInTheDocument()
    expect(axios.post).not.toHaveBeenCalled() // nothing is sent by pointing at a file
    fireEvent.click(screen.getByRole('button', { name: 'Perguntar ao Copiloto' }))
    await screen.findByText('Resposta [SINTÉTICA]')
    const sent = vi.mocked(axios.post).mock.calls.find(([url]) => String(url).endsWith('/copilot/messages'))
    expect(sent?.[1]).toMatchObject({ focus_message_ids: ['media-1'] })
    expect(screen.queryByLabelText('Arquivos em foco')).not.toBeInTheDocument()
  })
})
