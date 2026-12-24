import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import ConversationListPanel from '../components/inbox/ConversationListPanel'
import ContextPane from '../components/inbox/ContextPane'
import ChatPane from '../components/inbox/ChatPane'
import { renderAt, setSession } from './testUtils'
import type { ConversationCapabilities, ConversationItem, InboxCounts } from '../types/api'

// Group operations F4 (ADR-0062): the screen follows the capabilities the server sends. Mocked axios only: no backend here.
vi.mock('axios')
vi.mock('../hooks/useRealtimeEvents', () => ({ useRealtimeEvents: () => undefined }))

const NO_SESSION: ConversationCapabilities = { can_claim: false, can_transfer: false, can_finalize: false, session_lifecycle: false, can_triage: true, erp_enabled: true }
const GROUP_ID = 'g-1'
const group = (over: Record<string, unknown> = {}) => ({
  id: GROUP_ID, conversation_kind: 'group', wa_group_id: 'wg-1', group_name: 'Suporte ACME', group_account_id: 'acc-1', group_account_name: 'ACME Telecom',
  status: 'open', message_count: 5, contact_name: '', contact_phone: '', capabilities: NO_SESSION, ...over,
})
const PRIVATE_ID = 'p-1'
const priv = (over: Record<string, unknown> = {}) => ({
  id: PRIVATE_ID, conversation_kind: 'customer_service', contact_id: 'c-1', contact_name: 'Fulano', contact_phone: '+5592999990000', status: 'open',
  assigned_to_user_id: 'user-1', ...over,
})
const OBLIGATION = { id: 'o-1', conversation_id: GROUP_ID, status: 'open', reopen_count: 0, version: 3, created_at: '2026-12-20T10:00:00Z', updated_at: '2026-12-20T10:00:00Z', origin_message_id: 'm-1' }
const PERMS = ['service.read', 'service.create', 'service.update', 'service.close', 'conversation.claim', 'conversation.transfer', 'conversation.finalize', 'group.read']

let obligations: unknown[] = []
let obligationGets = 0
function serve(conversations: Record<string, Record<string, unknown>>, counts?: InboxCounts) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    for (const [id, body] of Object.entries(conversations)) {
      if (url.endsWith(`/inbox/conversations/${id}`)) return { data: body }
    }
    if (url.endsWith('/inbox/counts')) return counts ? { data: counts } : Promise.reject({ response: { status: 403 } })
    if (url.endsWith('/reply-obligations')) { obligationGets += 1; return { data: { items: obligations } } }
    if (url.endsWith('/me/access')) return { data: { role_key: 'tenant_agent', permissions: PERMS } }
    if (url.endsWith('/messages')) return { data: { items: [], has_more: false } }
    if (url.endsWith('/service-session')) return Promise.reject({ response: { status: 404 } })
    if (url.endsWith('/service-tasks') || url.endsWith('/service-cases')) return { data: { items: [] } }
    if (url.endsWith('/ticket')) return { data: { local_ticket_id: null, linked: false } }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
  obligations = []
  obligationGets = 0
})

describe('ConversationListPanel — Todos | Individuais | Grupos', () => {
  const base = { conversations: [] as ConversationItem[], selectedId: null, onSelect: vi.fn(), segment: 'all' as const, onSegmentChange: vi.fn(), search: '', onSearchChange: vi.fn(), isLoading: false }

  it('shows no tabs and no unread badge while the server has the views off', () => {
    renderAt(<ConversationListPanel {...base} conversations={[{ ...priv(), updated_at: '2026-12-20T10:00:00Z', unread_count: 4 } as unknown as ConversationItem]} />)
    expect(screen.queryByRole('tablist', { name: 'Tipo de conversa' })).toBeNull()
    expect(screen.queryByLabelText(/não lidas/)).toBeNull()
  })

  it('shows the tabs with server counts, the 99+ badge and keyboard navigation', async () => {
    const counts: InboxCounts = { unit: 'distinct_conversations', scope: 's', features: { unread: true, reply_obligations: true }, views: { all: { unread_conversations: 5, open_reply_obligation_groups: 1 }, group: { unread_conversations: 3, open_reply_obligation_groups: 1 }, private: { unread_conversations: 2, open_reply_obligation_groups: 0 } } }
    const onViewChange = vi.fn()
    renderAt(<ConversationListPanel {...base} viewsEnabled view="all" onViewChange={onViewChange} counts={counts}
      conversations={[{ ...group(), updated_at: '2026-12-20T10:00:00Z', unread_count: 99, unread_capped: true } as unknown as ConversationItem]} />)
    const tablist = screen.getByRole('tablist', { name: 'Tipo de conversa' })
    expect(tablist).toBeInTheDocument()
    expect(screen.getAllByRole('tab', { name: /Todos|Individuais|Grupos/ })).toHaveLength(3)
    expect(screen.getByRole('tab', { name: /Grupos/ })).toHaveAccessibleName(/3 conversas com novidades/)
    // Todos and Grupos each carry their own server number of distinct groups waiting for an answer
    expect(screen.getAllByLabelText('1 grupo aguardando resposta')).toHaveLength(2)
    // the badge carries text, not only color
    expect(screen.getByLabelText('Mais de 99 mensagens não lidas')).toHaveTextContent('99+')
    const todos = screen.getByRole('tab', { name: /Todos/ })
    expect(todos).toHaveAttribute('aria-selected', 'true')
    todos.focus()
    await userEvent.keyboard('{ArrowRight}')
    expect(onViewChange).toHaveBeenCalledWith('private')
  })

  it('keeps the tabs when the counters cannot be read', () => {
    renderAt(<ConversationListPanel {...base} viewsEnabled view="group" onViewChange={vi.fn()} countsError />)
    expect(screen.getByRole('tab', { name: /Grupos/ })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('Contadores indisponíveis agora.')).toBeInTheDocument()
  })
})

describe('ContextPane — adaptive by capabilities', () => {
  it('a group with the session policy on has no claim, transfer or finalize', async () => {
    serve({ [GROUP_ID]: group() })
    renderAt(<ContextPane conversationId={GROUP_ID} />)
    expect(await screen.findByText('Grupo monitorado')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Assumir' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Transferir' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Finalizar atendimento' })).toBeNull()
    expect(screen.queryByText('Protocolo e tarefas')).toBeNull()
  })

  it('an individual conversation keeps every session action', async () => {
    serve({ [PRIVATE_ID]: priv({ assigned_to_user_id: undefined, capabilities: { can_claim: true, can_transfer: true, can_finalize: true, session_lifecycle: true, can_triage: false, erp_enabled: true } }) })
    renderAt(<ContextPane conversationId={PRIVATE_ID} />)
    expect(await screen.findByRole('button', { name: 'Assumir' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Transferir' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Finalizar atendimento' })).toBeInTheDocument()
    expect(screen.queryByText('Respostas pendentes')).toBeNull()
  })

  it('without capabilities (flag off or old backend) it behaves as before', async () => {
    serve({ [PRIVATE_ID]: priv({ assigned_to_user_id: undefined }) })
    renderAt(<ContextPane conversationId={PRIVATE_ID} />)
    expect(await screen.findByRole('button', { name: 'Assumir' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Finalizar atendimento' })).toBeInTheDocument()
  })

  it('a group with no company offers no ERP and says why', async () => {
    serve({ [GROUP_ID]: group({ group_account_id: undefined, group_account_name: undefined, capabilities: { ...NO_SESSION, erp_enabled: false } }) })
    renderAt(<ContextPane conversationId={GROUP_ID} />)
    expect(await screen.findByText('Sem empresa vinculada')).toBeInTheDocument()
    expect(await screen.findByText(/ainda não está vinculado a uma empresa/)).toBeInTheDocument()
    expect(screen.queryByText(/Abrir chamado|Criar chamado/)).toBeNull()
    const urls = vi.mocked(axios.get).mock.calls.map((c) => c[0] as string)
    expect(urls.some((u) => u.includes('/crm/'))).toBe(false)
  })

  it('lists the pending replies and reloads with a notice on a stale version (409)', async () => {
    obligations = [OBLIGATION]
    serve({ [GROUP_ID]: group() })
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 409, data: { code: 'version_conflict' } } })
    renderAt(<ContextPane conversationId={GROUP_ID} />)
    expect(await screen.findByText('Aguardando resposta')).toBeInTheDocument()
    expect(obligationGets).toBe(1)
    fireEvent.click(screen.getByRole('button', { name: 'Resolver resposta pendente' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/alterada por outra pessoa/)
    expect(vi.mocked(axios.post).mock.calls[0][1]).toEqual({ version: 3 })
    await waitFor(() => expect(obligationGets).toBe(2))
  })

  it('the group_session_operation_not_allowed 409 is explained, not shown raw', async () => {
    serve({ [GROUP_ID]: group({ capabilities: { ...NO_SESSION, session_lifecycle: true, can_claim: true, can_transfer: true, can_finalize: true } , assigned_to_user_id: undefined }) })
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 409, data: { code: 'group_session_operation_not_allowed' } } })
    renderAt(<ContextPane conversationId={GROUP_ID} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Assumir' }))
    expect(await screen.findByText(/Grupos não têm atendimento com responsável/)).toBeInTheDocument()
  })
})

describe('ChatPane — switching conversation', () => {
  function Harness() {
    const [id, setId] = useState(GROUP_ID)
    return (
      <>
        <button type="button" onClick={() => setId(PRIVATE_ID)}>trocar</button>
        <ChatPane key={id} conversationId={id} />
      </>
    )
  }

  it('never shows the data of the previous conversation while the next one loads', async () => {
    let release: (v: unknown) => void = () => undefined
    const gate = new Promise((r) => { release = r })
    vi.mocked(axios.get).mockImplementation(async (url: string) => {
      if (url.endsWith(`/inbox/conversations/${GROUP_ID}`)) return { data: group() }
      if (url.endsWith(`/inbox/conversations/${PRIVATE_ID}`)) { await gate; return { data: priv() } }
      if (url.endsWith('/messages')) return { data: { items: [], has_more: false } }
      return Promise.reject({ response: { status: 404 } })
    })
    renderAt(<Harness />)
    expect(await screen.findByText('Suporte ACME')).toBeInTheDocument()
    expect(screen.getByText('Grupo monitorado')).toBeInTheDocument()
    fireEvent.click(screen.getByText('trocar'))
    expect(screen.queryByText('Suporte ACME')).toBeNull()
    expect(screen.queryByText('Grupo monitorado')).toBeNull()
    release(undefined)
    expect(await screen.findByText('Fulano')).toBeInTheDocument()
    expect(screen.queryByText('Grupo monitorado')).toBeNull()
  })

  it('a group with the session policy on has no Assumir/Finalizar in the header', async () => {
    vi.mocked(axios.get).mockImplementation(async (url: string) => {
      if (url.endsWith(`/inbox/conversations/${GROUP_ID}`)) return { data: group() }
      if (url.endsWith('/messages')) return { data: { items: [], has_more: false } }
      return Promise.reject({ response: { status: 404 } })
    })
    renderAt(<ChatPane conversationId={GROUP_ID} />)
    expect(await screen.findByText('Grupo monitorado')).toBeInTheDocument()
    expect(screen.getByText('ACME Telecom')).toBeInTheDocument()
    expect(screen.queryByText('Assumir atendimento')).toBeNull()
    expect(screen.queryByRole('button', { name: /Finalizar/ })).toBeNull()
    expect(screen.queryByText(/Início do atendimento/)).toBeNull()
  })
})
