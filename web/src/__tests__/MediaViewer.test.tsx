import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import MessageMedia from '../components/inbox/MessageMedia'
import { GroupMessageMedia } from '../components/groups/GroupMessageMedia'
import type { MessageItem } from '../types/api'
import type { GroupMessage } from '../lib/groups'
import { openPdf } from '../lib/pdfDocument'

// the drawing itself needs a real browser; here, what is opened, from where, and what is said when it cannot be
vi.mock('../lib/pdfDocument', () => ({ openPdf: vi.fn() }))

const T = 'tenant-1'
const PRIVATE_URL = `/api/v1/tenants/${T}/messages/11111111-aaaa/media`
const GROUP_URL = `/api/v1/tenants/${T}/groups/g-1/messages/m-1/media`
const msg = (over: Partial<MessageItem> = {}) =>
  ({ id: '11111111-aaaa', conversation_id: 'c', direction: 'inbound', message_type: 'document', body: '', mime_type: 'application/pdf', media_status: 'clean', created_at: '2026-12-22T00:00:00Z', ...over }) as MessageItem
const groupMsg = (type: string) => ({ id: 'm-1', message_type: type, body: '' }) as GroupMessage

const fetchMock = vi.fn()
const answer = (body: BodyInit, status = 200) => fetchMock.mockResolvedValue(new Response(body, { status }))
const page = { getViewport: () => ({ width: 600, height: 800 }), render: () => ({ promise: Promise.resolve(), cancel: vi.fn() }) }

beforeEach(() => {
  localStorage.clear()
  sessionStorage.clear()
  fetchMock.mockReset()
  vi.mocked(openPdf).mockReset()
  vi.stubGlobal('fetch', fetchMock)
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({} as never)
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('MediaViewer', () => {
  it('a private image opens large, zooms, downloads and closes with the focus back on it', async () => {
    const user = userEvent.setup()
    render(<MessageMedia message={msg({ mime_type: 'image/png' })} tenantId={T} />)
    const thumb = screen.getByRole('button', { name: 'Imagem recebida' })
    await user.click(thumb)
    const dialog = screen.getByRole('dialog', { name: 'Imagem recebida' })
    const large = dialog.querySelector('img')!
    expect(large).toHaveAttribute('src', PRIVATE_URL)
    expect(screen.getByRole('link', { name: 'Baixar' })).toHaveAttribute('href', PRIVATE_URL)
    await user.click(screen.getByRole('button', { name: 'Aumentar' }))
    expect(large).toHaveStyle({ width: '150%' })
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(thumb).toHaveFocus()
  })

  it('a group image opens from the group endpoint', async () => {
    const user = userEvent.setup()
    render(<GroupMessageMedia tenantId={T} groupId="g-1" message={groupMsg('image')} />)
    await user.click(screen.getByRole('button', { name: 'Imagem do grupo' }))
    expect(screen.getByRole('dialog').querySelector('img')!.getAttribute('src')).toContain(GROUP_URL)
  })

  it('a PDF is read only when opened, drawn page by page, and released on close', async () => {
    const close = vi.fn()
    vi.mocked(openPdf).mockResolvedValue({ doc: { numPages: 2, getPage: async () => page } as never, close })
    answer('%PDF-1.7 …')
    const user = userEvent.setup()
    render(<GroupMessageMedia tenantId={T} groupId="g-1" message={groupMsg('document')} />)
    expect(fetchMock).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: /Abrir documento/ }))
    expect(await screen.findByRole('img', { name: 'Página 1 de 2' })).toBeInTheDocument()
    expect(screen.getByRole('img', { name: 'Página 2 de 2' })).toBeInTheDocument()
    expect(fetchMock.mock.calls[0][0]).toContain(GROUP_URL)
    expect(screen.getByRole('button', { name: 'Aumentar' })).toBeEnabled()
    await user.click(screen.getByRole('button', { name: 'Fechar' }))
    expect(close).toHaveBeenCalled()
  })

  it('text shows as text, never as markup', async () => {
    answer('Olá <img src=x onerror=alert(1)>')
    const user = userEvent.setup()
    render(<MessageMedia message={msg({ mime_type: 'text/plain' })} tenantId={T} />)
    await user.click(screen.getByRole('button', { name: /arquivo_/ }))
    expect(await screen.findByText('Olá <img src=x onerror=alert(1)>')).toBeInTheDocument()
    expect(screen.getByRole('dialog').querySelector('img')).toBeNull()
    expect(openPdf).not.toHaveBeenCalled()
  })

  it.each([
    ['unknown bytes', new Uint8Array([1, 0, 2, 0]), 200, /não tem visualização/],
    ['still being checked', 'x', 409, /sendo verificado/],
    ['blocked', 'x', 403, /bloqueado/],
    ['gone', 'x', 410, /indisponível/],
  ])('%s: says why, with the download still at hand', async (_name, body, status, text) => {
    answer(body as BodyInit, status)
    const user = userEvent.setup()
    render(<MessageMedia message={msg()} tenantId={T} />)
    await user.click(screen.getByRole('button', { name: /arquivo_/ }))
    await waitFor(() => expect(screen.getByRole('dialog')).toHaveTextContent(text))
    expect(screen.getByRole('link', { name: 'Baixar' })).toBeInTheDocument()
  })

  it('a PDF with a password says so', async () => {
    vi.mocked(openPdf).mockRejectedValue(Object.assign(new Error('x'), { name: 'PasswordException' }))
    answer('%PDF-1.7 …')
    const user = userEvent.setup()
    render(<MessageMedia message={msg()} tenantId={T} />)
    await user.click(screen.getByRole('button', { name: /arquivo_/ }))
    expect(await screen.findByText(/protegido por senha/)).toBeInTheDocument()
  })
})
