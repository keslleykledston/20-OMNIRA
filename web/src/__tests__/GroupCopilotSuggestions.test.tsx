import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import axios from 'axios'
import { GroupCopilotSection } from '../components/inbox/GroupCopilotPanel'
import { GroupSubjectsSection } from '../components/inbox/GroupSubjectsPanel'
import { composerKey } from '../lib/groupCopilot'
import { getComposerDraft, setComposerDraft } from '../components/inbox/MessageComposer'
import { renderAtWithClient, setSession, TENANT } from './testUtils'

// Group operations F7 UI: the copilot's suggestions. Mocked axios only: no backend, no AI.
vi.mock('axios')

const G1 = 'g-1'
const G2 = 'g-2'
const can = () => true
const MSG = (id: string, body: string, over: Record<string, unknown> = {}) => ({ id, conversation_id: G1, body, direction: 'inbound', status: 'received', created_at: '2026-12-20T10:00:00Z', author_name: 'Cliente Ana', ...over })
const sug = (id: string, kind: string, over: Record<string, unknown> = {}) => ({
  id, conversation_id: G1, kind, status: 'proposed', evidence_message_ids: ['m1'], confidence: 'high', version: 1, created_at: '2026-12-20T10:05:00Z', ...over,
})
const subj = (id: string) => ({ id, case_number: `OC-${id}`, title: `Assunto ${id}`, status: 'open', priority: 'normal', opened_at: '2026-12-20T10:00:00Z', reopen_count: 0, version: 1, evidence_count: 0, open_reply_obligations: 0, sla: { state: 'none' } })

let world: { list: (conv: string) => unknown; subjectsStatus?: number }
const calls: string[] = []
function serve() {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    calls.push(url)
    const conv = (url.match(/conversations\/([^/]+)\//) ?? [])[1]
    if (url.endsWith('/copilot/suggestions')) {
      const r = world.list(conv)
      if (r && typeof r === 'object' && 'reject' in r) return Promise.reject((r as { reject: unknown }).reject)
      return { data: { items: r } } as never
    }
    if (url.endsWith('/subjects')) return { data: { items: [subj('A')] } } as never
    if (url.endsWith('/erp/tickets')) return { data: { scope: 'group', state: 'ok', items: [{ external_id: '100', title: 'Chamado 100', status_code: 'open', status_label: 'Aberto', linked: true, linked_elsewhere: false, service_case_id: 'A' }], has_more: false, total: 1, cached: false } } as never
    return Promise.reject({ response: { status: 404 } })
  })
}
const posts = () => vi.mocked(axios.post).mock.calls.map(([u, b]) => ({ url: String(u), body: b as Record<string, unknown> }))

function mount(conv = G1, preload: unknown[] = [MSG('m1', 'Internet fora desde cedo')]) {
  const view = renderAtWithClient(<GroupCopilotSection conversationId={conv} can={can} />)
  view.queryClient.setQueryData(['inbox-messages', TENANT, conv], { pages: [{ items: preload }], pageParams: [''] })
  return view
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
  calls.length = 0
  world = { list: () => [] }
  setComposerDraft(composerKey(G1), '')
})

describe('Sugestões do Copiloto', () => {
  it('is absent when the switch is off (403) and never calls anything else', async () => {
    world.list = () => ({ reject: { response: { status: 403, data: 'forbidden' } } })
    serve()
    mount()
    await waitFor(() => expect(calls.some((c) => c.endsWith('/copilot/suggestions'))).toBe(true))
    await new Promise((r) => setTimeout(r, 30))
    expect(screen.queryByText('Sugestões do Copiloto')).toBeNull()
  })

  it('says what is proposed, labels it as AI, shows the evidence, and nothing was done yet', async () => {
    world.list = () => [sug('s1', 'assign_message', { service_case_id: 'A' })]
    serve()
    mount()
    await screen.findByText(/Vincular 1 mensagem ao assunto OC-A · Assunto A/)
    expect(screen.getByText(/Nada foi feito ainda/)).toBeInTheDocument()
    expect(screen.getByText('Sugestão de IA')).toBeInTheDocument()
    expect(screen.getByText(/Cliente Ana/)).toBeInTheDocument()
    expect(screen.getByText(/Internet fora desde cedo/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Ver na conversa a mensagem de Cliente Ana/ })).toBeInTheDocument()
    expect(posts()).toHaveLength(0)
  })

  it('"Ver na conversa" scrolls to the message already on screen', async () => {
    world.list = () => [sug('s1', 'assign_message', { service_case_id: 'A' })]
    serve()
    const el = document.createElement('div')
    el.id = 'message-m1'
    el.tabIndex = -1
    el.scrollIntoView = vi.fn()
    document.body.appendChild(el)
    mount()
    fireEvent.click(await screen.findByRole('button', { name: /Ver na conversa/ }))
    expect(el.scrollIntoView).toHaveBeenCalled()
    el.remove()
  })

  it('accepting a reply draft puts the text in the composer WITHOUT sending, and keeps what was already typed', async () => {
    world.list = () => [sug('s1', 'reply_draft', { text: 'Olá, já estamos verificando.' })]
    serve()
    vi.mocked(axios.post).mockResolvedValue({ data: { suggestion: sug('s1', 'reply_draft', { status: 'accepted' }), applied: {}, draft: { kind: 'reply_draft', text: 'Olá, já estamos verificando.' } } } as never)
    setComposerDraft(composerKey(G1), 'Já te respondo')
    mount()
    fireEvent.click(await screen.findByRole('button', { name: /Aceitar: Rascunho de resposta/ }))
    await screen.findByText(/nada foi enviado/i)
    expect(getComposerDraft(composerKey(G1))).toBe('Já te respondo\n\nOlá, já estamos verificando.')
    expect(posts().map((p) => p.url.split('/').slice(-2).join('/'))).toEqual(['s1/accept']) // no message POST
  })

  it('accepting a comment draft opens the ERP preview dialog with the text and sends nothing', async () => {
    world.list = () => [sug('s1', 'case_comment_draft', { service_case_id: 'A', external_ticket_id: '100', text: 'Cliente confirmou queda.' })]
    serve()
    vi.mocked(axios.post).mockResolvedValue({ data: { suggestion: sug('s1', 'case_comment_draft', { status: 'accepted' }), applied: {}, draft: { kind: 'case_comment_draft', text: 'Cliente confirmou queda.', service_case_id: 'A', external_ticket_id: '100' } } } as never)
    mount()
    fireEvent.click(await screen.findByRole('button', { name: /Aceitar: Rascunho de comentário/ }))
    const dlg = await screen.findByRole('dialog')
    await within(dlg).findByRole('button', { name: 'Revisar envio' })
    expect((within(dlg).getByDisplayValue('Cliente confirmou queda.') as HTMLTextAreaElement).value).toBe('Cliente confirmou queda.')
    expect(posts().map((p) => p.url.split('/').slice(-2).join('/'))).toEqual(['s1/accept']) // no preview, no send yet
  })

  it('superseded (409): says so, applies nothing and reloads the list', async () => {
    let n = 0
    world.list = () => (n++ === 0 ? [sug('s1', 'assign_message', { service_case_id: 'A' })] : [])
    serve()
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 409, data: { code: 'superseded' } } })
    mount()
    fireEvent.click(await screen.findByRole('button', { name: /Aceitar: Vincular/ }))
    await screen.findByText('A situação mudou depois desta sugestão; ela foi arquivada. Nada foi aplicado.')
    await screen.findByText('Nenhuma sugestão no momento.')
    expect(calls.filter((c) => c.endsWith('/copilot/suggestions')).length).toBe(2)
  })

  it('subject_needs_session: explains and offers no accept button that would fail again', async () => {
    world.list = () => [sug('s1', 'new_subject', { title: 'Queda de link' })]
    serve()
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 409, data: { code: 'subject_needs_session' } } })
    mount()
    fireEvent.click(await screen.findByRole('button', { name: /Aceitar: Novo assunto/ }))
    await waitFor(() => expect(screen.getAllByText(/exige um atendimento ativo/).length).toBeGreaterThan(0))
    expect(screen.queryByRole('button', { name: /Aceitar: Novo assunto/ })).toBeNull()
    expect(screen.getByRole('button', { name: /Descartar: Novo assunto/ })).toBeInTheDocument()
  })

  it('discarding needs a reason; the reason goes to the server and the list reloads', async () => {
    let n = 0
    world.list = () => (n++ === 0 ? [sug('s1', 'reply_obligation')] : [])
    serve()
    vi.mocked(axios.post).mockResolvedValue({ data: sug('s1', 'reply_obligation', { status: 'rejected' }) } as never)
    mount()
    fireEvent.click(await screen.findByRole('button', { name: /Descartar: Marcar resposta/ }))
    const submit = screen.getByRole('button', { name: 'Descartar sugestão' })
    expect(submit).toBeDisabled()
    fireEvent.change(screen.getByLabelText(/Motivo do descarte/), { target: { value: '   ' } })
    expect(submit).toBeDisabled()
    fireEvent.change(screen.getByLabelText(/Motivo do descarte/), { target: { value: 'não é pedido' } })
    fireEvent.click(submit)
    await screen.findByText('Nenhuma sugestão no momento.')
    expect(posts()).toEqual([{ url: expect.stringMatching(/s1\/reject$/), body: { reason: 'não é pedido' } }])
  })

  it('a failing suggestions service does not break the subjects panel next to it', async () => {
    world.list = () => ({ reject: { response: { status: 500 } } })
    serve()
    const view = renderAtWithClient(<><GroupCopilotSection conversationId={G1} can={can} /><GroupSubjectsSection conversationId={G1} can={can} /></>)
    await screen.findByText(/Não foi possível carregar as sugestões agora/)
    expect((await screen.findAllByText(/Assunto A/)).length).toBeGreaterThan(0)
    view.unmount()
  })

  it('a render crash inside the section stays inside it', async () => {
    world.list = () => [sug('s1', 'assign_message', { evidence_message_ids: null })]
    serve()
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {})
    renderAtWithClient(<><GroupCopilotSection conversationId={G1} can={can} /><p>irmão</p></>)
    await screen.findByText(/estão indisponíveis agora/)
    expect(screen.getByText('irmão')).toBeInTheDocument()
    spy.mockRestore()
  })

  it('renders generated and message text literally: no HTML, no markdown, no auto links', async () => {
    const evil = '<script>alert(1)</script> **negrito** [x](http://evil.test) http://evil.test <img src=x onerror=alert(1)>'
    world.list = () => [sug('s1', 'reply_draft', { text: evil, title: evil })]
    serve()
    const { container } = mount(G1, [MSG('m1', evil)])
    await screen.findAllByText(new RegExp(evil.slice(0, 20).replace(/[()<>/]/g, '.')))
    expect(container.querySelector('script')).toBeNull()
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('a')).toBeNull()
    expect(container.querySelector('strong')).toBeNull()
    expect(container.textContent).toContain('**negrito**')
    expect(container.textContent).toContain('<script>alert(1)</script>')
  })

  it("never shows group A's suggestions in group B, and asks for B's own list", async () => {
    world.list = (conv) => (conv === G1 ? [sug('s1', 'reply_draft', { text: 'texto do A' })] : [sug('s2', 'reply_draft', { text: 'texto do B', conversation_id: G2 })])
    serve()
    function Switch() {
      const [c, setC] = useState(G1)
      return <><button onClick={() => setC(G2)}>trocar</button><GroupCopilotSection conversationId={c} can={can} /></>
    }
    renderAtWithClient(<Switch />)
    await screen.findByText('texto do A')
    fireEvent.click(screen.getByText('trocar'))
    await screen.findByText('texto do B')
    expect(screen.queryByText('texto do A')).toBeNull()
    expect(calls.filter((c) => c.endsWith('/copilot/suggestions')).map((c) => c.match(/conversations\/([^/]+)\//)![1])).toEqual([G1, G2])
  })
})
