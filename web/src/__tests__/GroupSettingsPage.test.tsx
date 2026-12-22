import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import GroupSettingsPage from '../pages/GroupSettingsPage'
import { groupCategory, isUncategorized, purposeForCategory } from '../lib/groupModel'
import type { Group } from '../lib/groups'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')

const group = (over: Partial<Group> = {}): Group => ({
  id: 'g-1',
  name: 'Suporte ClienteX',
  enabled: true,
  reading_state: 'enabled',
  purpose: 'client_support',
  account_id: null,
  account_name: null,
  additional_accounts: [],
  connection_id: 'c-1',
  connection_account: '559200000000',
  connection_status: 'active',
  ai_observer_enabled: false,
  is_alert_channel: false,
  last_message_at: null,
  last_message: null,
  ...over,
})

function serve(permissions: string[], groups: Group[], crmCompanies: Array<{ id: string; name: string }> = []) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/me/access')) return { data: { role_key: 'x', permissions } }
    if (url.endsWith('/crm/companies')) return { data: { items: crmCompanies } }
    if (url.endsWith('/accounts')) return { data: { items: [] } }
    if (url.endsWith('/groups')) return { data: { items: groups } }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('group categories', () => {
  it('reads the five categories from the purpose tag', () => {
    expect(groupCategory('client_management')).toBe('direct_client')
    expect(groupCategory('client_support')).toBe('direct_client')
    expect(groupCategory('client_indirect')).toBe('indirect_client')
    expect(groupCategory('supplier')).toBe('supplier')
    expect(groupCategory('internal_management')).toBe('internal')
    expect(groupCategory('internal_team')).toBe('internal')
    expect(groupCategory('partner')).toBe('other')
    expect(groupCategory('other')).toBe('other')
  })
  it('keeps a finer tag of the same category and falls to the default otherwise', () => {
    expect(purposeForCategory('direct_client', 'client_management')).toBe('client_management')
    expect(purposeForCategory('direct_client', 'other')).toBe('client_support')
    expect(purposeForCategory('indirect_client', 'client_support')).toBe('client_indirect')
    expect(purposeForCategory('internal', 'internal_management')).toBe('internal_management')
    expect(purposeForCategory('internal', 'supplier')).toBe('internal_team')
    expect(purposeForCategory('other', 'partner')).toBe('partner')
    expect(purposeForCategory('supplier', 'other')).toBe('supplier')
  })
  it('calls a group uncategorized only while nobody decided about it', () => {
    expect(isUncategorized({ purpose: 'other', reading_state: 'pending' })).toBe(true)
    expect(isUncategorized({ purpose: 'other', reading_state: 'enabled' })).toBe(false)
    expect(isUncategorized({ purpose: 'supplier', reading_state: 'pending' })).toBe(false)
  })
})

describe('GroupSettingsPage', () => {
  it('refuses the page without group.manage and never asks for the groups', async () => {
    serve(['group.read'], [group()])
    renderAt(<GroupSettingsPage />)
    expect(await screen.findByText(/não tem permissão para configurar os grupos/i)).toBeInTheDocument()
    expect(vi.mocked(axios.get).mock.calls.some(([u]) => (u as string).endsWith('/groups'))).toBe(false)
  })

  it('asks for every stored group and shows each with its category and client', async () => {
    serve(['group.read', 'group.manage'], [
      group(),
      group({ id: 'g-2', name: 'Grupo novo', enabled: false, reading_state: 'pending', purpose: 'other' }),
      group({ id: 'g-3', name: 'InfoRR Consultoria', purpose: 'client_management', account_id: 'a-1', account_name: 'InfoRR' }),
    ])
    renderAt(<GroupSettingsPage />)
    expect(await screen.findByText('3 grupos · 1 sem categoria · 2 sem cliente vinculado')).toBeInTheDocument()
    const call = vi.mocked(axios.get).mock.calls.find(([u]) => (u as string).endsWith('/groups'))
    expect((call?.[1] as { params?: unknown })?.params).toEqual({ reading_state: 'all' })

    expect(screen.getByLabelText('Categoria de Suporte ClienteX')).toHaveValue('direct_client')
    expect(screen.getByLabelText('Categoria de Grupo novo')).toHaveValue('')
    const linked = screen.getByRole('listitem', { name: 'InfoRR Consultoria' })
    expect(within(linked).getByText('InfoRR')).toBeInTheDocument()
    expect(within(linked).getByText('Cliente · Gestão')).toBeInTheDocument()
    // a client group with no client says what is missing
    expect(within(screen.getByRole('listitem', { name: 'Suporte ClienteX' })).getByText(/Vincule o cliente para abrir chamado/)).toBeInTheDocument()
    expect(within(screen.getByRole('listitem', { name: 'Grupo novo' })).getByText('Aguardando categoria')).toBeInTheDocument()
  })

  it('saves the category as the purpose tag', async () => {
    const user = userEvent.setup()
    serve(['group.read', 'group.manage'], [group({ purpose: 'other' })])
    vi.mocked(axios.patch).mockResolvedValue({ data: group({ purpose: 'client_indirect' }) })
    renderAt(<GroupSettingsPage />)
    await user.selectOptions(await screen.findByLabelText('Categoria de Suporte ClienteX'), 'indirect_client')
    await waitFor(() => expect(axios.patch).toHaveBeenCalledTimes(1))
    const [url, body] = vi.mocked(axios.patch).mock.calls[0]
    expect(url).toMatch(/\/groups\/g-1$/)
    expect(body).toEqual({ purpose: 'client_indirect' })
  })

  it('turns the reading on when a pending group is kept as "Outros"', async () => {
    const user = userEvent.setup()
    serve(['group.read', 'group.manage'], [group({ enabled: false, reading_state: 'pending', purpose: 'other' })])
    vi.mocked(axios.patch).mockResolvedValue({ data: group({ purpose: 'other' }) })
    renderAt(<GroupSettingsPage />)
    await user.selectOptions(await screen.findByLabelText('Categoria de Suporte ClienteX'), 'other')
    await waitFor(() => expect(axios.patch).toHaveBeenCalledTimes(1))
    expect(vi.mocked(axios.patch).mock.calls[0][1]).toEqual({ enabled: true })
  })

  it('links the group to an active client of the CRM', async () => {
    const user = userEvent.setup()
    serve(['group.read', 'group.manage'], [group()], [{ id: 'crm-9', name: 'ClienteX Telecom' }])
    vi.mocked(axios.put).mockResolvedValue({ data: group({ account_id: 'a-9', account_name: 'ClienteX Telecom' }) })
    renderAt(<GroupSettingsPage />)
    const row = await screen.findByRole('listitem', { name: 'Suporte ClienteX' })
    await user.click(within(row).getByRole('button', { name: 'Vincular' }))
    await user.click(await within(row).findByRole('button', { name: /ClienteX Telecom/ }))
    await waitFor(() => expect(axios.put).toHaveBeenCalledTimes(1))
    const [url, body] = vi.mocked(axios.put).mock.calls[0]
    expect(url).toMatch(/\/groups\/g-1\/account$/)
    expect(body).toEqual({ directory_company_id: 'crm-9' })
  })

  it('hides the groups of a disconnected line until asked, and filters by category and missing client', async () => {
    const user = userEvent.setup()
    serve(['group.read', 'group.manage'], [
      group(),
      group({ id: 'g-2', name: 'Fornecedor de link', purpose: 'supplier', account_id: 'a-2', account_name: 'Operadora' }),
      group({ id: 'g-3', name: 'Grupo da linha antiga', connection_id: 'c-0', connection_account: '559211111111', connection_status: 'failed' }),
    ])
    renderAt(<GroupSettingsPage />)
    expect(await screen.findByRole('listitem', { name: 'Suporte ClienteX' })).toBeInTheDocument()
    expect(screen.queryByRole('listitem', { name: 'Grupo da linha antiga' })).not.toBeInTheDocument()

    await user.selectOptions(screen.getByLabelText('Filtrar por linha'), 'all')
    expect(within(screen.getByRole('listitem', { name: 'Grupo da linha antiga' })).getByText('linha desconectada')).toBeInTheDocument()

    await user.selectOptions(screen.getByLabelText('Filtrar por linha'), 'connected')
    await user.selectOptions(screen.getByLabelText('Filtrar por categoria'), 'supplier')
    expect(screen.getByRole('listitem', { name: 'Fornecedor de link' })).toBeInTheDocument()
    expect(screen.queryByRole('listitem', { name: 'Suporte ClienteX' })).not.toBeInTheDocument()

    await user.selectOptions(screen.getByLabelText('Filtrar por categoria'), 'all')
    await user.click(screen.getByLabelText('Só sem cliente vinculado'))
    expect(screen.getByRole('listitem', { name: 'Suporte ClienteX' })).toBeInTheDocument()
    expect(screen.queryByRole('listitem', { name: 'Fornecedor de link' })).not.toBeInTheDocument()
  })
})
