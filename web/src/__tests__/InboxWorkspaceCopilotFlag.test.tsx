import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen } from '@testing-library/react'
import axios from 'axios'
import InboxWorkspace from '../pages/InboxWorkspace'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')
vi.mock('../components/inbox/ConversationListPanel', () => ({ default: () => <div>Conversa [SINTÉTICA]</div> }))
vi.mock('../components/inbox/ChatPane', () => ({ default: () => <div>Chat [SINTÉTICA]</div> }))
vi.mock('../components/inbox/ContextPane', () => ({ default: () => <div>Painel antigo [SINTÉTICO]</div> }))
vi.mock('../components/inbox/DelegatedContextPane', () => ({ default: () => <div>Painel delegado [SINTÉTICO]</div> }))
vi.mock('../components/copilot/CopilotPanel', () => ({ default: () => <div>Copilot [SINTÉTICO]</div> }))
vi.mock('../hooks/useRealtimeEvents', () => ({ useRealtimeEvents: () => undefined }))

beforeEach(() => {
  vi.resetAllMocks(); localStorage.clear(); setSession()
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/inbox/conversations')) return { data: { items: [{ id: 'conversation-flag', contact_name: '[SINTÉTICO] Ana', contact_phone: '+550000000', status: 'open', updated_at: '2026-01-01' }] } }
    if (url.endsWith('/inbox/conversations/conversation-flag')) return { data: { id: 'conversation-flag', contact_name: '[SINTÉTICO] Ana', contact_phone: '+550000000', status: 'open', updated_at: '2026-01-01' } }
    if (url.endsWith('/inbox/conversations/conversation-flag/messages')) return { data: { items: [] } }
    if (url.endsWith('/me/access')) return { data: { permissions: [] } }
    return Promise.reject({ response: { status: 404 } })
  })
})

describe('InboxWorkspace Copilot feature flag', () => {
  it('keeps the legacy ContextPane when the flag is absent', async () => {
    renderAt(<InboxWorkspace />, '/inbox')
    expect(await screen.findByText('Painel antigo [SINTÉTICO]')).toBeInTheDocument()
    expect(screen.queryByText('Copilot [SINTÉTICO]')).not.toBeInTheDocument()
  })
  it('selects the Copilot panel when localStorage enables the flag', async () => {
    localStorage.setItem('omnira.copilot.panel', '1')
    renderAt(<InboxWorkspace />, '/inbox')
    expect(await screen.findByText('Copilot [SINTÉTICO]')).toBeInTheDocument()
    expect(screen.queryByText('Painel antigo [SINTÉTICO]')).not.toBeInTheDocument()
  })
})
