import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import AuditLogPage from '../pages/AuditLogPage'
import SettingsPage from '../pages/SettingsPage'
import { auditQueryParams, tenantAuditFacts } from '../lib/tenantAudit'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')

type Params = Record<string, string>
const PAGE1 = {
  items: [
    { id: 'e1', at: '2026-12-07T15:00:00Z', action: 'membership.role_changed', resource_type: 'membership', outcome: 'success', actor_id: 'u-ana', actor_name: 'Ana Admin', facts: { role: 'tenant_agent' } },
    { id: 'e2', at: '2026-12-07T14:00:00Z', action: 'queue.created', resource_type: 'queue', outcome: 'failure', actor_id: 'u-hub', via: 'hub' },
    { id: 'e3', at: '2026-12-07T13:00:00Z', action: 'some.future_action', resource_type: 'x', outcome: 'success' },
  ],
  next: '2026-12-07T13:00:00Z,e3',
}
const PAGE2 = { items: [{ id: 'e4', at: '2026-12-06T10:00:00Z', action: 'channel.connection_created', resource_type: 'channel', outcome: 'success', actor_id: 'u-ana', actor_name: 'Ana Admin' }] }

function server(opts: { permissions: string[]; audit?: 'ok' | 403 | 500 }) {
  const auditCalls: Params[] = []
  vi.mocked(axios.get).mockImplementation(async (url: string, config?: { params?: unknown }) => {
    if (url.endsWith('/me/access')) return { data: { role_key: 'x', permissions: opts.permissions } }
    if (url.endsWith('/audit')) {
      const p = (config?.params ?? {}) as Params
      auditCalls.push(p)
      if (opts.audit === 403 || opts.audit === 500) return Promise.reject({ response: { status: opts.audit } })
      return { data: p.before ? PAGE2 : PAGE1 }
    }
    if (url.endsWith('/team')) return { data: { items: [{ membership_id: 'm1', user_id: 'u-ana', name: 'Ana Admin', email: 'ana@x.com' }, { membership_id: 'm2', user_id: 'u-bia', name: 'Bia', email: 'bia@x.com' }] } }
    if (url.endsWith('/settings/inbox')) return { data: { wait_warn_minutes: 30, wait_danger_minutes: 120 } }
    return Promise.reject({ response: { status: 404 } })
  })
  return auditCalls
}

const AUDITOR = ['tenant.read', 'audit.read', 'membership.read']

beforeEach(() => {
  vi.resetAllMocks()
  setSession()
})

describe('auditQueryParams', () => {
  it('turns local calendar days into an inclusive-from / exclusive-to instant pair', () => {
    const p = auditQueryParams({ from: '2026-12-01', to: '2026-12-07', action: 'membership.', actor: 'u-1' }, 'cur', 20)
    expect(p.from).toBe(new Date(2026, 11, 1).toISOString())
    expect(p.to).toBe(new Date(2026, 11, 8).toISOString())
    expect(p).toMatchObject({ action: 'membership.', actor: 'u-1', before: 'cur', limit: '20' })
    expect(auditQueryParams({})).toEqual({ limit: '50' })
  })

  it('shows only the known facts, in words', () => {
    expect(tenantAuditFacts({ id: 'x', at: '', action: 'a', resource_type: 'r', outcome: 'success', facts: { role: 'tenant_agent', can_reply: false, email: 'leak@x.com' } as never })).toBe('função: tenant_agent · responder: não')
  })
})

describe('Configurações > Auditoria', () => {
  it('lists the changes newest first with who, what and facts; unknown actions keep their code', async () => {
    server({ permissions: AUDITOR })
    renderAt(<AuditLogPage />)
    const list = await screen.findByRole('list', { name: /Mudanças registradas/ })
    const rows = within(list).getAllByRole('listitem')
    expect(rows).toHaveLength(3)
    expect(within(rows[0]).getByText('Função alterada')).toBeInTheDocument()
    expect(within(rows[0]).getByText('função: tenant_agent')).toBeInTheDocument()
    expect(within(rows[0]).getByText('Ana Admin')).toBeInTheDocument()
    expect(within(rows[1]).getByText('pelo Hub')).toBeInTheDocument()
    expect(within(rows[1]).getByText('não concluída')).toBeInTheDocument()
    expect(within(rows[1]).getByText('Pessoa do Hub')).toBeInTheDocument()
    expect(within(rows[2]).getByText('some.future_action')).toBeInTheDocument()
    expect(within(rows[2]).getByText('Sistema')).toBeInTheDocument()
  })

  it('loads older pages with the cursor the server returned', async () => {
    const calls = server({ permissions: AUDITOR })
    renderAt(<AuditLogPage />)
    await userEvent.click(await screen.findByRole('button', { name: 'Carregar mais antigas' }))
    expect(await screen.findByText('Canal conectado')).toBeInTheDocument()
    expect(calls.at(-1)?.before).toBe('2026-12-07T13:00:00Z,e3')
    expect(screen.queryByRole('button', { name: 'Carregar mais antigas' })).toBeNull()
  })

  it('sends the filters (what, person, period) to the server and can clear them', async () => {
    const calls = server({ permissions: AUDITOR })
    renderAt(<AuditLogPage />)
    await screen.findByRole('list', { name: /Mudanças registradas/ })
    await userEvent.selectOptions(screen.getByLabelText('O quê'), 'Pessoas e acessos')
    await waitFor(() => expect(calls.at(-1)?.action).toBe('membership.'))
    await userEvent.selectOptions(await screen.findByLabelText('Pessoa'), 'Bia')
    await waitFor(() => expect(calls.at(-1)?.actor).toBe('u-bia'))
    await userEvent.type(screen.getByLabelText('De'), '2026-12-01')
    await waitFor(() => expect(calls.at(-1)?.from).toBe(new Date(2026, 11, 1).toISOString()))
    await userEvent.click(screen.getByRole('button', { name: 'Limpar filtros' }))
    await waitFor(() => expect(calls.at(-1)).toEqual({ limit: '50' }))
  })

  it('refuses a period whose start is after its end without asking the server', async () => {
    const calls = server({ permissions: AUDITOR })
    renderAt(<AuditLogPage />)
    await screen.findByRole('list', { name: /Mudanças registradas/ })
    await userEvent.type(screen.getByLabelText('Até'), '2026-12-01')
    await userEvent.type(screen.getByLabelText('De'), '2026-12-05')
    expect(await screen.findByText('A data inicial é depois da final.')).toBeInTheDocument()
    expect(calls.some((p) => p.from && p.to && p.from > p.to)).toBe(false)
  })

  it('without audit.read: permission state and no request', async () => {
    const calls = server({ permissions: ['tenant.read'] })
    renderAt(<AuditLogPage />)
    expect(await screen.findByText('Você não tem permissão para ver a auditoria desta empresa.')).toBeInTheDocument()
    expect(calls).toHaveLength(0)
  })

  it('when the server answers 403 the page says so (the key alone is not the authority)', async () => {
    server({ permissions: AUDITOR, audit: 403 })
    renderAt(<AuditLogPage />)
    expect(await screen.findByText('Você não tem permissão para ver a auditoria desta empresa.')).toBeInTheDocument()
  })

  it('shows an error with retry on a server failure', async () => {
    server({ permissions: AUDITOR, audit: 500 })
    renderAt(<AuditLogPage />)
    expect(await screen.findByText('Não foi possível carregar a auditoria.')).toBeInTheDocument()
  })

  it('offers no person filter when the team cannot be read', async () => {
    server({ permissions: ['tenant.read', 'audit.read'] })
    renderAt(<AuditLogPage />)
    await screen.findByRole('list', { name: /Mudanças registradas/ })
    expect(screen.queryByLabelText('Pessoa')).toBeNull()
  })
})

describe('the Auditoria tab in Configurações', () => {
  it('appears for whoever the server lets read the audit', async () => {
    server({ permissions: AUDITOR })
    renderAt(<SettingsPage />, '/settings/general')
    const tabs = await screen.findByRole('navigation', { name: 'Seções de configurações' })
    // the tabs exist from the start (Geral, Respostas rápidas); Auditoria joins once the server answered yes
    expect(await within(tabs).findByRole('link', { name: 'Auditoria' })).toHaveAttribute('href', '/settings/audit')
    expect(within(tabs).getByRole('link', { name: 'Geral' })).toHaveAttribute('aria-current', 'page')
    expect(within(tabs).getByRole('link', { name: 'Respostas rápidas' })).toHaveAttribute('href', '/settings/quick-replies')
  })

  it('is hidden without audit.read', async () => {
    const calls = server({ permissions: ['tenant.read', 'tenant.manage'] })
    renderAt(<SettingsPage />, '/settings/general')
    await screen.findByLabelText(/Atenção/)
    expect(screen.queryByRole('link', { name: 'Auditoria' })).toBeNull()
    expect(calls).toHaveLength(0)
  })

  it('is hidden when the server answers 403 even with the key', async () => {
    server({ permissions: AUDITOR, audit: 403 })
    renderAt(<SettingsPage />, '/settings/general')
    await waitFor(() => expect(vi.mocked(axios.get).mock.calls.some(([u]) => String(u).endsWith('/audit'))).toBe(true))
    await waitFor(() => expect(screen.queryByRole('link', { name: 'Auditoria' })).toBeNull())
  })
})
