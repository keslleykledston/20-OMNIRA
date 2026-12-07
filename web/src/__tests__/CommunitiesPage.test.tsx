import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import CommunitiesPage from '../pages/CommunitiesPage'
import type { Community, CommunityItemView, UnclassifiedGroup } from '../lib/communities'
import type { Group } from '../lib/groups'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')

const READ = ['community.read']
const MANAGE = ['community.read', 'community.manage']
const MANAGE_AND_CLAIM = ['community.read', 'community.manage', 'conversation.claim']

const community = (over: Partial<Community> = {}): Community => ({
  id: 'com-1',
  name: 'ELETROCHIP',
  description: '',
  icon: '',
  color: '',
  operational_type: 'outsourced_isp',
  primary_account_id: null,
  primary_account_name: null,
  contract_reference: '',
  sort_order: 0,
  status: 'active',
  created_at: new Date().toISOString(),
  updated_at: new Date().toISOString(),
  ...over,
})

const group = (over: Partial<Group> = {}): Group => ({
  id: 'g-1',
  name: 'ELETROCHIP & MRN',
  enabled: true,
  purpose: 'client_support',
  account_id: null,
  account_name: null,
  additional_accounts: [],
  connection_id: 'c-1',
  connection_account: '559200000000',
  ai_observer_enabled: false,
  is_alert_channel: false,
  last_message_at: new Date().toISOString(),
  last_message: null,
  ...over,
})

interface Server {
  permissions: string[]
  communities?: Community[]
  items?: Record<string, CommunityItemView[]>
  unclassified?: UnclassifiedGroup[]
  groups?: Group[]
}

function serve(s: Server) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/me/access')) return { data: { role_key: 'x', permissions: s.permissions } }
    if (url.endsWith('/communities/unclassified')) return { data: s.unclassified ?? [] }
    if (url.endsWith('/communities/preferences')) return { data: [] }
    if (url.endsWith('/communities/resolve-context')) return { data: { status: 'resolved' } }
    if (/\/communities\/[^/]+\/items$/.test(url)) {
      const id = url.match(/\/communities\/([^/]+)\/items$/)?.[1] ?? ''
      return { data: s.items?.[id] ?? [] }
    }
    if (/\/communities\/[^/]+\/indicators$/.test(url))
      return { data: { community_id: 'x', open: 0, in_progress: 0, waiting: 0, resolved: 0, sla_at_risk: 0, sla_breached: 0, linked_groups: 0, linked_conversations: 0 } }
    if (url.endsWith('/communities')) return { data: s.communities ?? [] }
    if (/\/groups\/[^/]+\/messages$/.test(url)) return { data: { items: [], has_more: false } }
    if (url.endsWith('/groups')) return { data: { items: s.groups ?? [] } }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('CommunitiesPage', () => {
  it('refuses the page without community.read and never asks for communities', async () => {
    serve({ permissions: [] })
    renderAt(<CommunitiesPage />)
    expect(await screen.findByText(/não tem permissão para ver as comunidades/i)).toBeInTheDocument()
    expect(vi.mocked(axios.get).mock.calls.some(([u]) => (u as string).endsWith('/communities'))).toBe(false)
  })

  it('shows the empty state, and offers creating one only with community.manage', async () => {
    serve({ permissions: READ, communities: [] })
    const { unmount } = renderAt(<CommunitiesPage />)
    expect(await screen.findByText('Nenhuma comunidade ainda')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Nova comunidade' })).not.toBeInTheDocument()
    unmount()

    serve({ permissions: MANAGE, communities: [] })
    renderAt(<CommunitiesPage />)
    await screen.findByText('Nenhuma comunidade ainda')
    expect(await screen.findByRole('button', { name: 'Nova comunidade' })).toBeInTheDocument()
  })

  it('lists a community with its linked group, and "Não classificados" as a separate bucket', async () => {
    serve({
      permissions: READ,
      communities: [community()],
      items: { 'com-1': [{ id: 'link-1', kind: 'group', item_id: 'g-1', name: 'ELETROCHIP & MRN', classification: 'primary' }] },
      unclassified: [{ group_id: 'g-2', name: 'Grupo novo' }],
    })
    renderAt(<CommunitiesPage />)
    await screen.findByText('ELETROCHIP')
    expect(await screen.findByRole('button', { name: /ELETROCHIP & MRN/ })).toBeInTheDocument()
    expect(await screen.findByText('Não classificados')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: /Grupo novo/ })).toBeInTheDocument()
  })

  it('opens the SAME read-only group thread used by the Grupos tab — never a parallel inbox', async () => {
    const user = userEvent.setup()
    serve({
      permissions: READ,
      communities: [community()],
      items: { 'com-1': [{ id: 'link-1', kind: 'group', item_id: 'g-1', name: 'ELETROCHIP & MRN', classification: 'primary' }] },
      groups: [group()],
    })
    renderAt(<CommunitiesPage />)
    await user.click(await screen.findByRole('button', { name: /ELETROCHIP & MRN/ }))
    const thread = await screen.findByText(/Somente leitura/)
    expect(thread).toBeInTheDocument()
    // No composer anywhere near the thread — the left panel's OWN search box is a different control.
    expect(within(thread.closest('div.flex.h-full.flex-col') as HTMLElement).queryByRole('textbox')).not.toBeInTheDocument()
  })

  it('creating a community posts name and operational_type', async () => {
    const user = userEvent.setup()
    serve({ permissions: MANAGE, communities: [] })
    vi.mocked(axios.post).mockResolvedValue({ data: community({ id: 'new-com' }) })
    renderAt(<CommunitiesPage />)
    await user.click(await screen.findByRole('button', { name: 'Nova comunidade' }))
    const dialog = await screen.findByRole('dialog', { name: 'Nova comunidade' })
    await user.type(dialog.querySelector('input')!, 'FUTURE DIGITAL')
    await user.click(screen.getByRole('button', { name: 'Criar' }))
    await waitFor(() => expect(axios.post).toHaveBeenCalledTimes(1))
    expect(vi.mocked(axios.post).mock.calls[0][1]).toMatchObject({ name: 'FUTURE DIGITAL', operational_type: 'unclassified' })
  })

  it('favoriting a community writes through the preferences endpoint', async () => {
    const user = userEvent.setup()
    serve({ permissions: MANAGE, communities: [community()], items: { 'com-1': [] } })
    vi.mocked(axios.put).mockResolvedValue({ data: { community_id: 'com-1', is_favorite: true, is_expanded: false, custom_sort_order: null } })
    renderAt(<CommunitiesPage />)
    await screen.findByText('ELETROCHIP')
    await user.click(screen.getByTitle('Marcar como favorita'))
    await waitFor(() => expect(axios.put).toHaveBeenCalledWith(expect.stringContaining('/communities/com-1/preferences'), { is_favorite: true }, expect.anything()))
  })

  it('"Abrir atendimento" só aparece com conversation.claim', async () => {
    const user = userEvent.setup()
    serve({
      permissions: READ,
      communities: [community()],
      items: { 'com-1': [{ id: 'link-1', kind: 'group', item_id: 'g-1', name: 'ELETROCHIP & MRN', classification: 'primary' }] },
      groups: [group()],
    })
    const { unmount } = renderAt(<CommunitiesPage />)
    await user.click(await screen.findByRole('button', { name: /ELETROCHIP & MRN/ }))
    await screen.findByText(/Somente leitura/)
    expect(screen.queryByRole('button', { name: 'Abrir atendimento' })).not.toBeInTheDocument()
    unmount()

    serve({
      permissions: MANAGE_AND_CLAIM,
      communities: [community()],
      items: { 'com-1': [{ id: 'link-1', kind: 'group', item_id: 'g-1', name: 'ELETROCHIP & MRN', classification: 'primary' }] },
      groups: [group()],
    })
    renderAt(<CommunitiesPage />)
    await user.click(await screen.findByRole('button', { name: /ELETROCHIP & MRN/ }))
    await screen.findByText(/Somente leitura/)
    expect(await screen.findByRole('button', { name: 'Abrir atendimento' })).toBeInTheDocument()
  })
})
