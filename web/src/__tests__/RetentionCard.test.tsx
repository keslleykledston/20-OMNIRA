import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import SettingsPage from '../pages/SettingsPage'
import { renderAt, setSession } from './testUtils'
import type { RetentionMediaSweep, RetentionPolicy, RetentionView } from '../lib/retention'

vi.mock('axios')

const DEFAULTS: RetentionPolicy = {
  messages_days: 365, media_days: 180, copilot_private_days: 90, summaries_days: 365, media_analysis_days: 180, ai_cache_hours: 24, audit_days: 365, enforcement_enabled: false,
}

function view(over: Partial<RetentionView> = {}, policy: Partial<RetentionPolicy> = {}): RetentionView {
  return { policy: { ...DEFAULTS, ...policy }, configured: false, defaults: DEFAULTS, categories: [], server_erasure_enabled: false, notice: 'Valores iniciais de produto.', ...over }
}

const SWEEP_DEFAULT: RetentionMediaSweep = {
  source: 'legacy_60d', effective_days: 60, audio_days: 120, audio_untranscribed_days: 180, why: 'no_explicit_media_days', legacy_days: 60, from_policy_enabled: true, policy_explicit: false, policy_media_days: 180,
}

const REPORT = {
  messages: { past_retention: 12, eligible: 10, held: 2 },
  media_files: { past_retention: 3, eligible: 3, held: 0 },
  media_analysis: { past_retention: 0, eligible: 0, held: 0 },
  summaries: { past_retention: 1, eligible: 1, held: 0 },
  audit: { past_retention: 5, eligible: 5, held: 0, erasable: false },
  copilot_private: { eligible_sessions_aged: 2, eligible_sessions_access_revoked: 1, protected_by_pending_proposal: 1, held: 0, eligible_messages: 6, eligible_proposals: 1, erasable: true },
}

function server(opts: { permissions: string[]; view?: RetentionView }) {
  let current = opts.view ?? view()
  const posts: { url: string; body: unknown }[] = []
  const puts: unknown[] = []
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/me/access')) return { data: { role_key: 'x', permissions: opts.permissions } }
    if (url.endsWith('/settings/inbox')) return { data: { wait_warn_minutes: 30, wait_danger_minutes: 120 } }
    if (url.endsWith('/retention')) return { data: current }
    if (url.endsWith('/retention/holds')) return { data: { holds: [] } }
    if (url.endsWith('/retention/runs')) return { data: { runs: [] } }
    return Promise.reject({ response: { status: 404 } })
  })
  vi.mocked(axios.put).mockImplementation(async (url: string, body?: unknown) => {
    if (!url.endsWith('/retention')) return Promise.reject({ response: { status: 404 } })
    puts.push(body)
    current = { ...current, configured: true, policy: { ...current.policy, ...(body as Partial<RetentionPolicy>) } }
    return { data: current }
  })
  vi.mocked(axios.post).mockImplementation(async (url: string, body?: unknown) => {
    posts.push({ url, body })
    if (url.endsWith('/retention/simulate')) return { data: { id: 'r1', kind: 'simulation', status: 'completed', report: REPORT, created_at: '2026-12-09T12:00:00Z' } }
    if (url.endsWith('/retention/execute')) return { data: { id: 'r2', kind: 'execution', status: 'completed', report: { copilot_private: { sessions_erased: 3, messages_erased: 6, proposals_erased: 1 } }, created_at: '2026-12-09T12:01:00Z' } }
    if (url.endsWith('/retention/holds')) return { data: { id: 'h1', scope: 'tenant', reason: 'x', created_at: '2026-12-09T12:02:00Z' } }
    return Promise.reject({ response: { status: 404 } })
  })
  return { posts, puts }
}

const ADMIN = ['tenant.read', 'tenant.manage']

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('RetentionCard', () => {
  it('is not shown to people who cannot manage the organization, and nothing is requested', async () => {
    server({ permissions: ['tenant.read'] })
    renderAt(<SettingsPage />)
    await screen.findByText(/Tempo de espera/)
    await waitFor(() => expect(screen.queryByText('Retenção de dados')).not.toBeInTheDocument())
    expect(vi.mocked(axios.get).mock.calls.some(([u]) => String(u).endsWith('/retention'))).toBe(false)
  })

  it('shows the proposed defaults and the notice that this is not a compliance statement', async () => {
    server({ permissions: ADMIN })
    renderAt(<SettingsPage />)
    expect(await screen.findByText('Retenção de dados')).toBeInTheDocument()
    expect(((await screen.findByLabelText(/Mensagens originais \(dias\)/)) as HTMLInputElement).value).toBe('365')
    expect((screen.getByLabelText(/Conversas privadas com o Copilot \(dias\)/) as HTMLInputElement).value).toBe('90')
    expect((screen.getByLabelText(/Cache temporário de IA \(horas\)/) as HTMLInputElement).value).toBe('24')
    expect(screen.getByText('Valores iniciais de produto.')).toBeInTheDocument()
  })

  it('saves only the field that changed and refuses an out-of-range value before sending anything', async () => {
    const s = server({ permissions: ADMIN })
    renderAt(<SettingsPage />)
    const field = (await screen.findByLabelText(/Conversas privadas com o Copilot \(dias\)/)) as HTMLInputElement
    await userEvent.clear(field)
    await userEvent.type(field, '3')
    expect(screen.getAllByRole('button', { name: 'Salvar' }).some((b) => !(b as HTMLButtonElement).disabled && b.closest('form')?.contains(field))).toBe(false)
    expect(screen.getByText(/fora do intervalo permitido/)).toBeInTheDocument()
    await userEvent.clear(field)
    await userEvent.type(field, '60')
    const save = screen.getAllByRole('button', { name: 'Salvar' }).find((b) => b.closest('form')?.contains(field)) as HTMLButtonElement
    await userEvent.click(save)
    await waitFor(() => expect(s.puts).toEqual([{ copilot_private_days: 60 }]))
    await screen.findByText('Política salva.')
  })

  it('shows the effective media window, its origin, whether the sweep follows the policy and the legal-hold warning', async () => {
    server({ permissions: ADMIN, view: view({ media_sweep: SWEEP_DEFAULT }) })
    renderAt(<SettingsPage />)
    const block = await screen.findByTestId('retention-media-sweep')
    expect(block).toHaveTextContent('60 dias')
    expect(block).toHaveTextContent('padrão de 60 dias')
    expect(block).toHaveTextContent('Áudios ficam 120 dias, ou 180 enquanto não houver transcrição.')
    expect(block).toHaveTextContent('não definiu um prazo próprio de mídia')
    expect(block).toHaveTextContent('A varredura segue a política da organização neste servidor: sim')
    expect(block).toHaveTextContent('Retenção legal sempre prevalece')
    expect((screen.getByLabelText(/Usar prazo próprio de mídia/) as HTMLInputElement).checked).toBe(false)
  })

  it('shows the organization\'s own period when it was set explicitly, and says so when the server does not apply it', async () => {
    server({ permissions: ADMIN, view: view({ media_sweep: { ...SWEEP_DEFAULT, source: 'policy', effective_days: 180, why: 'explicit_policy', policy_explicit: true } }, { media_days_explicit: true }) })
    const first = renderAt(<SettingsPage />)
    const block = await screen.findByTestId('retention-media-sweep')
    expect(block).toHaveTextContent('180 dias')
    expect(block).toHaveTextContent('prazo definido pela organização')
    expect(block).toHaveTextContent('A varredura segue o prazo definido por esta organização.')
    expect((screen.getByLabelText(/Usar prazo próprio de mídia/) as HTMLInputElement).checked).toBe(true)
    first.unmount()

    vi.resetAllMocks()
    setSession()
    server({ permissions: ADMIN, view: view({ media_sweep: { ...SWEEP_DEFAULT, why: 'server_switch_off', from_policy_enabled: false, policy_explicit: true } }) })
    renderAt(<SettingsPage />)
    const off = await screen.findByTestId('retention-media-sweep')
    expect(off).toHaveTextContent('60 dias')
    expect(off).toHaveTextContent('Este servidor ainda não aplica o prazo da política às mídias')
    expect(off).toHaveTextContent('A varredura segue a política da organização neste servidor: não')
  })

  it('does not draw the block on a server that does not report media_sweep', async () => {
    server({ permissions: ADMIN })
    renderAt(<SettingsPage />)
    await screen.findByText('Retenção de dados')
    expect(screen.queryByTestId('retention-media-sweep')).not.toBeInTheDocument()
  })

  it('toggling "prazo próprio" sends only that flag; saving a media value sends only the number', async () => {
    const s = server({ permissions: ADMIN, view: view({ media_sweep: SWEEP_DEFAULT }) })
    renderAt(<SettingsPage />)
    await userEvent.click(await screen.findByLabelText(/Usar prazo próprio de mídia/))
    await waitFor(() => expect(s.puts).toEqual([{ media_days_explicit: true }]))
    const field = (await screen.findByLabelText(/Mídias originais \(dias\)/)) as HTMLInputElement
    await userEvent.clear(field)
    await userEvent.type(field, '120')
    const save = screen.getAllByRole('button', { name: 'Salvar' }).find((b) => b.closest('form')?.contains(field)) as HTMLButtonElement
    await userEvent.click(save)
    await waitFor(() => expect(s.puts).toEqual([{ media_days_explicit: true }, { media_days: 120 }]))
  })

  it('simulates and reports eligible, past-retention and protected counts without erasing anything', async () => {
    const s = server({ permissions: ADMIN })
    renderAt(<SettingsPage />)
    await userEvent.click(await screen.findByRole('button', { name: 'Simular expurgo' }))
    const table = await screen.findByTestId('retention-report')
    expect(table).toHaveTextContent('Mensagens originais')
    expect(table).toHaveTextContent('12')
    expect(table).toHaveTextContent('(1 por acesso revogado)')
    expect(table).toHaveTextContent('1 com ação pendente')
    expect(s.posts.map((p) => p.url.split('/retention')[1])).toEqual(['/simulate'])
  })

  it('keeps the erasure unavailable until the server and the organization allow it, then needs the typed confirmation', async () => {
    const s = server({ permissions: ADMIN, view: view({ server_erasure_enabled: false }) })
    const first = renderAt(<SettingsPage />)
    expect(await screen.findByText(/o expurgo está desligado neste servidor/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Apagar agora' })).not.toBeInTheDocument()
    first.unmount()

    vi.resetAllMocks()
    setSession()
    const t = server({ permissions: ADMIN, view: view({ server_erasure_enabled: true }, { enforcement_enabled: true }) })
    renderAt(<SettingsPage />)
    const erase = await screen.findByRole('button', { name: 'Apagar agora' })
    expect(erase).toBeDisabled()
    await userEvent.type(screen.getByLabelText('Confirmação'), 'apagar')
    expect(erase).toBeDisabled()
    await userEvent.clear(screen.getByLabelText('Confirmação'))
    await userEvent.type(screen.getByLabelText('Confirmação'), 'ERASE_COPILOT_PRIVATE_MEMORY')
    expect(erase).toBeEnabled()
    await userEvent.click(erase)
    await waitFor(() => expect(t.posts).toEqual([{ url: expect.stringMatching(/\/retention\/execute$/), body: { confirm: 'ERASE_COPILOT_PRIVATE_MEMORY' } }]))
    expect(s.posts).toEqual([])
  })

  it('creates a legal hold with a reason', async () => {
    const s = server({ permissions: ADMIN })
    renderAt(<SettingsPage />)
    await userEvent.selectOptions(await screen.findByLabelText('Escopo'), 'tenant')
    await userEvent.type(screen.getByLabelText(/Motivo/), 'processo 123')
    await userEvent.click(screen.getByRole('button', { name: 'Criar retenção legal' }))
    await waitFor(() => expect(s.posts).toEqual([{ url: expect.stringMatching(/\/retention\/holds$/), body: { scope: 'tenant', conversation_id: undefined, reason: 'processo 123' } }]))
  })
})
