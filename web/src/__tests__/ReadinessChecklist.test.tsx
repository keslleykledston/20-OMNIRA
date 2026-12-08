import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import Dashboard from '../pages/Dashboard'
import { readinessComplete, readinessItems, type Readiness } from '../lib/readiness'
import { renderAt, setSession, TENANT } from './testUtils'

vi.mock('axios')

const NOTHING: Readiness = { channel_active: false, agent_with_queue: false, sector_with_hours: false, default_queue: false, crm_configured: false, crm_tested: false, first_conversation: false }
const ALL: Readiness = { channel_active: true, agent_with_queue: true, sector_with_hours: true, default_queue: true, crm_configured: true, crm_tested: true, first_conversation: true }

function server(permissions: string[], readiness: Readiness | { status: number }) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/me/access')) return { data: { role_key: 'x', permissions } }
    if (url.endsWith('/dashboard/snapshot')) return { data: { open_conversations: 0, open_tickets: 0, total_contacts: 0 } }
    if (url.endsWith('/dashboard/readiness')) return 'status' in readiness ? Promise.reject({ response: { status: readiness.status } }) : { data: readiness }
    return Promise.reject({ response: { status: 404 } })
  })
}
const readinessCalls = () => vi.mocked(axios.get).mock.calls.filter(([u]) => String(u).endsWith('/dashboard/readiness')).length

const ADMIN = ['dashboard.read', 'tenant.read', 'tenant.manage']

beforeEach(() => {
  vi.resetAllMocks()
  sessionStorage.clear()
  global.fetch = vi.fn().mockRejectedValue(new Error('sse not available in test'))
  setSession()
})

describe('readinessItems', () => {
  it('maps each fact to done/pending, with the screen that resolves it', () => {
    const items = readinessItems({ ...NOTHING, channel_active: true })
    expect(items.map((i) => [i.key, i.state, i.to])).toEqual([
      ['channel', 'done', '/channels'],
      ['default-queue', 'pending', '/settings/attendance/sectors'],
      ['sector-hours', 'pending', '/settings/attendance/calendars'],
      ['agent-queue', 'pending', '/settings/people'],
      ['crm', 'optional', '/settings/integrations/apps'],
      ['first-conversation', 'pending', '/inbox'],
    ])
  })

  it('the CRM item is optional until an application exists; then it must be tested', () => {
    const crm = (r: Readiness) => readinessItems(r).find((i) => i.key === 'crm')!.state
    expect(crm({ ...ALL, crm_configured: false, crm_tested: false })).toBe('optional')
    expect(crm({ ...ALL, crm_tested: false })).toBe('pending')
    expect(crm(ALL)).toBe('done')
    expect(readinessComplete(readinessItems({ ...ALL, crm_configured: false, crm_tested: false }))).toBe(true)
    expect(readinessComplete(readinessItems({ ...ALL, crm_tested: false }))).toBe(false)
  })
})

describe('Pronto para atender? on the Dashboard', () => {
  it('shows the administrator each item with its state and a link only for what is missing', async () => {
    server(ADMIN, { ...NOTHING, channel_active: true, default_queue: true })
    renderAt(<Dashboard />)
    expect(await screen.findByRole('heading', { name: 'Pronto para atender?' })).toBeInTheDocument()
    expect(await screen.findByText('2 de 5 etapas concluídas')).toBeInTheDocument()

    const channel = screen.getByTestId('readiness-channel')
    expect(within(channel).getByText('Feito')).toBeInTheDocument()
    expect(within(channel).queryByRole('link')).toBeNull()

    const agent = screen.getByTestId('readiness-agent-queue')
    expect(within(agent).getByText('Pendente')).toBeInTheDocument()
    expect(within(agent).getByRole('link', { name: 'Abrir Pessoas' })).toHaveAttribute('href', '/settings/people')
    expect(within(screen.getByTestId('readiness-sector-hours')).getByRole('link')).toHaveAttribute('href', '/settings/attendance/calendars')
    expect(within(screen.getByTestId('readiness-first-conversation')).getByRole('link')).toHaveAttribute('href', '/inbox')

    const crm = screen.getByTestId('readiness-crm')
    expect(within(crm).getByText('Opcional')).toBeInTheDocument()
    expect(within(crm).getByRole('link', { name: 'Abrir Integrações' })).toHaveAttribute('href', '/settings/integrations/apps')
  })

  it('is never shown to an agent or a supervisor (no tenant.manage) and is not even asked', async () => {
    for (const perms of [['dashboard.read', 'tenant.read'], ['dashboard.read', 'tenant.read', 'membership.read', 'audit.read']]) {
      server(perms, NOTHING)
      const view = renderAt(<Dashboard />)
      await screen.findByText('Conversas abertas')
      expect(screen.queryByText('Pronto para atender?')).toBeNull()
      view.unmount()
    }
    expect(readinessCalls()).toBe(0)
  })

  it('disappears when the server refuses (403), e.g. attending through a Hub', async () => {
    server(ADMIN, { status: 403 })
    renderAt(<Dashboard />)
    await screen.findByText('Conversas abertas')
    await waitFor(() => expect(readinessCalls()).toBe(1))
    expect(screen.queryByText('Pronto para atender?')).toBeNull()
  })

  it('disappears when everything required is done', async () => {
    server(ADMIN, { ...ALL, crm_configured: false, crm_tested: false })
    renderAt(<Dashboard />)
    await screen.findByText('Conversas abertas')
    await waitFor(() => expect(readinessCalls()).toBe(1))
    expect(screen.queryByText('Pronto para atender?')).toBeNull()
  })

  it('shows an error with retry when the check fails', async () => {
    server(ADMIN, { status: 500 })
    renderAt(<Dashboard />)
    expect(await screen.findByText('Não foi possível verificar a configuração.')).toBeInTheDocument()
  })

  it('can be hidden for this tab; it stays hidden on the next visit in the same tab', async () => {
    server(ADMIN, NOTHING)
    const view = renderAt(<Dashboard />)
    await userEvent.click(await screen.findByRole('button', { name: 'Ocultar nesta aba' }))
    expect(screen.queryByText('Pronto para atender?')).toBeNull()
    expect(sessionStorage.getItem(`omnira.readiness.dismissed.${TENANT}`)).toBe('1')
    view.unmount()

    vi.mocked(axios.get).mockClear()
    renderAt(<Dashboard />)
    await screen.findByText('Conversas abertas')
    expect(screen.queryByText('Pronto para atender?')).toBeNull()
    expect(readinessCalls()).toBe(0)
  })
})
