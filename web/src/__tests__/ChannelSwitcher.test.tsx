import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import axios from 'axios'
import { ChannelSwitcher } from '../components/inbox/ChannelSwitcher'

vi.mock('axios')
const mocked = vi.mocked(axios, true)

const lines = [
  { id: 'l-waha', provider: 'waha', provider_kind: 'unofficial', label: 'WhatsApp · +559291882864', number: '+559291882864', status: 'active', can_send_text: true, window_required: false },
  { id: 'l-meta', provider: 'meta_cloud', provider_kind: 'official', label: 'WhatsApp oficial · +55 92 98451-7378', number: '+55 92 98451-7378', status: 'active', can_send_text: true, window_required: true },
]

describe('ChannelSwitcher', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    localStorage.setItem('tenantId', 't1')
    mocked.get.mockResolvedValue({ data: { items: lines } })
  })

  it('offers only the OTHER lines (the current one is already in the chat) and opens the person on one without sending anything', async () => {
    mocked.post.mockResolvedValue({ data: { conversation_id: 'conv-meta', created: true } })
    const onOpen = vi.fn()
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ChannelSwitcher contactId="c1" currentChannelId="l-waha" onOpenConversation={onOpen} />
      </QueryClientProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: /WhatsApp oficial/ }))
    expect(screen.queryByText('WhatsApp · +559291882864')).not.toBeInTheDocument()
    await waitFor(() => expect(onOpen).toHaveBeenCalledWith('conv-meta'))
    expect(mocked.post).toHaveBeenCalledTimes(1)
    expect(String(mocked.post.mock.calls[0][0])).toMatch(/inbox\/conversations\/open$/)
    expect(mocked.post.mock.calls[0][1]).toEqual({ contact_id: 'c1', channel_connection_id: 'l-meta' })
  })

  it('says why when the contact cannot be reached on that line', async () => {
    mocked.post.mockRejectedValue({ response: { status: 422 } })
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ChannelSwitcher contactId="c1" currentChannelId="l-waha" onOpenConversation={() => {}} />
      </QueryClientProvider>,
    )
    fireEvent.click(await screen.findByRole('button', { name: /WhatsApp oficial/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/não pode ser contatado/)
  })

  it('keeps the original tenant when the request finishes after a context change', async () => {
    let finish!: (value: unknown) => void
    mocked.post.mockReturnValue(new Promise((resolve) => { finish = resolve }))
    const client = new QueryClient()
    const invalidate = vi.spyOn(client, 'invalidateQueries')
    const onOpen = vi.fn()
    render(<QueryClientProvider client={client}><ChannelSwitcher contactId="c1" onOpenConversation={onOpen} /></QueryClientProvider>)
    fireEvent.click(await screen.findByRole('button', { name: /WhatsApp oficial/ }))
    localStorage.setItem('tenantId', 't2')
    finish({ data: { conversation_id: 'conv-meta', created: true } })
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['inbox-conversations', 't1'] }))
    expect(onOpen).not.toHaveBeenCalled()
  })
})
