import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import axios from 'axios'
import { GroupSubjectsSection } from '../components/inbox/GroupSubjectsPanel'
import SubjectLinkDialog from '../components/inbox/SubjectLinkDialog'
import ReplyObligationsPanel from '../components/inbox/ReplyObligationsPanel'
import { renderAt, setSession } from './testUtils'

// Group operations F5 (ADR-0062) UI. Mocked axios only: no backend here.
vi.mock('axios')

const CONV = 'g-1'
const SLA_NONE = { state: 'none', reason: 'no_policy' }
const subj = (id: string, over: Record<string, unknown> = {}) => ({
  id, case_number: `OC-${id}`, title: `Assunto ${id}`, status: 'open', priority: 'normal', opened_at: '2026-12-20T10:00:00Z', reopen_count: 0, version: 4,
  evidence_count: 2, open_reply_obligations: 1, sla: SLA_NONE, ...over,
})
const can = () => true

let subjects: unknown[] = []
let denied = false
let gets = 0
function serve(extra: (url: string) => unknown | undefined = () => undefined) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    const x = extra(url)
    if (x !== undefined) return x as never
    if (url.endsWith('/subjects')) {
      gets += 1
      if (denied) return Promise.reject({ response: { status: 403 } })
      return { data: { items: subjects } }
    }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
  subjects = []
  denied = false
  gets = 0
})

describe('Assuntos section', () => {
  it('does not render at all when the switch is off (403)', async () => {
    denied = true
    serve()
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    await waitFor(() => expect(gets).toBe(1))
    await waitFor(() => expect(screen.queryByText('Assuntos')).toBeNull())
    expect(screen.queryByText(/Carregando assuntos/)).toBeNull()
  })

  it('shows the SLA seal in words, counts, and nothing for "none"', async () => {
    subjects = [subj('A', { sla: { state: 'breached', sla_due_at: '2026-12-20T12:00:00Z' } }), subj('B')]
    serve()
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    const a = (await screen.findByText('Assunto A')).closest('li') as HTMLElement
    const b = screen.getByText('Assunto B').closest('li') as HTMLElement
    expect(within(a).getByText(/SLA: Vencido/)).toBeInTheDocument()
    expect(within(a).getByText('2 evidências')).toBeInTheDocument()
    expect(within(a).getByText('1 resposta pendente')).toBeInTheDocument()
    expect(within(b).queryByText(/SLA:/)).toBeNull()
  })

  it('has the empty state and the resolved filter', async () => {
    subjects = [subj('R', { status: 'resolved' })]
    serve()
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    expect(await screen.findByText('Nenhum assunto aberto neste grupo.', { exact: false })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /Resolvidos \(1\)/ }))
    expect(screen.getByText('Assunto R')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reabrir assunto OC-R' })).toBeInTheDocument()
  })

  it('resolve: the obligations box is unchecked by default and the payload omits it; only subject A is sent', async () => {
    subjects = [subj('A'), subj('B')]
    serve()
    vi.mocked(axios.post).mockResolvedValue({ data: {} })
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    await screen.findByText('Assunto A')
    fireEvent.click(screen.getByRole('button', { name: 'Resolver assunto OC-A' }))
    const form = screen.getByRole('form', { name: 'Resolver OC-A' })
    const box = within(form).getByRole('checkbox', { name: /Também dar baixa nas respostas pendentes deste assunto/ })
    expect(box).not.toBeChecked()
    fireEvent.change(within(form).getByRole('textbox'), { target: { value: 'Resolvido por telefone' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Confirmar resolução' }))
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1))
    const [url, body, cfg] = vi.mocked(axios.post).mock.calls[0] as [string, Record<string, unknown>, { headers: Record<string, string> }]
    expect(url).toMatch(/\/service-cases\/A\/status$/)
    expect(body).toEqual({ status: 'resolved', resolution: 'Resolvido por telefone' })
    expect(cfg.headers['If-Match']).toBe('"4"')
  })

  it('resolve with the box ticked sends resolve_obligations', async () => {
    subjects = [subj('A')]
    serve()
    vi.mocked(axios.post).mockResolvedValue({ data: {} })
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    await screen.findByText('Assunto A')
    fireEvent.click(screen.getByRole('button', { name: 'Resolver assunto OC-A' }))
    const form = screen.getByRole('form', { name: 'Resolver OC-A' })
    fireEvent.click(within(form).getByRole('checkbox'))
    fireEvent.change(within(form).getByRole('textbox'), { target: { value: 'ok' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Confirmar resolução' }))
    await waitFor(() => expect(axios.post).toHaveBeenCalled())
    expect(vi.mocked(axios.post).mock.calls[0][1]).toEqual({ status: 'resolved', resolution: 'ok', resolve_obligations: true })
  })

  it('after resolving A, B stays open on screen (the list is read again from the server)', async () => {
    subjects = [subj('A'), subj('B')]
    serve()
    vi.mocked(axios.post).mockImplementation(async () => {
      subjects = [subj('A', { status: 'resolved', version: 5 }), subj('B')]
      return { data: {} }
    })
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    await screen.findByText('Assunto A')
    fireEvent.click(screen.getByRole('button', { name: 'Resolver assunto OC-A' }))
    const form = screen.getByRole('form', { name: 'Resolver OC-A' })
    fireEvent.change(within(form).getByRole('textbox'), { target: { value: 'feito' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Confirmar resolução' }))
    await waitFor(() => expect(screen.queryByText('Assunto A')).toBeNull())
    expect(screen.getByText('Assunto B')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Abertos \(1\)/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Resolver assunto OC-B' })).toBeInTheDocument()
  })

  it('409/412 reloads the list and warns', async () => {
    subjects = [subj('A')]
    serve()
    vi.mocked(axios.post).mockRejectedValue({ response: { status: 412 } })
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    await screen.findByText('Assunto A')
    fireEvent.click(screen.getByRole('button', { name: 'Resolver assunto OC-A' }))
    const form = screen.getByRole('form', { name: 'Resolver OC-A' })
    fireEvent.change(within(form).getByRole('textbox'), { target: { value: 'feito' } })
    fireEvent.click(within(form).getByRole('button', { name: 'Confirmar resolução' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/alterado por outra pessoa/)
    await waitFor(() => expect(gets).toBe(2))
  })

  it('classifies as informative with a PATCH carrying the version', async () => {
    subjects = [subj('A')]
    serve()
    vi.mocked(axios.patch).mockResolvedValue({ data: {} })
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    await screen.findByText('Assunto A')
    fireEvent.change(screen.getByLabelText('Classificar assunto OC-A'), { target: { value: 'informative' } })
    await waitFor(() => expect(axios.patch).toHaveBeenCalled())
    const [url, body, cfg] = vi.mocked(axios.patch).mock.calls[0] as [string, unknown, { headers: Record<string, string> }]
    expect(url).toMatch(/\/service-cases\/A$/)
    expect(body).toEqual({ classification: 'informative' })
    expect(cfg.headers['If-Match']).toBe('"4"')
  })

  it('hides resolve/reopen/classify from someone without the permissions', async () => {
    subjects = [subj('A')]
    serve()
    renderAt(<GroupSubjectsSection conversationId={CONV} can={() => false} />)
    await screen.findByText('Assunto A')
    expect(screen.queryByRole('button', { name: /Resolver assunto/ })).toBeNull()
    expect(screen.queryByLabelText(/Classificar assunto/)).toBeNull()
  })

  it('lists evidence, offers removal (not for the origin) and says when the message is not loaded', async () => {
    subjects = [subj('A')]
    serve((url) => url.endsWith('/subjects/A/evidence')
      ? { data: { items: [
        { service_case_id: 'A', message_id: 'm1', relation: 'origin', created_at: '2026-12-20T10:00:00Z', message_created_at: '2026-12-20T09:59:00Z', direction: 'inbound' },
        { service_case_id: 'A', message_id: 'm2', relation: 'evidence', created_at: '2026-12-20T10:01:00Z', message_created_at: '2026-12-20T10:00:00Z', direction: 'inbound' },
      ] } }
      : undefined)
    vi.mocked(axios.delete).mockResolvedValue({ data: undefined })
    renderAt(<GroupSubjectsSection conversationId={CONV} can={can} />)
    fireEvent.click(await screen.findByRole('button', { name: '2 evidências' }))
    const list = await screen.findByRole('list', { name: 'Evidências de OC-A' })
    expect(within(list).getAllByRole('button', { name: /Remover evidência/ })).toHaveLength(1)
    fireEvent.click(within(list).getAllByRole('button', { name: /Ver na conversa/ })[0])
    expect(await screen.findByRole('status')).toHaveTextContent(/não está carregada na tela/)
    fireEvent.click(within(list).getByRole('button', { name: /Remover evidência/ }))
    await waitFor(() => expect(axios.delete).toHaveBeenCalled())
    expect(vi.mocked(axios.delete).mock.calls[0][0]).toMatch(/\/subjects\/A\/evidence\/m2$/)
  })
})

describe('SubjectLinkDialog', () => {
  it('a message already in A and B shows both ticked and locked, and linking C adds only C', async () => {
    subjects = [subj('A'), subj('B'), subj('C')]
    serve((url) => url.endsWith('/messages/m1/subjects') ? { data: { items: [subj('A'), subj('B')] } } : undefined)
    vi.mocked(axios.post).mockResolvedValue({ data: {} })
    const onLinked = vi.fn()
    renderAt(<SubjectLinkDialog conversationId={CONV} messageIds={['m1']} onClose={vi.fn()} onLinked={onLinked} />)
    const a = await screen.findByRole('checkbox', { name: /OC-A/ })
    expect(a).toBeChecked()
    expect(a).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: /OC-B/ })).toBeDisabled()
    const c = screen.getByRole('checkbox', { name: /OC-C/ })
    expect(c).not.toBeChecked()
    fireEvent.click(c)
    fireEvent.click(screen.getByRole('button', { name: 'Vincular' }))
    await waitFor(() => expect(onLinked).toHaveBeenCalled())
    expect(axios.post).toHaveBeenCalledTimes(1)
    const [url, body] = vi.mocked(axios.post).mock.calls[0] as [string, unknown]
    expect(url).toMatch(/\/subjects\/C\/evidence$/)
    expect(body).toEqual({ message_id: 'm1', relation: 'evidence' })
  })

  it('selection of several messages links all of them to the chosen subject, without a per-message lookup', async () => {
    subjects = [subj('A')]
    serve()
    vi.mocked(axios.post).mockResolvedValue({ data: {} })
    const onLinked = vi.fn()
    renderAt(<SubjectLinkDialog conversationId={CONV} messageIds={['m1', 'm2', 'm3']} onClose={vi.fn()} onLinked={onLinked} />)
    expect(await screen.findByRole('dialog', { name: 'Vincular 3 mensagens ao assunto' })).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('checkbox', { name: /OC-A/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Vincular 3 mensagens' }))
    await waitFor(() => expect(onLinked).toHaveBeenCalledWith('3 mensagens vinculadas ao assunto.'))
    expect(axios.post).toHaveBeenCalledTimes(3)
    expect(vi.mocked(axios.get).mock.calls.some((c) => String(c[0]).includes('/messages/'))).toBe(false)
  })

  it('reports a partial failure instead of claiming success', async () => {
    subjects = [subj('A')]
    serve()
    vi.mocked(axios.post).mockResolvedValueOnce({ data: {} }).mockRejectedValueOnce({ response: { status: 409 } })
    const onLinked = vi.fn()
    renderAt(<SubjectLinkDialog conversationId={CONV} messageIds={['m1', 'm2']} onClose={vi.fn()} onLinked={onLinked} />)
    fireEvent.click(await screen.findByRole('checkbox', { name: /OC-A/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Vincular 2 mensagens' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/1 de 2 vínculos feitos/)
    expect(onLinked).not.toHaveBeenCalled()
  })
})

describe('ReplyObligationsPanel with subjects', () => {
  const OBL = { id: 'o-1', conversation_id: CONV, status: 'open', reopen_count: 0, version: 7, created_at: '2026-12-20T10:00:00Z', updated_at: '2026-12-20T10:00:00Z' }

  it('links an obligation to a subject with its own version and shows the subject name', async () => {
    subjects = [subj('A')]
    serve((url) => url.endsWith('/reply-obligations') ? { data: { items: [OBL] } } : undefined)
    vi.mocked(axios.patch).mockResolvedValue({ data: {} })
    renderAt(<ReplyObligationsPanel conversationId={CONV} canTriage />)
    const select = await screen.findByLabelText('Vincular resposta pendente a um assunto')
    await waitFor(() => expect(within(select).getByRole('option', { name: /OC-A/ })).toBeInTheDocument())
    fireEvent.change(select, { target: { value: 'A' } })
    await waitFor(() => expect(axios.patch).toHaveBeenCalled())
    const [url, body] = vi.mocked(axios.patch).mock.calls[0] as [string, unknown]
    expect(url).toMatch(/\/reply-obligations\/o-1$/)
    expect(body).toEqual({ version: 7, service_case_id: 'A' })
  })

  it('names the linked subject of a resolved obligation and has no picker when subjects are off', async () => {
    subjects = [subj('A')]
    serve((url) => url.endsWith('/reply-obligations') ? { data: { items: [{ ...OBL, status: 'resolved', service_case_id: 'A' }] } } : undefined)
    const { unmount } = renderAt(<ReplyObligationsPanel conversationId={CONV} canTriage />)
    expect(await screen.findByText('Assunto: Assunto A')).toBeInTheDocument()
    unmount()
    denied = true
    renderAt(<ReplyObligationsPanel conversationId={CONV} canTriage />)
    await screen.findByText('Resolvida')
    expect(screen.queryByLabelText('Vincular resposta pendente a um assunto')).toBeNull()
  })
})
