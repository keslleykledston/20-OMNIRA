import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import MessageComposer from '../components/inbox/MessageComposer'
import { loadEmoji, recentEmoji, searchEmoji } from '../lib/emoji'

const box = () => screen.getByPlaceholderText('Escreva uma mensagem...') as HTMLTextAreaElement
const open = async () => {
  await userEvent.click(screen.getByLabelText('Emojis'))
  await screen.findByTitle('rosto risonho')
}

describe('emoji in the composer', () => {
  beforeEach(() => localStorage.clear())

  it('inserts at the cursor, stays open for the next one, and sends the text', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(<MessageComposer draftKey="t:e1" onSend={onSend} />)
    await userEvent.type(box(), 'Oi tudo bem')
    box().setSelectionRange(2, 2)
    await open()
    // detail: 1 is what a mouse click carries
    fireEvent.click(screen.getByTitle('rosto risonho'), { detail: 1 })
    fireEvent.click(screen.getByTitle('rosto risonho'), { detail: 1 })
    expect(box().value).toBe('Oi😀😀 tudo bem')
    expect(screen.getByLabelText('Escolher emoji')).toBeInTheDocument()
    await userEvent.click(screen.getByLabelText('Enviar mensagem'))
    expect(onSend).toHaveBeenCalledWith('Oi😀😀 tudo bem', undefined)
    await waitFor(() => expect(screen.queryByLabelText('Escolher emoji')).toBeNull())
  })

  it('works by keyboard: search without accents, Enter picks and gives the focus back', async () => {
    render(<MessageComposer draftKey="t:e2" onSend={vi.fn()} />)
    await open()
    await userEvent.type(screen.getByLabelText('Buscar emoji'), 'coracao vermelho{Enter}')
    expect(box().value).toBe('❤️')
    expect(screen.queryByLabelText('Escolher emoji')).toBeNull()
    expect(box()).toHaveFocus()
    expect(recentEmoji()).toEqual(['❤️'])
  })

  it('closes with Escape and with a click outside', async () => {
    render(<><p>fora</p><MessageComposer draftKey="t:e3" onSend={vi.fn()} /></>)
    await open()
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByLabelText('Escolher emoji')).toBeNull()
    await open()
    await userEvent.click(screen.getByText('fora'))
    expect(screen.queryByLabelText('Escolher emoji')).toBeNull()
  })

  it('has every category filled and finds by the start of any word', async () => {
    const set = await loadEmoji()
    for (const list of Object.values(set)) expect(list.length).toBeGreaterThan(50)
    expect(searchEmoji(set, 'cafe').map((e) => e.char)).toContain('☕️')
    expect(searchEmoji(set, 'zzzz')).toEqual([])
  })
})
