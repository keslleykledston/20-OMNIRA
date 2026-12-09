import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import ServiceSessionPanel from '../components/service/ServiceSessionPanel'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')

const CONV = 'c-1'
const session = (over: Record<string, unknown> = {}) => ({
  id: 's-1', protocol: 'KTG-1005', external_protocol: null, conversation_id: CONV, contact_id: 'ct-1', customer_id: null, queue_id: null, category_id: null, status: 'in_progress',
  resolution_code: null, resolution_note: '', origin_channel: 'whatsapp', opened_at: '2026-10-15T12:00:00Z', closed_at: null, reopen_count: 0, version: 3, ...over,
})
const A = { id: 'acc-a', name: 'Alfa Telecom', is_primary: true }
const B = { id: 'acc-b', name: 'Beta Redes', is_primary: false }
const ALL = () => true

function serve(opts: { session: unknown; customers?: unknown[]; accounts?: unknown[] }) {
  vi.mocked(axios.get).mockImplementation(async (url: string, cfg?: any) => {
    if (url.endsWith(`/conversations/${CONV}/service-session`)) return { data: opts.session }
    if (url.endsWith('/contacts/ct-1/service-context')) return { data: { contact_id: 'ct-1', customers: opts.customers ?? [], needs_customer_selection: (opts.customers ?? []).length > 1, selected_customer_id: null } }
    if (url.endsWith('/accounts')) return { data: { items: (opts.accounts ?? []).filter((a: any) => !cfg?.params?.q || a.name.toLowerCase().includes(String(cfg.params.q).toLowerCase())) } }
    if (/\/accounts\/acc-/.test(url)) return { data: (opts.accounts ?? []).find((a: any) => url.endsWith(a.id)) }
    if (url.endsWith('/service-tasks') || url.endsWith('/service-cases')) return { data: { items: [] } }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('Empresa do atendimento (seletor no painel lateral)', () => {
  it('A: a contact with ONE company shows it, without asking for a choice', async () => {
    serve({ session: session({ customer_id: A.id }), customers: [A] })
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    const box = await screen.findByLabelText('Empresa do atendimento', { selector: 'div' })
    expect(await within(box).findByText('Alfa Telecom')).toBeInTheDocument()
    expect(screen.queryByText(/Escolha a empresa deste atendimento/)).toBeNull()
    expect(within(box).queryByRole('combobox')).toBeNull()
  })

  it('B: several companies and none chosen: a discreet notice and a list, primary first; choosing sends PATCH with If-Match', async () => {
    serve({ session: session(), customers: [A, B] })
    vi.mocked(axios.patch).mockResolvedValue({ data: session({ customer_id: B.id, version: 4 }) })
    const user = userEvent.setup()
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    expect(await screen.findByText('Escolha a empresa deste atendimento.')).toBeInTheDocument()
    const select = await screen.findByRole('combobox', { name: 'Empresa do atendimento' })
    expect(within(select).getAllByRole('option').map((o) => o.textContent)).toEqual(['Escolha a empresa', 'Alfa Telecom (principal)', 'Beta Redes'])
    await user.selectOptions(select, B.id)
    await waitFor(() => expect(vi.mocked(axios.patch)).toHaveBeenCalled())
    const [url, body, cfg] = vi.mocked(axios.patch).mock.calls[0] as [string, any, any]
    expect(url).toMatch(/\/service-sessions\/s-1$/)
    expect(body).toEqual({ customer_id: B.id })
    expect(cfg.headers['If-Match']).toBe('"3"')
  })

  it('B: correcting to another linked company replaces the choice', async () => {
    serve({ session: session({ customer_id: A.id }), customers: [A, B] })
    vi.mocked(axios.patch).mockResolvedValue({ data: session({ customer_id: B.id, version: 4 }) })
    const user = userEvent.setup()
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    const select = await screen.findByRole('combobox', { name: 'Empresa do atendimento' })
    expect(select).toHaveValue(A.id)
    expect(screen.queryByText(/Escolha a empresa deste atendimento/)).toBeNull()
    await user.selectOptions(select, B.id)
    await waitFor(() => expect(vi.mocked(axios.patch)).toHaveBeenCalled())
    expect((vi.mocked(axios.patch).mock.calls[0] as any)[1]).toEqual({ customer_id: B.id })
  })

  it('C: a contact with no link searches any company of the tenant by name, with a result limit, and can remove the choice', async () => {
    serve({ session: session(), customers: [], accounts: [{ id: 'acc-z', name: 'Zeta Fibra' }, { id: 'acc-y', name: 'Ypsilon' }] })
    vi.mocked(axios.patch).mockResolvedValue({ data: session({ customer_id: 'acc-z', version: 4 }) })
    const user = userEvent.setup()
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    await user.type(await screen.findByLabelText('Empresa do atendimento: buscar pelo nome'), 'zet')
    await user.click(await screen.findByRole('button', { name: 'Zeta Fibra' }))
    await waitFor(() => expect(vi.mocked(axios.patch)).toHaveBeenCalled())
    expect((vi.mocked(axios.patch).mock.calls[0] as any)[1]).toEqual({ customer_id: 'acc-z' })
    const search = vi.mocked(axios.get).mock.calls.find(([u]) => String(u).endsWith('/accounts')) as [string, any]
    expect(search[1].params).toMatchObject({ q: 'zet', limit: 10, status: 'active' })
  })

  it('C: "Remover" sends the explicit clear, never a bare null', async () => {
    serve({ session: session({ customer_id: 'acc-z' }), customers: [], accounts: [{ id: 'acc-z', name: 'Zeta Fibra' }] })
    vi.mocked(axios.patch).mockResolvedValue({ data: session({ version: 4 }) })
    const user = userEvent.setup()
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    expect(await screen.findByText('Zeta Fibra')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Remover' }))
    await waitFor(() => expect(vi.mocked(axios.patch)).toHaveBeenCalled())
    expect((vi.mocked(axios.patch).mock.calls[0] as any)[1]).toEqual({ clear_customer: true })
  })

  it('D: a group with a company shows it read-only (no list, no search)', async () => {
    serve({ session: session({ contact_id: null, customer_id: 'acc-g' }) })
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} group groupCompanyName="Empresa do Grupo SA" />)
    expect(await screen.findByText('Empresa do Grupo SA')).toBeInTheDocument()
    const box = screen.getByLabelText('Empresa do atendimento', { selector: 'div' })
    expect(within(box).queryByRole('combobox')).toBeNull()
    expect(within(box).queryByLabelText(/buscar pelo nome/)).toBeNull()
    expect(within(box).queryByRole('button')).toBeNull()
  })

  it('shows the server refusal as a clear message and offers nothing to a person who cannot edit', async () => {
    serve({ session: session(), customers: [A, B] })
    vi.mocked(axios.patch).mockRejectedValue({ response: { status: 400 } })
    const user = userEvent.setup()
    const { unmount } = renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    await user.selectOptions(await screen.findByRole('combobox', { name: 'Empresa do atendimento' }), B.id)
    expect(await screen.findByRole('alert')).toHaveTextContent('Esta empresa não pode ser escolhida para este atendimento.')
    unmount()

    renderAt(<ServiceSessionPanel conversationId={CONV} can={(p) => p !== 'service.update'} />)
    await screen.findByTestId('service-protocol')
    expect(screen.queryByText(/Escolha a empresa deste atendimento/)).toBeNull()
  })

  it('G: a new occurrence defaults to the attendance company and only names another one when the person picks it', async () => {
    serve({ session: session({ customer_id: A.id }), customers: [A, B] })
    vi.mocked(axios.post).mockResolvedValue({ data: { id: 'cs-1', case_number: 'OC-1', title: 'x', status: 'open', priority: 'normal', origin_session_id: 's-1', opened_at: '2026-10-15T12:10:00Z', version: 1 } })
    const user = userEvent.setup()
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    await user.click(await screen.findByRole('button', { name: 'Adicionar ocorrência' }))
    const pick = await screen.findByRole('combobox', { name: 'Empresa da ocorrência' })
    expect(pick).toHaveValue(A.id)
    await user.type(screen.getByLabelText('Nova ocorrência'), 'Cabo')
    await user.selectOptions(pick, B.id)
    await user.click(screen.getByRole('button', { name: 'Abrir ocorrência' }))
    await waitFor(() => expect(vi.mocked(axios.post)).toHaveBeenCalled())
    expect((vi.mocked(axios.post).mock.calls[0] as any)[1]).toEqual({ title: 'Cabo', session_id: 's-1', customer_id: B.id })
  })

  it('H: linked companies come first and "Selecionar outra empresa autorizada" searches any authorized one (limit 10) and sends it explicitly', async () => {
    serve({ session: session(), customers: [B, A], accounts: [{ id: 'acc-z', name: 'Zeta Fibra' }] })
    vi.mocked(axios.patch).mockResolvedValue({ data: session({ customer_id: 'acc-z', version: 4 }) })
    const user = userEvent.setup()
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    const select = await screen.findByRole('combobox', { name: 'Empresa do atendimento' })
    expect(within(select).getAllByRole('option').map((o) => o.textContent)).toEqual(['Escolha a empresa', 'Alfa Telecom (principal)', 'Beta Redes'])
    await user.click(screen.getByRole('button', { name: 'Selecionar outra empresa autorizada' }))
    await user.type(await screen.findByLabelText('Empresa do atendimento: buscar pelo nome'), 'zet')
    await user.click(await screen.findByRole('button', { name: 'Zeta Fibra' }))
    await waitFor(() => expect(vi.mocked(axios.patch)).toHaveBeenCalled())
    expect((vi.mocked(axios.patch).mock.calls[0] as any)[1]).toEqual({ customer_id: 'acc-z' })
    const search = vi.mocked(axios.get).mock.calls.find(([u]) => String(u).endsWith('/accounts')) as [string, any]
    expect(search[1].params).toMatchObject({ q: 'zet', limit: 10, status: 'active' })
  })

  it('H: a contact with ONE company also offers the other authorized companies, and a company outside the links is shown as such', async () => {
    serve({ session: session({ customer_id: A.id }), customers: [A], accounts: [] })
    const { unmount } = renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    const box = await screen.findByLabelText('Empresa do atendimento', { selector: 'div' })
    expect(await within(box).findByText('Alfa Telecom')).toBeInTheDocument()
    expect(within(box).getByRole('button', { name: 'Selecionar outra empresa autorizada' })).toBeInTheDocument()
    unmount()

    serve({ session: session({ customer_id: 'acc-z' }), customers: [A], accounts: [{ id: 'acc-z', name: 'Zeta Fibra' }] })
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} />)
    const select = await screen.findByRole('combobox', { name: 'Empresa do atendimento' })
    expect(select).toHaveValue('acc-z')
    expect(await within(select).findByText('Zeta Fibra (outra empresa)')).toBeInTheDocument()
  })

  it('H: a person who cannot edit gets no way to pick another company', async () => {
    serve({ session: session({ customer_id: A.id }), customers: [A, B] })
    renderAt(<ServiceSessionPanel conversationId={CONV} can={(p) => p !== 'service.update'} />)
    await screen.findByTestId('service-protocol')
    expect(screen.queryByRole('button', { name: 'Selecionar outra empresa autorizada' })).toBeNull()
  })

  it('K: a demand opened inside a group starts with the group company and may carry another one; the session company stays read-only', async () => {
    serve({ session: session({ contact_id: null, customer_id: 'acc-g' }), accounts: [{ id: 'acc-z', name: 'Zeta Fibra' }] })
    vi.mocked(axios.post).mockResolvedValue({ data: { id: 'cs-1', case_number: 'OC-1', title: 'x', status: 'open', priority: 'normal', origin_session_id: 's-1', opened_at: '2026-10-15T12:10:00Z', version: 1 } })
    const user = userEvent.setup()
    renderAt(<ServiceSessionPanel conversationId={CONV} can={ALL} group groupCompanyName="Empresa do Grupo SA" />)
    await user.click(await screen.findByRole('button', { name: 'Adicionar ocorrência' }))
    await user.type(screen.getByLabelText('Nova ocorrência'), 'Boleto')
    expect(screen.queryByRole('button', { name: 'Remover' })).toBeNull() // the demand always has a company
    await user.click(screen.getByRole('button', { name: 'Trocar' }))
    await user.type(await screen.findByLabelText('Empresa da ocorrência: buscar pelo nome'), 'zet')
    await user.click(await screen.findByRole('button', { name: 'Zeta Fibra' }))
    await user.click(screen.getByRole('button', { name: 'Abrir ocorrência' }))
    await waitFor(() => expect(vi.mocked(axios.post)).toHaveBeenCalled())
    expect((vi.mocked(axios.post).mock.calls[0] as any)[1]).toEqual({ title: 'Boleto', session_id: 's-1', customer_id: 'acc-z' })
    expect(vi.mocked(axios.patch)).not.toHaveBeenCalled() // the session (the group's company) was never touched
  })
})
