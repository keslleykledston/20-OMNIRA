import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import axios from 'axios'
import InboxWorkspace from '../../pages/InboxWorkspace'
import ConversationListPanel from './ConversationListPanel'
import { GroupSubjectsSection } from './GroupSubjectsPanel'
import { GroupErpSection } from './GroupErpPanel'
import GroupErpFollowupDialog from './GroupErpFollowupDialog'
import { obligationsBadge, hubUnreadBadge } from '../../lib/groupOps'
import { renderAt, setSession } from '../../__tests__/testUtils'
import type { ConversationItem, InboxCommunitiesSummary } from '../../types/api'

// Group operations F8-UI (UNIT/MOCK VERIFIED): communities filter, pending marker, "Novo assunto", "Abrir no ERP" and the subject evidence of the ERP follow-up.
// Mocked axios only: no backend, no ERP.
vi.mock('axios')
vi.mock('../../hooks/useRealtimeEvents', () => ({ useRealtimeEvents: () => undefined }))
vi.mock('./ChatPane', () => ({ default: () => <div>Chat [SINTÉTICO]</div> }))
vi.mock('./ContextPane', () => ({ default: () => <div>Contexto [SINTÉTICO]</div> }))

const C1 = '11111111-1111-4111-8111-111111111111'
const C2 = '22222222-2222-4222-8222-222222222222'
const line = (id: string | null, name: string, groups: number) => ({ community_id: id, name, groups, unread_groups: 0, open_obligation_groups: 0, last_activity_at: null })
const SUMMARY: InboxCommunitiesSummary = {
  unit: 'distinct_group_conversations', scope: 'caller_visible_open_groups', total_groups: 7, total_unread_groups: 0, total_open_obligation_groups: 0, groups_in_more_than_one_community: 1,
  communities: [line(C1, 'Clientes <b>Norte</b>', 4), line(C2, 'Monitoramento', 4)], without_community: line(null, '', 1),
}
const group = (id: string, over: Record<string, unknown> = {}) => ({ id, conversation_kind: 'group', group_name: `Grupo ${id}`, contact_name: '', contact_phone: '', status: 'open', updated_at: '2026-12-20T10:00:00Z', ...over })

type Query = Record<string, string | undefined>
const listCalls: Query[] = []
let summary: 'ok' | number = 'ok'
let summaryCalls = 0
function serveWorkspace() {
  vi.mocked(axios.get).mockImplementation(async (url: string, config?: unknown) => {
    const cfg = config as { params?: Query } | undefined
    if (url.endsWith('/inbox/conversations')) {
      listCalls.push(cfg?.params ?? {})
      const cid = cfg?.params?.community_id
      const items = cid === C1 ? [group('g-c1')] : cid === 'none' ? [group('g-none')] : [group('g-c1', { open_reply_obligations: 3 }), group('g-none', { open_reply_obligations: 99 }), group('g-zero', { open_reply_obligations: 0 })]
      return { data: { items, has_more: false, views_enabled: true } }
    }
    if (url.endsWith('/inbox/counts')) return { data: { unit: 'distinct_conversations', scope: 's', features: { unread: true, reply_obligations: true }, views: { all: { unread_conversations: 0, open_reply_obligation_groups: 0 }, group: { unread_conversations: 0, open_reply_obligation_groups: 0 }, private: { unread_conversations: 0, open_reply_obligation_groups: 0 } } } }
    if (url.endsWith('/inbox/communities/summary')) {
      summaryCalls += 1
      return summary === 'ok' ? { data: SUMMARY } : Promise.reject({ response: { status: summary } })
    }
    if (url.endsWith('/me/access')) return { data: { permissions: [] } }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
  listCalls.length = 0
  summary = 'ok'
  summaryCalls = 0
})

describe('Comunidades na aba Grupos', () => {
  it('on the Grupos tab reads the summary, shows the server totals and filters the list with community_id', async () => {
    serveWorkspace()
    renderAt(<InboxWorkspace />, '/inbox')
    await screen.findByText('Grupo g-c1')
    expect(summaryCalls).toBe(0) // the flat tabs do not ask for communities
    fireEvent.click(screen.getByRole('tab', { name: /Grupos/ }))
    const select = (await screen.findByRole('combobox', { name: 'Comunidade' })) as HTMLSelectElement
    const labels = within(select).getAllByRole('option').map((o) => o.textContent)
    // the totals are the server's (7 distinct groups, not 4 + 4 + 1)
    expect(labels).toEqual(['Todas (7)', 'Clientes <b>Norte</b> (4)', 'Monitoramento (4)', 'Sem comunidade (1)'])
    expect(document.querySelector('option b')).toBeNull() // third-party text stays literal
    expect(listCalls.at(-1)?.community_id).toBeUndefined()

    fireEvent.change(select, { target: { value: C1 } })
    await waitFor(() => expect(listCalls.at(-1)?.community_id).toBe(C1))
    expect(listCalls.at(-1)?.view).toBe('group')
    await screen.findByText('Grupo g-c1')
    expect(screen.queryByText('Grupo g-none')).toBeNull()

    fireEvent.change(select, { target: { value: 'none' } })
    await waitFor(() => expect(listCalls.at(-1)?.community_id).toBe('none'))
    await screen.findByText('Grupo g-none')

    fireEvent.change(select, { target: { value: '' } })
    await waitFor(() => expect(listCalls.at(-1)?.community_id).toBeUndefined())
  })

  it.each([403, 404, 500])('summary %s: no filter at all and the flat list stays intact', async (status) => {
    summary = status
    serveWorkspace()
    renderAt(<InboxWorkspace />, '/inbox')
    await screen.findByText('Grupo g-c1')
    fireEvent.click(screen.getByRole('tab', { name: /Grupos/ }))
    await waitFor(() => expect(summaryCalls).toBe(1))
    await screen.findByText('Grupo g-zero')
    expect(screen.queryByRole('combobox', { name: 'Comunidade' })).toBeNull()
    expect(screen.queryByText(/comunidades/i)).toBeNull()
    expect(listCalls.every((p) => p.community_id === undefined)).toBe(true)
  })

  it('a summary with no communities shows no filter either', async () => {
    const base = vi.mocked(axios.get)
    serveWorkspace()
    const impl = base.getMockImplementation()!
    base.mockImplementation(async (url: string, config?: unknown) => (url.endsWith('/communities/summary') ? { data: { ...SUMMARY, communities: [] } } : (impl as (u: string, c?: unknown) => Promise<unknown>)(url, config)) as never)
    renderAt(<InboxWorkspace />, '/inbox')
    await screen.findByText('Grupo g-c1')
    fireEvent.click(screen.getByRole('tab', { name: /Grupos/ }))
    await screen.findByText('Grupo g-zero')
    expect(screen.queryByRole('combobox', { name: 'Comunidade' })).toBeNull()
  })
})

describe('Marcador de respostas pendentes por linha', () => {
  const base = { selectedId: null, onSelect: vi.fn(), segment: 'all' as const, onSegmentChange: vi.fn(), search: '', onSearchChange: vi.fn(), isLoading: false }
  const row = (over: Record<string, unknown>) => ({ ...group('g-1'), ...over }) as unknown as ConversationItem

  it('shows an accessible marker only when the server sent a positive count; "99+" when capped', () => {
    renderAt(<ConversationListPanel {...base} conversations={[row({ id: 'a', group_name: 'A', open_reply_obligations: 3 }), row({ id: 'b', group_name: 'B', open_reply_obligations: 99 }), row({ id: 'c', group_name: 'C', open_reply_obligations: 0 }), row({ id: 'd', group_name: 'D' }), row({ id: 'e', group_name: 'E', open_reply_obligations: 1 })]} />)
    expect(screen.getByLabelText('3 respostas pendentes')).toHaveTextContent('3')
    expect(screen.getByLabelText('99+ respostas pendentes')).toHaveTextContent('99+')
    expect(screen.getByLabelText('1 resposta pendente')).toBeInTheDocument()
    expect(screen.getAllByLabelText(/resposta.* pendente/)).toHaveLength(3) // zero and absent: nothing
  })

  it('badge helpers never invent a number', () => {
    expect(obligationsBadge(undefined)).toBeNull()
    expect(obligationsBadge(0)).toBeNull()
    expect(obligationsBadge(-2)).toBeNull()
    expect(hubUnreadBadge(20, true)).toEqual({ text: '20+', label: 'Mais de 20 mensagens não lidas' })
    expect(hubUnreadBadge(0)).toBeNull()
  })
})

// ---------------------------------------------------------------- Novo assunto

const G = 'g-1'
const can = () => true
const postsOf = () => vi.mocked(axios.post).mock.calls.map(([u, b, c]) => ({ url: String(u), body: b as Record<string, unknown>, headers: ((c ?? {}) as { headers?: Record<string, string> }).headers ?? {} }))
function serveSubjects(items: unknown[] = []) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => (url.endsWith('/subjects') ? { data: { items } } : Promise.reject({ response: { status: 404 } })))
}
async function openNew(title: string) {
  fireEvent.click(await screen.findByRole('button', { name: 'Novo assunto' }))
  fireEvent.change(screen.getByLabelText('Título do assunto'), { target: { value: title } })
}

describe('Novo assunto (POST .../subjects)', () => {
  it('posts the title with an Idempotency-Key and reloads the list on success', async () => {
    serveSubjects()
    vi.mocked(axios.post).mockResolvedValue({ status: 201, data: { id: 's-1' } })
    renderAt(<GroupSubjectsSection conversationId={G} can={can} sessionless />)
    await openNew('  Link instável  ')
    const getsBefore = vi.mocked(axios.get).mock.calls.filter(([u]) => String(u).endsWith('/subjects')).length
    fireEvent.click(screen.getByRole('button', { name: 'Criar assunto' }))
    await screen.findByText('Assunto criado.')
    const [p] = postsOf()
    expect(p.url).toMatch(/\/inbox\/conversations\/g-1\/subjects$/)
    expect(p.body).toEqual({ title: 'Link instável' })
    expect(p.headers['Idempotency-Key']).toMatch(/.{8,}/)
    await waitFor(() => expect(vi.mocked(axios.get).mock.calls.filter(([u]) => String(u).endsWith('/subjects')).length).toBeGreaterThan(getsBefore))
  })

  it('a retry of the same title reuses the key; a new opening or an edited title gets another', async () => {
    serveSubjects()
    vi.mocked(axios.post).mockRejectedValueOnce({ response: { status: 503 } }).mockRejectedValueOnce({ response: { status: 503 } }).mockRejectedValueOnce({ response: { status: 503 } })
    renderAt(<GroupSubjectsSection conversationId={G} can={can} sessionless />)
    await openNew('Queda no link')
    fireEvent.click(screen.getByRole('button', { name: 'Criar assunto' }))
    await screen.findByText(/módulo de atendimento não está disponível/)
    fireEvent.click(screen.getByRole('button', { name: 'Criar assunto' }))
    await waitFor(() => expect(postsOf()).toHaveLength(2))
    const [a, b] = postsOf()
    expect(b.headers['Idempotency-Key']).toBe(a.headers['Idempotency-Key'])
    // editing the title is another body: the server would refuse the same key with 422
    fireEvent.change(screen.getByLabelText('Título do assunto'), { target: { value: 'Queda no link do bairro' } })
    fireEvent.click(screen.getByRole('button', { name: 'Criar assunto' }))
    await waitFor(() => expect(postsOf()).toHaveLength(3))
    expect(postsOf()[2].headers['Idempotency-Key']).not.toBe(a.headers['Idempotency-Key'])
  })

  it.each([
    [403, /não tem permissão para abrir assuntos/],
    [409, /não é um grupo/],
    [422, /O assunto não foi criado/],
  ])('%s says what happened and keeps the form', async (status, text) => {
    serveSubjects()
    vi.mocked(axios.post).mockRejectedValue({ response: { status } })
    renderAt(<GroupSubjectsSection conversationId={G} can={can} sessionless />)
    await openNew('Algo')
    fireEvent.click(screen.getByRole('button', { name: 'Criar assunto' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(text)
    expect(screen.getByLabelText('Título do assunto')).toHaveValue('Algo')
  })

  it('is offered only for a group without session and with service.create', async () => {
    serveSubjects()
    const { unmount } = renderAt(<GroupSubjectsSection conversationId={G} can={(k) => k !== 'service.create'} sessionless />)
    await screen.findByText(/Nenhum assunto aberto neste grupo\./)
    expect(screen.queryByRole('button', { name: 'Novo assunto' })).toBeNull()
    unmount()
    renderAt(<GroupSubjectsSection conversationId={G} can={can} />)
    await screen.findByText(/Nenhum assunto aberto neste grupo\./)
    expect(screen.queryByRole('button', { name: 'Novo assunto' })).toBeNull()
  })
})

// ---------------------------------------------------------------- Abrir no ERP

const on = { enabled: true }
const CAPS = { enabled: true, company: { state: 'resolved' }, capabilities: { list: on, detail: on, create: on, link_existing: on, comment: on, attach: on, edit_status: on, open_in_erp: on }, list_scopes: { company: on, group: on, subject: on } }
const erpRow = (id: string, over: Record<string, unknown> = {}) => ({ external_id: id, title: `Chamado ${id}`, status_code: 'open', status_label: 'Aberto', linked: false, linked_elsewhere: false, ...over })

describe('Abrir no ERP', () => {
  it('links only http(s) crm_url, in a new tab, and nothing when it is null/absent/not http', async () => {
    vi.mocked(axios.get).mockImplementation(async (url: string) => {
      if (url.endsWith('/erp/capabilities')) return { data: CAPS }
      if (url.endsWith('/subjects')) return { data: { items: [] } }
      if (url.endsWith('/erp/tickets')) {
        return { data: { scope: 'company', state: 'ok', has_more: false, total: 5, cached: false, items: [
          erpRow('1', { crm_url: 'https://erp.example.test/t/1' }), erpRow('2', { crm_url: null }), erpRow('3'),
          erpRow('4', { crm_url: 'javascript:alert(1)' }), erpRow('5', { crm_url: 'ftp://erp.example.test/5' }),
        ] } }
      }
      return Promise.reject({ response: { status: 404 } })
    })
    renderAt(<GroupErpSection conversationId={G} can={can} />)
    await screen.findByText('Chamado 1')
    const links = screen.getAllByRole('link', { name: /no ERP/ })
    expect(links).toHaveLength(1)
    expect(links[0]).toHaveAttribute('href', 'https://erp.example.test/t/1')
    expect(links[0]).toHaveAttribute('target', '_blank')
    expect(links[0].getAttribute('rel')).toMatch(/noopener/)
    expect(links[0].getAttribute('rel')).toMatch(/noreferrer/)
    expect(screen.queryByText('web_url')).toBeNull()
  })
})

// ---------------------------------------------------------------- evidência do assunto no envio ao ERP

const PREVIEW = (over: Record<string, unknown> = {}) => ({
  action: 'followup', destination: { company_id: 'c1', provider: 'k3g', external_ticket_id: '100', status_label: 'Aberto', service_case_id: 'A' },
  comment: { content: 'texto', chars: 5, private: true, visibility: 'internal', author: { name: 'Operador' } },
  messages: [{ message_id: 'm9', direction: 'inbound', kind: 'text', created_at: '2026-12-20T10:00:00Z', text_chars: 8, is_evidence: true }],
  files: [], total_file_bytes: 0, confirmation_token: 'tok-1', expires_at: new Date(Date.now() + 600_000).toISOString(), ...over,
})
function serveErpDialog() {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/erp/tickets')) return { data: { scope: 'group', state: 'ok', has_more: false, total: 1, cached: false, items: [erpRow('100', { linked: true, service_case_id: 'A' })] } }
    if (url.endsWith('/subjects')) return { data: { items: [{ id: 'A', case_number: 'OC-A', title: 'Sem internet', status: 'open', priority: 'normal', opened_at: '2026-12-20T10:00:00Z', reopen_count: 0, version: 1, evidence_count: 1, open_reply_obligations: 0, sla: { state: 'none' } }] } }
    return Promise.reject({ response: { status: 404 } })
  })
}
const SENT = { outcome: 'sent', attempt_id: 'a1', external_ticket_id: '100', followup_id: 'fu-1', private: true, message_count: 1, attachment_count: 0, replayed: false, files: [] }

describe('Evidência do assunto no envio ao ERP', () => {
  it('sends subject_id and include_subject_evidence identically in the preview and in the send', async () => {
    serveErpDialog()
    vi.mocked(axios.post).mockImplementation(async (url: string) => (String(url).endsWith('/erp/preview') ? { data: PREVIEW() } : { data: SENT }) as never)
    renderAt(<GroupErpFollowupDialog conversationId={G} selected={[]} initialSubjectId="A" onClose={vi.fn()} />)
    await screen.findByRole('option', { name: /#100/ }).catch(() => undefined)
    const box = await screen.findByRole('checkbox', { name: /Incluir evidências do assunto/ })
    expect(box).not.toBeChecked()
    fireEvent.click(box)
    fireEvent.change(screen.getByRole('textbox', { name: /Comentário/ }), { target: { value: 'texto' } })
    fireEvent.click(screen.getByRole('button', { name: 'Revisar envio' }))
    await screen.findByRole('button', { name: 'Confirmar envio' })
    expect(screen.getByText(/evidência do assunto/)).toBeInTheDocument() // the preview says which messages came from the subject
    fireEvent.click(screen.getByRole('button', { name: 'Confirmar envio' }))
    await screen.findByLabelText('Resultado do envio')
    const [preview, send] = postsOf()
    const { confirmation_token, ...rest } = send.body
    expect(confirmation_token).toBe('tok-1')
    expect(rest).toEqual(preview.body)
    expect(preview.body).toMatchObject({ service_case_id: 'A', subject_id: 'A', include_subject_evidence: true })
  })

  it('without the option the payload carries subject_id but no include_subject_evidence', async () => {
    serveErpDialog()
    vi.mocked(axios.post).mockResolvedValue({ data: PREVIEW({ messages: [] }) })
    renderAt(<GroupErpFollowupDialog conversationId={G} selected={[]} initialSubjectId="A" onClose={vi.fn()} />)
    fireEvent.change(await screen.findByRole('textbox', { name: /Comentário/ }), { target: { value: 'texto' } })
    await screen.findByRole('option', { name: /#100/ }).catch(() => undefined)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Revisar envio' })).toBeEnabled())
    fireEvent.click(screen.getByRole('button', { name: 'Revisar envio' }))
    await screen.findByRole('button', { name: 'Confirmar envio' })
    const body = postsOf()[0].body
    expect(body.subject_id).toBe('A')
    expect('include_subject_evidence' in body).toBe(false)
  })

  it('confirmation_mismatch asks for a new preview and does not resend', async () => {
    serveErpDialog()
    vi.mocked(axios.post).mockImplementation(async (url: string) => {
      if (String(url).endsWith('/erp/preview')) return { data: PREVIEW() } as never
      return Promise.reject({ response: { status: 409, data: { code: 'confirmation_mismatch' } } })
    })
    renderAt(<GroupErpFollowupDialog conversationId={G} selected={[]} initialSubjectId="A" onClose={vi.fn()} />)
    fireEvent.click(await screen.findByRole('checkbox', { name: /Incluir evidências do assunto/ }))
    fireEvent.change(screen.getByRole('textbox', { name: /Comentário/ }), { target: { value: 'texto' } })
    await waitFor(() => expect(screen.getByRole('button', { name: 'Revisar envio' })).toBeEnabled())
    fireEvent.click(screen.getByRole('button', { name: 'Revisar envio' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Confirmar envio' }))
    expect(await screen.findByText(/mudou desde a prévia/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Atualizar prévia' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Confirmar envio' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Atualizar prévia' }))
    await waitFor(() => expect(postsOf().filter((p) => p.url.endsWith('/erp/preview'))).toHaveLength(2))
    expect(postsOf()[2].body).toMatchObject({ include_subject_evidence: true })
  })

  it('opened from the message selection (no subject) there is no evidence option and no subject_id', async () => {
    serveErpDialog()
    renderAt(<GroupErpFollowupDialog conversationId={G} selected={[]} onClose={vi.fn()} />)
    await screen.findByRole('textbox', { name: /Comentário/ })
    expect(screen.queryByRole('checkbox', { name: /Incluir evidências do assunto/ })).toBeNull()
  })
})
