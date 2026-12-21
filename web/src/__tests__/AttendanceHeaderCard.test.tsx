import { beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import axios from 'axios'
import AttendanceHeaderCard from '../components/settings/AttendanceHeaderCard'
import { cleanAttendanceLine, previewAttendanceHeader, type AttendanceHeader } from '../lib/attendanceHeader'
import { sameSpeaker, senderLabel } from '../lib/senderLabel'
import type { MessageItem } from '../types/api'
import { renderAt, setSession } from './testUtils'

vi.mock('axios')

const BASE: AttendanceHeader = { enabled: true, header: 'NOC K3G Solutions', my_name: '', my_default_name: 'Keslley Kledston Santos', can_manage: true }

function server(initial: AttendanceHeader) {
  let state = { ...initial }
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/attendance-header')) return { data: state }
    return Promise.reject({ response: { status: 404 } })
  })
  vi.mocked(axios.put).mockImplementation(async (url: string, body: unknown) => {
    const b = body as { name?: string; enabled?: boolean; header?: string }
    if (url.endsWith('/attendance-header/my-name')) state = { ...state, my_name: b.name ?? '' }
    else state = { ...state, enabled: !!b.enabled, header: b.header ?? '' }
    return { data: state }
  })
}

const preview = () => screen.getByTestId('attendance-header-preview').textContent

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.clear()
  setSession()
})

describe('attendance header helpers', () => {
  it('cleans a line as the server does', () => {
    expect(cleanAttendanceLine(' *Kes_lley*\n ~Santos~ `NOC` ')).toBe('Keslley Santos NOC')
  })
  it('previews the header, the name alone, or nothing without a name', () => {
    expect(previewAttendanceHeader('NOC K3G Solutions', 'Keslley Santos', 'oi')).toBe('NOC K3G Solutions\n_Keslley Santos_\noi')
    expect(previewAttendanceHeader('', 'Keslley Santos', 'oi')).toBe('_Keslley Santos_\noi')
    expect(previewAttendanceHeader('NOC K3G Solutions', '', 'oi')).toBe('oi')
  })
})

describe('AttendanceHeaderCard', () => {
  it('shows what the customer receives, with the registration name while no attendance name is set', async () => {
    server(BASE)
    renderAt(<AttendanceHeaderCard />)
    await screen.findByLabelText('Seu nome de atendimento')
    expect(preview()).toBe('NOC K3G Solutions\n_Keslley Kledston Santos_\nBom dia, já estamos verificando.')
  })

  it('saves the person’s own name, cleaned', async () => {
    server(BASE)
    renderAt(<AttendanceHeaderCard />)
    const field = await screen.findByLabelText('Seu nome de atendimento')
    await userEvent.type(field, '*Keslley* Santos')
    expect(preview()).toBe('NOC K3G Solutions\n_Keslley Santos_\nBom dia, já estamos verificando.')
    await userEvent.click(screen.getByRole('button', { name: 'Salvar meu nome' }))
    await waitFor(() => expect(axios.put).toHaveBeenCalledWith(expect.stringMatching(/\/attendance-header\/my-name$/), { name: 'Keslley Santos' }, expect.anything()))
    expect(await screen.findByText('Nome de atendimento salvo.')).toBeInTheDocument()
  })

  it('refuses a name over 40 characters before asking the server', async () => {
    server(BASE)
    renderAt(<AttendanceHeaderCard />)
    await userEvent.type(await screen.findByLabelText('Seu nome de atendimento'), 'a'.repeat(41))
    expect(screen.getByText('O nome passa de 40 caracteres.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Salvar meu nome' })).toBeDisabled()
  })

  it('lets an administrator switch the header off and change the company line', async () => {
    server(BASE)
    renderAt(<AttendanceHeaderCard />)
    const toggle = await screen.findByRole('checkbox', { name: 'Enviar o cabeçalho nas mensagens desta empresa' })
    await userEvent.click(toggle)
    expect(preview()).toBe('Bom dia, já estamos verificando.')
    await userEvent.click(screen.getByRole('button', { name: 'Salvar cabeçalho da empresa' }))
    await waitFor(() => expect(axios.put).toHaveBeenCalledWith(expect.stringMatching(/\/attendance-header$/), { enabled: false, header: 'NOC K3G Solutions' }, expect.anything()))
    expect(await screen.findByText('Cabeçalho desligado.')).toBeInTheDocument()
  })

  it('keeps the company fields read-only for who cannot manage', async () => {
    server({ ...BASE, can_manage: false })
    renderAt(<AttendanceHeaderCard />)
    expect(await screen.findByLabelText('Cabeçalho da empresa (primeira linha)')).toBeDisabled()
    expect(screen.getByRole('checkbox')).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Salvar cabeçalho da empresa' })).not.toBeInTheDocument()
    expect(screen.getByLabelText('Seu nome de atendimento')).toBeEnabled()
  })

  it('does not render against a server without the feature', async () => {
    vi.mocked(axios.get).mockRejectedValue({ response: { status: 404 } })
    const { container } = renderAt(<AttendanceHeaderCard />)
    await waitFor(() => expect(container).toBeEmptyDOMElement())
  })
})

describe('timeline author', () => {
  const msg = (over: Partial<MessageItem>): MessageItem =>
    ({ id: '1', conversation_id: 'c', direction: 'outbound', message_type: 'text', body: 'oi', status: 'sent', created_at: '', sender_kind: 'agent', ...over }) as MessageItem

  it('names a person’s message by the attendance name it left with', () => {
    expect(senderLabel(msg({ sent_as_name: 'Keslley Santos' }))).toBe('Keslley Santos')
    expect(senderLabel(msg({}))).toBe('Equipe')
    expect(senderLabel(msg({ sender_kind: 'automation', sent_as_name: 'Keslley Santos' }))).toBe('Automação')
  })
  it('starts a new run when another person answers', () => {
    expect(sameSpeaker(msg({ sent_as_name: 'Keslley Santos' }), msg({ sent_as_name: 'Ana Paula' }))).toBe(false)
    expect(sameSpeaker(msg({ sent_as_name: 'Keslley Santos' }), msg({ sent_as_name: 'Keslley Santos' }))).toBe(true)
  })
})
