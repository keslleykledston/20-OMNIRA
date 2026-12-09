import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen } from '@testing-library/react'
import axios from 'axios'
import InboxWorkspace from '../pages/InboxWorkspace'
import { renderAt, setSession } from './testUtils'
import { setActing, clearActing } from '../lib/acting'

vi.mock('axios')
vi.mock('../components/inbox/ConversationListPanel', () => ({ default: () => <div>Conversa [SINTÉTICA]</div> }))
vi.mock('../components/inbox/ChatPane', () => ({ default: () => <div>Chat [SINTÉTICA]</div> }))
vi.mock('../components/inbox/ContextPane', () => ({ default: () => <div>Painel antigo [SINTÉTICO]</div> }))
vi.mock('../components/inbox/DelegatedContextPane', () => ({ default: () => <div>Painel delegado [SINTÉTICO]</div> }))
vi.mock('../components/copilot/CopilotPanel', () => ({ default: () => <div>Copilot [SINTÉTICO]</div> }))
vi.mock('../hooks/useRealtimeEvents', () => ({ useRealtimeEvents: () => undefined }))

beforeEach(() => {
  vi.resetAllMocks(); localStorage.clear(); clearActing(); setSession()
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

  // CP.03 — a Hub agent gets the Copilot only with BOTH flags and only when the server admits the conversation (the status answers 200).
  describe('acting through a Hub', () => {
    const admit = (status: number | 'ok') => {
      const base = vi.mocked(axios.get).getMockImplementation()!
      vi.mocked(axios.get).mockImplementation(async (url: string, ...rest: any[]) => {
        if (url.endsWith('/copilot/status')) return status === 'ok' ? { data: { state: 'ok' } } : Promise.reject({ response: { status } })
        return (base as any)(url, ...rest)
      })
    }
    it('keeps the delegated context card when only the panel flag is on', async () => {
      localStorage.setItem('omnira.copilot.panel', '1'); setActing('hub-1', 'Beta Hub'); admit('ok')
      renderAt(<InboxWorkspace />, '/inbox')
      expect(await screen.findByText('Painel delegado [SINTÉTICO]')).toBeInTheDocument()
      expect(screen.queryByText('Copilot [SINTÉTICO]')).not.toBeInTheDocument()
    })
    it('shows the Copilot when both flags are on and the server admits the delegate', async () => {
      localStorage.setItem('omnira.copilot.panel', '1'); localStorage.setItem('omnira.copilot.delegated', '1'); setActing('hub-1', 'Beta Hub'); admit('ok')
      renderAt(<InboxWorkspace />, '/inbox')
      expect(await screen.findByText('Copilot [SINTÉTICO]')).toBeInTheDocument()
    })
    it('falls back to the delegated context card when the server refuses (switch off, key missing, grant revoked)', async () => {
      localStorage.setItem('omnira.copilot.panel', '1'); localStorage.setItem('omnira.copilot.delegated', '1'); setActing('hub-1', 'Beta Hub'); admit(404)
      renderAt(<InboxWorkspace />, '/inbox')
      expect(await screen.findByText('Painel delegado [SINTÉTICO]')).toBeInTheDocument()
      expect(screen.queryByText('Copilot [SINTÉTICO]')).not.toBeInTheDocument()
    })
  })
})
