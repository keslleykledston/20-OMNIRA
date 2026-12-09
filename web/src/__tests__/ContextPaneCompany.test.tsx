import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/react'
import axios from 'axios'
import ContextPane from '../components/inbox/ContextPane'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')
// the ticket form is not under test: only which company names the pane hands to it
const seen: string[][] = []
vi.mock('../components/TicketPanel', () => ({ TicketPanel: (p: { contactCompanyNames?: string[] }) => { seen.push(p.contactCompanyNames ?? []); return <div data-testid="ticket-panel" /> } }))

const CONV = 'c-1'
const conversation = { id: CONV, contact_id: 'ct-1', contact_name: 'Maria Silva', contact_phone: '+5511999998888', status: 'active', message_count: 3, unread_count: 0, assigned_to_user_id: 'user-1' }
const session = (customer_id: string | null) => ({
  id: 's-1', protocol: 'KTG-1005', external_protocol: null, conversation_id: CONV, contact_id: 'ct-1', customer_id, queue_id: null, category_id: null, status: 'in_progress',
  resolution_code: null, resolution_note: '', origin_channel: 'whatsapp', opened_at: '2026-10-15T12:00:00Z', closed_at: null, reopen_count: 0, version: 3,
})

function serve(customerId: string | null) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith(`/inbox/conversations/${CONV}`)) return { data: conversation }
    if (url.endsWith('/contacts/ct-1/classification')) {
      return { data: { kind: 'customer', classification_source: 'manual', classified_at: null, accounts: [
        { id: 'l-a', account_id: 'acc-a', account_name: 'Alfa Telecom', primary: true, status: 'active' },
        { id: 'l-b', account_id: 'acc-b', account_name: 'Beta Redes', primary: false, status: 'active' },
      ] } }
    }
    if (url.endsWith(`/conversations/${CONV}/service-session`)) return { data: session(customerId) }
    return Promise.reject({ response: { status: 404 } })
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  seen.length = 0
  setSession()
})

describe('ContextPane — a chamado externo abre com a empresa do atendimento', () => {
  it('puts the company chosen for the attendance first, keeping the contact\'s other companies', async () => {
    serve('acc-b')
    renderAt(<ContextPane conversationId={CONV} />)
    await waitFor(() => expect(seen.some((n) => n[0] === 'Beta Redes')).toBe(true))
    expect(seen[seen.length - 1]).toEqual(['Beta Redes', 'Alfa Telecom'])
  })

  it('keeps the primary first while no company was chosen', async () => {
    serve(null)
    renderAt(<ContextPane conversationId={CONV} />)
    await waitFor(() => expect(seen.some((n) => n.length === 2)).toBe(true))
    expect(seen[seen.length - 1]).toEqual(['Alfa Telecom', 'Beta Redes'])
  })
})
